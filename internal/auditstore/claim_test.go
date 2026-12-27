package auditstore

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	gomysql "github.com/go-sql-driver/mysql"
)

func TestRequestClaimSchemaDefinesCompositePrimaryKey(t *testing.T) {
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS esb_request_claim",
		"system_code VARCHAR(128) NOT NULL",
		"request_id VARCHAR(128) NOT NULL",
		"claim_status VARCHAR(16) NOT NULL",
		"created_at BIGINT NOT NULL",
		"updated_at BIGINT NOT NULL",
		"PRIMARY KEY (system_code, request_id)",
		"INDEX idx_claim_status (claim_status, updated_at)",
	} {
		if !strings.Contains(requestClaimSchema, want) {
			t.Errorf("requestClaimSchema missing %q", want)
		}
	}
}

func TestEnsureRequestClaimSystemCodeWidensNarrowColumn(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS")).
		WillReturnRows(sqlmock.NewRows([]string{"CHARACTER_MAXIMUM_LENGTH"}).AddRow(64))
	mock.ExpectExec(regexp.QuoteMeta(requestClaimSystemCodeAlterSQL)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	if err := ensureRequestClaimSystemCode(context.Background(), store.db); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureRequestClaimSystemCodeSkipsWideColumn(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS")).
		WillReturnRows(sqlmock.NewRows([]string{"CHARACTER_MAXIMUM_LENGTH"}).AddRow(128))
	if err := ensureRequestClaimSystemCode(context.Background(), store.db); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureRequestClaimSystemCodeToleratesMissingColumnRow(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS")).
		WillReturnRows(sqlmock.NewRows([]string{"CHARACTER_MAXIMUM_LENGTH"}))
	if err := ensureRequestClaimSystemCode(context.Background(), store.db); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureRequestClaimSystemCodeSurfacesQueryError(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS")).
		WillReturnError(errors.New("information_schema unavailable"))
	if err := ensureRequestClaimSystemCode(context.Background(), store.db); err == nil {
		t.Fatal("expected query error to be surfaced")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRequestUniqueKeyConflictIsNotAnError(t *testing.T) {
	store, mock := mockStore(t)
	insert := regexp.QuoteMeta("INSERT INTO esb_request_claim")
	mock.ExpectExec(insert).
		WithArgs("A", "req-1", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	claimed, err := store.ClaimRequest(context.Background(), "A", "req-1")
	if err != nil || !claimed {
		t.Fatalf("first claim = %v, %v", claimed, err)
	}
	mock.ExpectExec(insert).
		WithArgs("A", "req-1", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnError(&gomysql.MySQLError{Number: 1062, Message: "Duplicate entry 'A-req-1' for key 'PRIMARY'"})
	claimed, err = store.ClaimRequest(context.Background(), "A", "req-1")
	if err != nil || claimed {
		t.Fatalf("duplicate claim = %v, %v; want false, nil", claimed, err)
	}
	mock.ExpectExec(insert).
		WithArgs("A", "req-2", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnError(errors.New("connection lost"))
	claimed, err = store.ClaimRequest(context.Background(), "A", "req-2")
	if err == nil || claimed {
		t.Fatalf("db error claim = %v, %v; want false, error", claimed, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteAndReleaseRequestUseSystemScopedClaims(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectExec(regexp.QuoteMeta("UPDATE esb_request_claim SET claim_status = ?, updated_at = ? WHERE system_code = ? AND request_id = ?")).
		WithArgs("OK", sqlmock.AnyArg(), "A", "req-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := store.CompleteRequest(context.Background(), "A", "req-1", "OK"); err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM esb_request_claim WHERE system_code = ? AND request_id = ?")).
		WithArgs("A", "req-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := store.ReleaseRequest(context.Background(), "A", "req-1"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncStoreClaimFailsOpenAndCountsFallback(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &AsyncStore{
		cfg:   AsyncConfig{DedupLookupTimeout: 50 * time.Millisecond},
		mysql: &MySQLStore{db: db},
	}
	insert := regexp.QuoteMeta("INSERT INTO esb_request_claim")
	mock.ExpectExec(insert).WillReturnError(errors.New("mysql unreachable"))
	claimed, err := s.ClaimRequest(context.Background(), "A", "req-1")
	if err != nil || !claimed || s.DedupFallbacks() != 1 {
		t.Fatalf("fail-open claim = %v, %v, fallbacks=%d", claimed, err, s.DedupFallbacks())
	}
	mock.ExpectExec(insert).WillReturnError(&gomysql.MySQLError{Number: 1062, Message: "Duplicate entry"})
	claimed, err = s.ClaimRequest(context.Background(), "A", "req-1")
	if err != nil || claimed || s.DedupFallbacks() != 1 {
		t.Fatalf("duplicate claim = %v, %v, fallbacks=%d", claimed, err, s.DedupFallbacks())
	}
	mock.ExpectExec(regexp.QuoteMeta("UPDATE esb_request_claim")).WillReturnError(errors.New("mysql unreachable"))
	if err := s.CompleteRequest(context.Background(), "A", "req-1", "OK"); err == nil || s.DedupFallbacks() != 2 {
		t.Fatalf("complete error=%v fallbacks=%d", err, s.DedupFallbacks())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
