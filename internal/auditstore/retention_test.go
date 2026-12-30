package auditstore

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/openesb/forwardmq/pkg/esb"
)

var retentionTestColumns = []string{
	"id", "request_id", "system_name", "service_id", "src_path", "target_url",
	"http_method", "req_headers_json", "req_params_json", "req_body", "resp_headers_json", "resp_body",
	"resp_status", "esb_status", "duration_ms", "error_msg", "retry_of_request_id", "attempt_no", "created_at",
}

func newRetentionMock(t *testing.T) (*RetentionJob, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	job := NewRetentionJob(db, RetentionConfig{}, logger)
	t.Cleanup(func() {
		mock.ExpectClose()
		_ = db.Close()
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet sqlmock expectations: %v", err)
		}
	})
	return job, mock
}

func retentionRows(startID int64, n int) (*sqlmock.Rows, []esb.CallLog) {
	rows := sqlmock.NewRows(retentionTestColumns)
	calls := make([]esb.CallLog, 0, n)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for i := 0; i < n; i++ {
		id := startID + int64(i)
		call := esb.CallLog{
			ID: id, RequestID: fmt.Sprintf("req-%d", id), SystemCode: "ERP",
			ServiceID: "svc-1", SrcPath: "/Esb/Service/ERP", TargetURL: "http://upstream.local/api",
			HTTPMethod: "POST", ReqHeaders: map[string]string{"Content-Type": "application/json"},
			ReqParams: map[string][]string{"a": {"1"}}, ReqBody: `{"ok":true}`,
			RespHeaders: map[string]string{"Content-Type": "application/json"}, RespBody: `{"result":"ok"}`,
			RespStatus: 200, ESBStatus: "OK", DurationMS: 3, AttemptNo: 1, CreatedAt: base + id,
		}
		calls = append(calls, call)
		var retryOf any
		rows.AddRow(call.ID, call.RequestID, call.SystemCode, call.ServiceID, call.SrcPath, call.TargetURL,
			call.HTTPMethod, `{"Content-Type":"application/json"}`, `{"a":["1"]}`, call.ReqBody,
			`{"Content-Type":"application/json"}`, call.RespBody, 200, "OK", 3, nil, retryOf, 1, call.CreatedAt)
	}
	return rows, calls
}

func TestRetentionDisabledByDefault(t *testing.T) {
	cfg := RetentionConfigFromEnv()
	if cfg.Enabled() || cfg.Days != 0 || cfg.Interval != 24*time.Hour || cfg.Delete || cfg.AllowNoArchive || cfg.ArchiveDir != "" {
		t.Fatalf("unexpected default config: %+v", cfg)
	}
	job, mock := newRetentionMock(t)
	job.cfg = cfg.withDefaults()
	done := make(chan struct{})
	go func() {
		defer close(done)
		job.Run(context.Background())
		stats := job.RunOnce(context.Background())
		if stats.Skipped || stats.Refused || stats.ArchivedRows != 0 || stats.DeletedRows != 0 || len(stats.Files) != 0 {
			t.Errorf("disabled RunOnce returned %+v", stats)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("disabled Run did not return immediately")
	}
	_ = mock
}

func TestRetentionConfigFromEnv(t *testing.T) {
	t.Setenv("ESB_AUDIT_RETENTION_DAYS", "30")
	t.Setenv("ESB_AUDIT_RETENTION_INTERVAL", "1m") // below 5m minimum -> clamped
	t.Setenv("ESB_AUDIT_ARCHIVE_DIR", "  /tmp/esb-archive  ")
	t.Setenv("ESB_AUDIT_RETENTION_DELETE", "true")
	t.Setenv("ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE", "false")
	cfg := RetentionConfigFromEnv()
	if !cfg.Enabled() || cfg.Days != 30 || cfg.Interval != time.Minute || cfg.ArchiveDir != "/tmp/esb-archive" || !cfg.Delete || cfg.AllowNoArchive {
		t.Fatalf("unexpected env config: %+v", cfg)
	}
	normalized := cfg.withDefaults()
	if normalized.Interval != 5*time.Minute || normalized.BatchSize != 500 {
		t.Fatalf("defaults not applied: %+v", normalized)
	}
	if normalized.Interval != minRetentionInterval {
		t.Fatalf("interval not clamped to 5m: %v", normalized.Interval)
	}
}

func TestRetentionDeleteWithoutArchiveDirRefused(t *testing.T) {
	job, _ := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30, Delete: true}.withDefaults()
	stats := job.RunOnce(context.Background())
	if !stats.Refused || stats.DeletedRows != 0 || stats.ArchivedRows != 0 {
		t.Fatalf("expected refused deletion, got %+v", stats)
	}

	// Idle mode: no archive dir and delete=false also touches nothing.
	job2, _ := newRetentionMock(t)
	job2.cfg = RetentionConfig{Days: 30}.withDefaults()
	if s := job2.RunOnce(context.Background()); !s.Refused || s.DeletedRows != 0 {
		t.Fatalf("expected idle refusal, got %+v", s)
	}
}

