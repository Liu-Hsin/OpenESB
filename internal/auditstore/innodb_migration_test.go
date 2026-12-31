package auditstore

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestEnsureCallLogInnoDBMigratesLegacyMyISAM(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT ENGINE FROM information_schema.TABLES")).
		WillReturnRows(sqlmock.NewRows([]string{"ENGINE"}).AddRow("MyISAM"))
	mock.ExpectExec(regexp.QuoteMeta(callLogInnoDBMigrateSQL)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	ensureCallLogInnoDB(context.Background(), store.db, discardLogger())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureCallLogInnoDBSkipsInnoDBEngine(t *testing.T) {
	for _, engine := range []string{"InnoDB", "InnoDB  ", "innodb"} {
		store, mock := mockStore(t)
		mock.ExpectQuery(regexp.QuoteMeta("SELECT ENGINE FROM information_schema.TABLES")).
			WillReturnRows(sqlmock.NewRows([]string{"ENGINE"}).AddRow(engine))
		// No ALTER expectation: any exec would fail sqlmock.
		ensureCallLogInnoDB(context.Background(), store.db, discardLogger())
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("engine %q: %v", engine, err)
		}
	}
}

func TestEnsureCallLogInnoDBSkipsMissingTable(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT ENGINE FROM information_schema.TABLES")).
		WillReturnRows(sqlmock.NewRows([]string{"ENGINE"}))
	ensureCallLogInnoDB(context.Background(), store.db, discardLogger())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureCallLogInnoDBToleratesInspectionFailure(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT ENGINE FROM information_schema.TABLES")).
		WillReturnError(errors.New("information_schema unavailable"))
	ensureCallLogInnoDB(context.Background(), store.db, discardLogger())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureCallLogInnoDBToleratesMigrationFailure(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT ENGINE FROM information_schema.TABLES")).
		WillReturnRows(sqlmock.NewRows([]string{"ENGINE"}).AddRow("MyISAM"))
	mock.ExpectExec(regexp.QuoteMeta(callLogInnoDBMigrateSQL)).
		WillReturnError(errors.New("lock wait timeout"))
	// The failure must be swallowed, not panic or block.
	ensureCallLogInnoDB(context.Background(), store.db, discardLogger())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureCallLogInnoDBMigrationSQLIsSingleStatement(t *testing.T) {
	for _, forbidden := range []string{";", "BEGIN", "COMMIT"} {
		if contains := regexp.MustCompile(forbidden).MatchString(callLogInnoDBMigrateSQL); contains {
			t.Errorf("migration SQL must be a single statement, found %q", forbidden)
		}
	}
}
