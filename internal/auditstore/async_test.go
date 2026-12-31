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

func TestAsyncInsertNeverBlocks(t *testing.T) {
	store, err := NewAsync(AsyncConfig{
		DSN:           "root@tcp(127.0.0.1:3306)/test?parseTime=true",
		QueueSize:     2,
		BatchSize:     2,
		FlushInterval: time.Hour,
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

func TestAsyncCloseFlushesBufferedRecordsWithLiveContext(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	storeCtx, cancel := context.WithCancel(context.Background())
	store := &AsyncStore{
		cfg:    AsyncConfig{FlushInterval: time.Hour, BatchSize: 64},
		mysql:  &MySQLStore{db: db},
		ch:     make(chan *esb.CallLog, 4),
		cancel: cancel,
	}
	store.once.Do(func() {}) // skip schema initialization
	// A delayed exec makes a canceled context fail deterministically while a
	// live (Background-derived) context succeeds.
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO esb_call_log")).
		WillDelayFor(20 * time.Millisecond).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectClose()

	store.wg.Add(1)
	go store.worker(storeCtx)
	if _, err := store.Insert(context.Background(), &esb.CallLog{
		RequestID: "drain-1", SystemCode: "A", ServiceID: "SVC", ESBStatus: "OK",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	written, dropped, failed, queued := store.Stats()
	if written != 1 || dropped != 0 || failed != 0 || queued != 0 {
		t.Fatalf("written=%d dropped=%d failed=%d queued=%d, want 1/0/0/0", written, dropped, failed, queued)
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

func newDedupTestStore(lookup func(context.Context, string, string) (bool, error)) *AsyncStore {
	return &AsyncStore{
		cfg: AsyncConfig{
			DedupLookupTimeout: 50 * time.Millisecond,
		},
		dedupLookup: lookup,
	}
}

func TestAsyncExistsSuccessfulRequestSharedHitIsNotCachedLocally(t *testing.T) {
	calls := 0
	store := newDedupTestStore(func(context.Context, string, string) (bool, error) {
		calls++
		return true, nil
	})
	for i := 0; i < 2; i++ {
		exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1")
		if err != nil || !exists {
			t.Fatalf("call %d: exists=%v err=%v", i, exists, err)
		}
	}
	if calls != 2 {
		t.Fatalf("expected every lookup to hit the shared store, got %d calls", calls)
	}
}

func TestAsyncExistsSuccessfulRequestSharedMiss(t *testing.T) {
	calls := 0
	store := newDedupTestStore(func(context.Context, string, string) (bool, error) {
		calls++
		return false, nil
	})
	for i := 0; i < 2; i++ {
		exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1")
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

	store := newDedupTestStore(func(context.Context, string, string) (bool, error) {
		return false, errors.New("connection refused")
	})
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1")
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
	store := newDedupTestStore(func(ctx context.Context, _ string, _ string) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	})
	start := time.Now()
	exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1")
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
	store := &AsyncStore{cfg: AsyncConfig{DedupLookupTimeout: 20 * time.Millisecond}}
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1"); err != nil || exists {
		t.Fatalf("expected miss without lookup backend, got exists=%v err=%v", exists, err)
	}
	if store.DedupFallbacks() != 0 {
		t.Fatalf("expected no fallback without lookup backend, got %d", store.DedupFallbacks())
	}
}

func TestAsyncExistsSuccessfulRequestUsesMySQLQuery(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &AsyncStore{
		cfg:   AsyncConfig{DedupLookupTimeout: time.Second},
		mysql: &MySQLStore{db: db},
	}
	query := "system_name = \\? AND request_id = \\?"
	mock.ExpectQuery(query).WithArgs("A", "req-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1"); err != nil || !exists {
		t.Fatalf("expected shared MySQL hit, got exists=%v err=%v", exists, err)
	}
	// A shared hit must not populate a local cache: the next call queries MySQL.
	mock.ExpectQuery(query).WithArgs("A", "req-1").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(1))
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-1"); err != nil || !exists {
		t.Fatalf("expected second shared MySQL hit, got exists=%v err=%v", exists, err)
	}

	mock.ExpectQuery(query).WithArgs("A", "req-2").WillReturnError(errors.New("connection refused"))
	if exists, err := store.ExistsSuccessfulRequest(context.Background(), "A", "req-2"); err != nil || exists {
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

func TestRecentFailuresBucketsAggregateAndExpire(t *testing.T) {
	store := &AsyncStore{}
	base := time.Unix(1700000000, 0)
	store.recordFailuresAt(base, 2)
	store.recordFailuresAt(base.Add(300*time.Millisecond), 3)
	if got := store.recentFailuresAt(base.Add(time.Second), time.Minute); got != 5 {
		t.Fatalf("same bucket = %d, want 5", got)
	}
	store.recordFailuresAt(base.Add(10*time.Second), 4)
	if got := store.recentFailuresAt(base.Add(10*time.Second), time.Minute); got != 9 {
		t.Fatalf("combined = %d, want 9", got)
	}
	if got := store.recentFailuresAt(base.Add(10*time.Second), 0); got != 0 {
		t.Fatalf("zero window = %d, want 0", got)
	}
	// 60s later the base bucket slot is reused; the old count must be dropped.
	store.recordFailuresAt(base.Add(60*time.Second), 1)
	if got := store.recentFailuresAt(base.Add(60*time.Second), time.Minute); got != 5 {
		t.Fatalf("after slot reuse = %d, want 5", got)
	}
	if got := store.recentFailuresAt(base.Add(61*time.Second), 50*time.Second); got != 1 {
		t.Fatalf("after window slides past bucket = %d, want 1", got)
	}
}