func TestRetentionDeleteWithoutArchiveAllowedOnlyWithExplicitOptIn(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 10, Delete: true, AllowNoArchive: true}.withDefaults()
	rows, _ := retentionRows(11, 2)
	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(0), 500).WillReturnRows(rows)
	mock.ExpectExec("DELETE FROM esb_call_log WHERE id IN").WithArgs(int64(11), int64(12)).WillReturnResult(sqlmock.NewResult(0, 2))
	stats := job.RunOnce(context.Background())
	if stats.DeletedRows != 2 || stats.ArchivedRows != 0 || len(stats.Files) != 0 {
		t.Fatalf("unexpected delete-only stats: %+v", stats)
	}
}

func TestRetentionArchiveOnlyKeepsRowsAndWritesCompleteJSONL(t *testing.T) {
	dir := t.TempDir()
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 7, ArchiveDir: dir, Delete: false}.withDefaults()
	rows, expected := retentionRows(101, 3)
	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(0), 500).WillReturnRows(rows)
	// No DELETE expectation: any DELETE would fail sqlmock and the job.

	stats := job.RunOnce(context.Background())
	if stats.ArchivedRows != 3 || stats.DeletedRows != 0 || len(stats.Files) != 1 {
		t.Fatalf("unexpected archive-only stats: %+v", stats)
	}
	path := stats.Files[0]
	name := filepath.Base(path)
	if !strings.HasPrefix(name, "esb_call_log-") || !strings.HasSuffix(name, "-000001.jsonl") {
		t.Fatalf("unexpected archive filename %s", name)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSONL lines, got %d", len(lines))
	}
	for i, line := range lines {
		var got esb.CallLog
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d not parseable: %v", i, err)
		}
		want := expected[i]
		if got.ID != want.ID || got.RequestID != want.RequestID || got.SystemCode != want.SystemCode ||
			got.ReqBody != want.ReqBody || got.RespStatus != want.RespStatus || got.CreatedAt != want.CreatedAt ||
			got.ReqHeaders["Content-Type"] != "application/json" || got.ReqParams["a"][0] != "1" {
			t.Fatalf("line %d field mismatch: got %+v want %+v", i, got, want)
		}
	}
}

func TestRetentionArchiveWriteFailureNeverDeletes(t *testing.T) {
	// Point ArchiveDir at an existing regular file so MkdirAll fails.
	tmpFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(tmpFile, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30, ArchiveDir: tmpFile, Delete: true}.withDefaults()
	rows, _ := retentionRows(1, 2)
	mock.ExpectQuery("SELECT id, request_id").WillReturnRows(rows)

	stats := job.RunOnce(context.Background())
	if stats.DeletedRows != 0 || stats.ArchivedRows != 0 {
		t.Fatalf("write failure must not delete or report archived: %+v", stats)
	}
}

func TestRetentionVerifyFailureNeverDeletes(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30, ArchiveDir: t.TempDir(), Delete: true}.withDefaults()
	rows, _ := retentionRows(1, 2)
	mock.ExpectQuery("SELECT id, request_id").WillReturnRows(rows)
	job.verifyArchive = func(path string, expected int) error {
		return errors.New("simulated readback failure")
	}
	stats := job.RunOnce(context.Background())
	if stats.DeletedRows != 0 || stats.ArchivedRows != 0 || len(stats.Files) != 0 {
		t.Fatalf("verify failure must not delete: %+v", stats)
	}
}

