package auditstore

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestClaimRetentionDisabledByDefault(t *testing.T) {
	cfg := RetentionConfigFromEnv()
	if cfg.ClaimDays != 0 || cfg.ClaimEnabled() {
		t.Fatalf("claim retention must default to disabled, got %+v", cfg)
	}
}

func TestClaimRetentionConfigFromEnv(t *testing.T) {
	t.Setenv("ESB_CLAIM_RETENTION_DAYS", "14")
	cfg := RetentionConfigFromEnv()
	if cfg.ClaimDays != 14 || !cfg.ClaimEnabled() {
		t.Fatalf("unexpected claim config: %+v", cfg)
	}

	t.Setenv("ESB_CLAIM_RETENTION_DAYS", "-3")
	cfg = RetentionConfigFromEnv()
	if cfg.ClaimDays != -3 || cfg.ClaimEnabled() {
		t.Fatalf("negative claim days must stay disabled: %+v", cfg)
	}

	t.Setenv("ESB_CLAIM_RETENTION_DAYS", "not-a-number")
	if cfg := RetentionConfigFromEnv(); cfg.ClaimDays != 0 {
		t.Fatalf("invalid claim days must fall back to 0, got %d", cfg.ClaimDays)
	}
}

func TestClaimRetentionDeletesExpiredOKClaims(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{ClaimDays: 7}.withDefaults()
	rows := sqlmock.NewRows([]string{"system_code", "request_id"}).
		AddRow("ERP", "req-1").AddRow("CRM", "req-2")
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 500).
		WillReturnRows(rows)
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM esb_request_claim WHERE (system_code, request_id) IN")).
		WithArgs("ERP", "req-1", "CRM", "req-2").
		WillReturnResult(sqlmock.NewResult(0, 2))

	job.runClaimRetention(context.Background())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRetentionBatchLoopUntilEmpty(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{ClaimDays: 1, BatchSize: 1}.withDefaults()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 1).
		WillReturnRows(sqlmock.NewRows([]string{"system_code", "request_id"}).AddRow("ERP", "req-1"))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM esb_request_claim WHERE (system_code, request_id) IN")).
		WithArgs("ERP", "req-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 1).
		WillReturnRows(sqlmock.NewRows([]string{"system_code", "request_id"}).AddRow("ERP", "req-2"))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM esb_request_claim WHERE (system_code, request_id) IN")).
		WithArgs("ERP", "req-2").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 1).
		WillReturnRows(sqlmock.NewRows([]string{"system_code", "request_id"}))

	job.runClaimRetention(context.Background())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRetentionSelectErrorKeepsRows(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{ClaimDays: 3}.withDefaults()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 500).
		WillReturnError(errors.New("mysql unreachable"))

	job.runClaimRetention(context.Background())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRetentionDeleteErrorKeepsRows(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{ClaimDays: 3}.withDefaults()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 500).
		WillReturnRows(sqlmock.NewRows([]string{"system_code", "request_id"}).AddRow("ERP", "req-1"))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM esb_request_claim WHERE (system_code, request_id) IN")).
		WithArgs("ERP", "req-1").
		WillReturnError(errors.New("lock wait timeout"))

	job.runClaimRetention(context.Background())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRetentionNoopWhenDisabled(t *testing.T) {
	job, _ := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 30}.withDefaults()
	// No expectations: any query would fail sqlmock.
	job.runClaimRetention(context.Background())
}

func TestRunKeepsRunningWhenOnlyClaimRetentionEnabled(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{ClaimDays: 1, Interval: time.Hour}.withDefaults()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 500).
		WillReturnRows(sqlmock.NewRows([]string{"system_code", "request_id"}))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		job.Run(ctx)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for mock.ExpectationsWereMet() != nil {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("Run did not run claim retention within deadline")
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRunDisabledWhenBothRetentionsOff(t *testing.T) {
	job, _ := newRetentionMock(t)
	job.cfg = RetentionConfig{}.withDefaults()
	done := make(chan struct{})
	go func() {
		defer close(done)
		job.Run(context.Background())
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run must return immediately when call-log and claim retention are both disabled")
	}
}

func TestRunOnceAlsoPrunesExpiredOKClaims(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{ClaimDays: 7}.withDefaults()

	// Claim-only config: RunOnce skips the call-log pass entirely (Days <= 0
	// would make the cutoff degenerate to "now") and runs the claim pass.
	mock.ExpectQuery(regexp.QuoteMeta("SELECT system_code, request_id FROM esb_request_claim")).
		WithArgs(sqlmock.AnyArg(), 500).
		WillReturnRows(sqlmock.NewRows([]string{"system_code", "request_id"}).AddRow("ERP", "req-old"))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM esb_request_claim WHERE (system_code, request_id) IN")).
		WithArgs("ERP", "req-old").
		WillReturnResult(sqlmock.NewResult(0, 1))

	stats := job.RunOnce(context.Background())
	if stats.ArchivedRows != 0 || stats.DeletedRows != 0 {
		t.Fatalf("unexpected call-log stats: %+v", stats)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRunOnceSkipsClaimPassWhenDisabled(t *testing.T) {
	job, mock := newRetentionMock(t)
	job.cfg = RetentionConfig{Days: 7, ArchiveDir: t.TempDir(), Delete: true}.withDefaults() // ClaimDays unset

	mock.ExpectQuery("SELECT id, request_id").WithArgs(sqlmock.AnyArg(), int64(0), 500).
		WillReturnRows(sqlmock.NewRows(retentionTestColumns))

	stats := job.RunOnce(context.Background())
	if stats.ArchivedRows != 0 || stats.DeletedRows != 0 {
		t.Fatalf("unexpected call-log stats: %+v", stats)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
