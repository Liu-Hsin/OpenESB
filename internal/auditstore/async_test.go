package auditstore

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/openesb/forwardmq/pkg/esb"
)

func TestAsyncInsertNeverBlocksAndDedupIsLocal(t *testing.T) {
	store, err := NewAsync(AsyncConfig{
		DSN:           "root@tcp(127.0.0.1:3306)/test?parseTime=true",
		QueueSize:     2,
		BatchSize:     2,
		FlushInterval: time.Hour,
		DedupTTL:      time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	call := &esb.CallLog{RequestID: "req-1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"}
	start := time.Now()
	for i := 0; i < 10; i++ {
		_, _ = store.Insert(context.Background(), call)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("Insert blocked on full queue")
	}
	if store.dropped.Load() == 0 {
		t.Fatal("expected dropped audit records when queue is full")
	}
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1")
	if err != nil || !exists {
		t.Fatalf("expected local dedup hit, got exists=%v err=%v", exists, err)
	}
	exists, err = store.ExistsSuccessfulRequest(context.Background(), "req-unknown")
	if err != nil || exists {
		t.Fatalf("expected local dedup miss, got exists=%v err=%v", exists, err)
	}
}

func TestAsyncStoreFlushBatchUsesMultiRowInsert(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{mysql: &MySQLStore{db: db}}
	store.once.Do(func() {}) // schema already initialized

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO esb_call_log")).
		WillReturnResult(sqlmock.NewResult(1, 2))
	batch := []*esb.CallLog{
		{RequestID: "r1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
		{RequestID: "r2", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
	}
	written, failed := store.flushBatch(context.Background(), batch)
	if written != 2 || failed != 0 {
		t.Fatalf("written=%d failed=%d, want 2/0", written, failed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncFlushBatchIsolatesPoisonedRow(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{mysql: &MySQLStore{db: db}}
	store.once.Do(func() {}) // schema already initialized

	insert := regexp.QuoteMeta("INSERT INTO esb_call_log")
	// The multi-row INSERT fails because one row is poisoned.
	mock.ExpectExec(insert).WillReturnError(errors.New("Error 1406: Data too long for column 'src_path'"))
	// Per-row fallback: row 1 succeeds, row 2 fails, row 3 succeeds.
	mock.ExpectExec(insert).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(insert).WillReturnError(errors.New("Error 1406: Data too long for column 'src_path'"))
	mock.ExpectExec(insert).WillReturnResult(sqlmock.NewResult(3, 1))

	batch := []*esb.CallLog{
		{RequestID: "r1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
		{RequestID: "r2", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
		{RequestID: "r3", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
	}
	written, failed := store.flushBatch(context.Background(), batch)
	if written != 2 || failed != 1 {
		t.Fatalf("written=%d failed=%d, want 2/1", written, failed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncFlushBatchFallbackSucceedsWhenBatchInsertFails(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{mysql: &MySQLStore{db: db}}
	store.once.Do(func() {})

	insert := regexp.QuoteMeta("INSERT INTO esb_call_log")
	mock.ExpectExec(insert).WillReturnError(errors.New("transient batch error"))
	mock.ExpectExec(insert).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(insert).WillReturnResult(sqlmock.NewResult(2, 1))

	batch := []*esb.CallLog{
		{RequestID: "r1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
		{RequestID: "r2", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
	}
	written, failed := store.flushBatch(context.Background(), batch)
	if written != 2 || failed != 0 {
		t.Fatalf("written=%d failed=%d, want 2/0", written, failed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncFlushBatchSingleRowFailureCountsOne(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{mysql: &MySQLStore{db: db}}
	store.once.Do(func() {})

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO esb_call_log")).
		WillReturnError(errors.New("Error 1406: Data too long"))
	batch := []*esb.CallLog{
		{RequestID: "r1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
	}
	written, failed := store.flushBatch(context.Background(), batch)
	if written != 0 || failed != 1 {
		t.Fatalf("written=%d failed=%d, want 0/1", written, failed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncFlushBatchSchemaInitMigratesClaimTable(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{mysql: &MySQLStore{db: db}}

	mock.ExpectExec(regexp.QuoteMeta(auditSchema)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(requestClaimSchema)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS")).
		WillReturnRows(sqlmock.NewRows([]string{"CHARACTER_MAXIMUM_LENGTH"}).AddRow(64))
	mock.ExpectExec(regexp.QuoteMeta(requestClaimSystemCodeAlterSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO esb_call_log")).WillReturnResult(sqlmock.NewResult(1, 2))

	batch := []*esb.CallLog{
		{RequestID: "r1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
		{RequestID: "r2", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
	}
	written, failed := store.flushBatch(context.Background(), batch)
	if written != 2 || failed != 0 {
		t.Fatalf("written=%d failed=%d, want 2/0", written, failed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncFlushBatchSchemaInitToleratesMigrationErrors(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{mysql: &MySQLStore{db: db}}

	mock.ExpectExec(regexp.QuoteMeta(auditSchema)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(requestClaimSchema)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS")).
		WillReturnError(errors.New("information_schema unsupported"))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO esb_call_log")).WillReturnResult(sqlmock.NewResult(1, 2))

	batch := []*esb.CallLog{
		{RequestID: "r1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
		{RequestID: "r2", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK"},
	}
	written, failed := store.flushBatch(context.Background(), batch)
	if written != 2 || failed != 0 {
		t.Fatalf("written=%d failed=%d, want 2/0", written, failed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncInsertRejectsNil(t *testing.T) {
	store, err := NewAsync(AsyncConfig{DSN: "root@tcp(127.0.0.1:3306)/test?parseTime=true", QueueSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Insert(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil call log")
	}
}

func newDedupTestStore(lookup func(context.Context, string) (bool, error)) *AsyncStore {
	return &AsyncStore{
		cfg: AsyncConfig{
			DedupTTL:           time.Minute,
			DedupCap:           8,
			DedupLookupTimeout: 50 * time.Millisecond,
		},
		dedup:       make(map[string]time.Time),
		dedupLookup: lookup,
	}
}

func TestAsyncExistsSuccessfulRequestLocalHitSkipsLookup(t *testing.T) {
	calls := 0
	store := newDedupTestStore(func(context.Context, string) (bool, error) {
		calls++
		return false, errors.New("lookup must not be called")
	})
	store.remember("req-1")
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1")
	if err != nil || !exists || calls != 0 {
		t.Fatalf("local hit: exists=%v err=%v calls=%d", exists, err, calls)
	}
}

func TestAsyncExistsSuccessfulRequestSharedHitBackfillsLocal(t *testing.T) {
	calls := 0
	store := newDedupTestStore(func(context.Context, string) (bool, error) {
		calls++
		return true, nil
	})
	for i := 0; i < 2; i++ {
		exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1")
		if err != nil || !exists {
			t.Fatalf("call %d: exists=%v err=%v", i, exists, err)
		}
	}
	if calls != 1 {
		t.Fatalf("expected shared hit to backfill local cache, got %d lookups", calls)
	}
}

func TestAsyncExistsSuccessfulRequestSharedMiss(t *testing.T) {
	calls := 0
	store := newDedupTestStore(func(context.Context, string) (bool, error) {
		calls++
		return false, nil
	})
	for i := 0; i < 2; i++ {
		exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1")
		if err != nil || exists {
			t.Fatalf("call %d: exists=%v err=%v", i, exists, err)
		}
	}
	if calls != 2 {
		t.Fatalf("expected 2 lookups on miss, got %d", calls)
	}
}

func TestAsyncExistsSuccessfulRequestFailsOpenOnLookupError(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	store := newDedupTestStore(func(context.Context, string) (bool, error) {
		return false, errors.New("connection refused")
	})
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1")
	if err != nil || exists {
		t.Fatalf("expected fail-open, got exists=%v err=%v", exists, err)
	}
	if store.DedupFallbacks() != 1 {
		t.Fatalf("expected 1 fallback, got %d", store.DedupFallbacks())
	}
	if logs.Len() != 0 {
		t.Fatalf("fallback emitted logs: %s", logs.String())
	}
}

func TestAsyncExistsSuccessfulRequestFailsOpenOnTimeout(t *testing.T) {
	store := newDedupTestStore(func(ctx context.Context, _ string) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	})
	start := time.Now()
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1")
	elapsed := time.Since(start)
	if err != nil || exists {
		t.Fatalf("expected fail-open on timeout, got exists=%v err=%v", exists, err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("lookup timeout not respected: %s", elapsed)
	}
	if store.DedupFallbacks() != 1 {
		t.Fatalf("expected 1 fallback, got %d", store.DedupFallbacks())
	}
}

func TestAsyncExistsSuccessfulRequestWithoutMySQL(t *testing.T) {
	store := &AsyncStore{
		cfg:   AsyncConfig{DedupTTL: time.Minute},
		dedup: make(map[string]time.Time),
	}
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1"); err != nil || exists {
		t.Fatalf("expected local-only miss, got exists=%v err=%v", exists, err)
	}
	store.remember("req-1")
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1"); err != nil || !exists {
		t.Fatalf("expected local-only hit, got exists=%v err=%v", exists, err)
	}
}

func TestAsyncExistsSuccessfulRequestTTLExpiryTriggersLookup(t *testing.T) {
	calls := 0
	store := newDedupTestStore(func(context.Context, string) (bool, error) {
		calls++
		return true, nil
	})
	store.dedup["req-1"] = time.Now().Add(-2 * time.Minute)
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1")
	if err != nil || !exists || calls != 1 {
		t.Fatalf("expired local entry: exists=%v err=%v calls=%d", exists, err, calls)
	}
}

func TestAsyncExistsSuccessfulRequestUsesMySQLQuery(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{
		cfg:   AsyncConfig{DedupTTL: time.Minute, DedupLookupTimeout: time.Second},
		mysql: &MySQLStore{db: db},
		dedup: make(map[string]time.Time),
	}
	query := regexp.QuoteMeta("SELECT EXISTS(")
	mock.ExpectQuery(query).WithArgs("req-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-1"); err != nil || !exists {
		t.Fatalf("expected shared MySQL hit, got exists=%v err=%v", exists, err)
	}

	mock.ExpectQuery(query).WithArgs("req-2").WillReturnError(errors.New("connection refused"))
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "req-2"); err != nil || exists {
		t.Fatalf("expected fail-open on MySQL error, got exists=%v err=%v", exists, err)
	}
	if store.DedupFallbacks() != 1 {
		t.Fatalf("expected 1 fallback, got %d", store.DedupFallbacks())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRecentFailuresWindow(t *testing.T) {
	store := &AsyncStore{}
	store.recordFailures(7)
	if got := store.RecentFailures(time.Minute); got != 7 {
		t.Fatalf("recent = %d, want 7", got)
	}
	time.Sleep(3 * time.Millisecond)
	if got := store.RecentFailures(time.Millisecond); got != 0 {
		t.Fatalf("expired window = %d, want 0", got)
	}
}
