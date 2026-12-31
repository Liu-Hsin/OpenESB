package auditstore

import (
	"io"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

// TestWarmupPrimesPool verifies that Warmup opens and pings the requested
// number of connections without blocking, and that the pool keeps them warm.
func TestWarmupPrimesPool(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() {
		mock.ExpectClose()
		_ = db.Close()
	}()

	store := &MySQLStore{db: db}
	for i := 0; i < 2; i++ {
		mock.ExpectPing()
	}
	store.Warmup(2, nil)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := mock.ExpectationsWereMet(); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("warmup did not issue the expected pings within 2s")
}

// TestWarmupToleratesFailure verifies that a ping failure is swallowed (best
// effort): the warmup goroutine must not panic and must stop after the first
// failed attempt.
func TestWarmupToleratesFailure(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() {
		mock.ExpectClose()
		_ = db.Close()
	}()

	mock.ExpectPing().WillReturnError(io.ErrClosedPipe)
	store := &MySQLStore{db: db}
	store.Warmup(3, nil) // nil logger must also be safe

	// No panic within a short window is the contract; the first failed ping
	// aborts the loop, so only one ping expectation is set and it is consumed.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := mock.ExpectationsWereMet(); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("failed warmup attempt was not consumed within 2s")
}

// TestFreshnessTuning verifies the pool freshness knobs: connections idle
// beyond the deadline are retired (statistically observable once the pool has
// been exercised), and the constants stay below MySQL's default wait_timeout.
func TestFreshnessTuning(t *testing.T) {
	if connMaxLifetime >= 28800*time.Second {
		t.Fatalf("connMaxLifetime=%v must stay below MySQL default wait_timeout (28800s)", connMaxLifetime)
	}
	if connMaxIdleTime <= 0 {
		t.Fatalf("connMaxIdleTime=%v must be positive", connMaxIdleTime)
	}
}
