package auditstore

import (
	"context"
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
	if err := store.flushBatch(context.Background(), batch); err != nil {
		t.Fatal(err)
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