func TestVerifyArchiveFileRejectsCorruptOrMismatchedCount(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.jsonl")
	if err := os.WriteFile(good, []byte("{\"id\":1}\nnot-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyArchiveFile(good, 2); err == nil {
		t.Fatal("expected corrupt JSON line to fail verification")
	}
	short := filepath.Join(dir, "short.jsonl")
	if err := os.WriteFile(short, []byte("{\"id\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyArchiveFile(short, 2); err == nil {
		t.Fatal("expected row count mismatch to fail verification")
	}
}

func TestRetentionBatchBoundary501SplitsIntoTwoBatches(t *testing.T) {
	dir := t.TempDir()
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30, ArchiveDir: dir, Delete: true, BatchSize: 500}.withDefaults()

	firstRows, _ := retentionRows(1, 500)
	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(0), 500).WillReturnRows(firstRows)
	args1 := make([]driver.Value, 500)
	for i := range args1 {
		args1[i] = int64(i + 1)
	}
	mock.ExpectExec("DELETE FROM esb_call_log WHERE id IN").WithArgs(args1...).WillReturnResult(sqlmock.NewResult(0, 500))

	secondRows, _ := retentionRows(501, 1)
	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(500), 500).WillReturnRows(secondRows)
	mock.ExpectExec("DELETE FROM esb_call_log WHERE id IN").WithArgs(int64(501)).WillReturnResult(sqlmock.NewResult(0, 1))

	stats := job.RunOnce(context.Background())
	if stats.ArchivedRows != 501 || stats.DeletedRows != 501 || len(stats.Files) != 2 {
		t.Fatalf("unexpected batch stats: %+v", stats)
	}
	for idx, f := range stats.Files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Count(strings.TrimSpace(string(raw)), "\n") + 1
		want := 1
		if idx == 0 {
			want = 500
		}
		if lines != want {
			t.Fatalf("file %d lines = %d, want %d", idx, lines, want)
		}
	}
}

func TestRetentionExactBatchContinuesUntilEmptyPage(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30, ArchiveDir: t.TempDir(), Delete: false, BatchSize: 2}.withDefaults()
	r1, _ := retentionRows(1, 2)
	r2, _ := retentionRows(3, 2)
	empty := sqlmock.NewRows(retentionTestColumns)
	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(0), 2).WillReturnRows(r1)
	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(2), 2).WillReturnRows(r2)
	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(4), 2).WillReturnRows(empty)

	stats := job.RunOnce(context.Background())
	if stats.ArchivedRows != 4 || stats.DeletedRows != 0 || len(stats.Files) != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestRetentionTryLockPreventsReentry(t *testing.T) {
	job, _ := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30, ArchiveDir: t.TempDir(), Delete: true}.withDefaults()
	job.mu.Lock()
	defer job.mu.Unlock()
	stats := job.RunOnce(context.Background())
	if !stats.Skipped || stats.ArchivedRows != 0 || stats.DeletedRows != 0 {
		t.Fatalf("expected skipped run under held lock, got %+v", stats)
	}
}

func TestRetentionContextCancelStopsRun(t *testing.T) {
	job, _ := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30, ArchiveDir: t.TempDir(), Delete: true}.withDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		job.Run(ctx)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not exit after context cancellation")
	}
}

func TestNewStoreRetentionJobHandlesNilAndStore(t *testing.T) {
	j1 := NewStoreRetentionJob(nil, RetentionConfig{}, nil)
	if j1.db != nil {
		t.Fatal("expected nil db for nil store")
	}
	store := &MySQLStore{}
	j2 := NewStoreRetentionJob(store, RetentionConfig{Days: 5}, nil)
	if j2 == nil || j2.cfg.Days != 5 || j2.logger == nil {
		t.Fatal("unexpected job from store")
	}
}
