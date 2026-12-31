package auditstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/openesb/forwardmq/pkg/esb"
)

type MySQLConfig struct {
	DSN          string
	MaxOpenConns int
	MaxIdleConns int
}

type MySQLStore struct {
	db *sql.DB
}

var (
	_ esb.AuditRepo      = (*MySQLStore)(nil)
	_ esb.RequestClaimer = (*MySQLStore)(nil)
)

// Connection freshness tuning: idle connections are the observed source of
// first-query failures ("invalid connection" after the OS or MySQL silently
// reaps a loopback connection). A short idle deadline retires stale pooled
// connections before they can be handed to a query; a 5-minute lifetime
// stays far below MySQL's default wait_timeout (28800s).
const (
	connMaxLifetime = 5 * time.Minute
	connMaxIdleTime = 60 * time.Second
)

func applyFreshnessTuning(db *sql.DB) {
	db.SetConnMaxLifetime(connMaxLifetime)
	db.SetConnMaxIdleTime(connMaxIdleTime)
}

// Warmup primes up to n pool connections in a background goroutine so the
// first admin query never hits an empty or stale pool. It never blocks the
// caller and never fails the process: if the database is unreachable the
// failure is logged and the lazy-open contract is preserved.
func (s *MySQLStore) Warmup(n int, logger *slog.Logger) {
	if n < 1 {
		n = 1
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for i := 0; i < n; i++ {
			conn, err := s.db.Conn(ctx)
			if err != nil {
				logWarmupFailure(logger, err, i+1)
				return
			}
			if err := conn.PingContext(ctx); err != nil {
				_ = conn.Close()
				logWarmupFailure(logger, err, i+1)
				return
			}
			_ = conn.Close() // returned to the pool; MaxIdleConns keeps it warm
		}
		if logger != nil {
			logger.Info("audit MySQL pool warmed up", "connections", n)
		}
	}()
}

func logWarmupFailure(logger *slog.Logger, err error, attempt int) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("audit MySQL pool warmup failed; first query may open a fresh connection",
		"error", err, "attempt", attempt)
}

// NewLazyMySQL opens the MySQL driver without pinging or creating the schema.
// It lets the admin process start even while the audit database is unavailable.
func NewLazyMySQL(cfg MySQLConfig) (*MySQLStore, error) {
	dsn := strings.TrimSpace(cfg.DSN)
	if dsn == "" {
		return nil, fmt.Errorf("MySQL DSN is required")
	}
	if cfg.MaxOpenConns <= 0 {
		cfg.MaxOpenConns = 32
	}
	if cfg.MaxIdleConns <= 0 {
		cfg.MaxIdleConns = 16
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open MySQL audit database: %w", err)
	}
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	applyFreshnessTuning(db)
	return &MySQLStore{db: db}, nil
}

func NewMySQL(cfg MySQLConfig) (*MySQLStore, error) {
	dsn := strings.TrimSpace(cfg.DSN)
	if dsn == "" {
		return nil, fmt.Errorf("MySQL DSN is required")
	}
	if cfg.MaxOpenConns <= 0 {
		cfg.MaxOpenConns = 32
	}
	if cfg.MaxIdleConns <= 0 {
		cfg.MaxIdleConns = 16
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open MySQL audit database: %w", err)
	}
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	applyFreshnessTuning(db)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping MySQL audit database: %w", err)
	}
	if _, err := db.ExecContext(ctx, auditSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize MySQL audit schema: %w", err)
	}
	if _, err := db.ExecContext(ctx, requestClaimSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize MySQL request claim schema: %w", err)
	}
	if err := ensureRequestClaimSystemCode(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate MySQL request claim schema: %w", err)
	}
	// The migration context is deliberately independent of the 5s bootstrap
	// timeout above: rebuilding a large legacy MyISAM table can legitimately
	// take minutes. Failures are logged and swallowed so a legacy database
	// that cannot be rebuilt still lets the process start.
	ensureCallLogInnoDB(context.Background(), db, nil)
	return &MySQLStore{db: db}, nil
}

const auditSchema = `CREATE TABLE IF NOT EXISTS esb_call_log (
	id BIGINT AUTO_INCREMENT PRIMARY KEY,
	request_id VARCHAR(128) NOT NULL,
	system_name VARCHAR(128) NOT NULL,
	service_id VARCHAR(128) NOT NULL,
	src_path VARCHAR(512) NOT NULL,
	target_url VARCHAR(2048) NOT NULL,
	http_method VARCHAR(16) NOT NULL,
	req_headers_json JSON NOT NULL,
	req_params_json JSON NOT NULL,
	req_body LONGTEXT,
	resp_headers_json JSON,
	resp_body LONGTEXT,
	resp_status INT,
	esb_status VARCHAR(32) NOT NULL,
	duration_ms INT NOT NULL DEFAULT 0,
	error_msg TEXT,
	retry_of_request_id VARCHAR(128) DEFAULT NULL,
	attempt_no INT NOT NULL DEFAULT 1,
	created_at DATETIME(3) NOT NULL,
	INDEX idx_request_id (request_id),
	INDEX idx_created_at (created_at),
	INDEX idx_system_service (system_name, service_id),
	INDEX idx_retry_of (retry_of_request_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

// requestClaimSchema is kept separate from auditSchema because MySQL drivers
// do not execute multiple statements in one Exec unless multiStatements=true.
// system_code matches the 128-char system code limit enforced by the admin API
// and esb_call_log.system_name; ensureRequestClaimSystemCode widens older tables.
const requestClaimSchema = `CREATE TABLE IF NOT EXISTS esb_request_claim (
	system_code VARCHAR(128) NOT NULL,
	request_id VARCHAR(128) NOT NULL,
	claim_status VARCHAR(16) NOT NULL,
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL,
	PRIMARY KEY (system_code, request_id),
	INDEX idx_claim_status (claim_status, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

const (
	// requestClaimSystemCodeLen is the column width for system_code in both the
	// claim table and esb_call_log.system_name.
	requestClaimSystemCodeLen = 128

	requestClaimSystemCodeCheckSQL = `SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'esb_request_claim' AND COLUMN_NAME = 'system_code'`

	requestClaimSystemCodeAlterSQL = `ALTER TABLE esb_request_claim MODIFY COLUMN system_code VARCHAR(128) NOT NULL`

	callLogEngineCheckSQL = `SELECT ENGINE FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'esb_call_log'`

	callLogInnoDBMigrateSQL = `ALTER TABLE esb_call_log ENGINE=InnoDB, CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci`
)

// ensureRequestClaimSystemCode widens esb_request_claim.system_code on tables
// created before the column matched the 128-char system code limit. It only
// issues ALTER when information_schema reports a width below 128; an absent
// row or an already-wide column is a no-op. Callers that run against mocks or
// restricted schemas may ignore the returned error.
func ensureRequestClaimSystemCode(ctx context.Context, db *sql.DB) error {
	var length sql.NullInt64
	err := db.QueryRowContext(ctx, requestClaimSystemCodeCheckSQL).Scan(&length)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect esb_request_claim.system_code width: %w", err)
	}
	if !length.Valid || length.Int64 >= requestClaimSystemCodeLen {
		return nil
	}
	if _, err := db.ExecContext(ctx, requestClaimSystemCodeAlterSQL); err != nil {
		return fmt.Errorf("widen esb_request_claim.system_code: %w", err)
	}
	return nil
}

// ensureCallLogInnoDB migrates a legacy esb_call_log table from MyISAM (the
// utf8mb3 era default) to InnoDB + utf8mb4 in a single ALTER. It is
// idempotent: tables already running InnoDB are skipped after an
// information_schema lookup. Failures are logged as warnings and swallowed so
// a legacy database that cannot be rebuilt does not block startup; the
// migration is simply retried on the next start. Compatibility notes: the
// MyISAM→InnoDB conversion locks and rebuilds the table, so the first
// upgrade should run in a low-traffic window; the utf8mb4 conversion removes
// the utf8mb3 write restrictions of the legacy columns.
func ensureCallLogInnoDB(ctx context.Context, db *sql.DB, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	var engine string
	err := db.QueryRowContext(ctx, callLogEngineCheckSQL).Scan(&engine)
	if errors.Is(err, sql.ErrNoRows) {
		// Table absent: auditSchema's CREATE TABLE IF NOT EXISTS owns creation.
		return
	}
	if err != nil {
		logger.Warn("esb_call_log engine inspection failed; skipping InnoDB migration", "error", err)
		return
	}
	if strings.EqualFold(strings.TrimSpace(engine), "InnoDB") {
		return
	}
	started := time.Now()
	logger.Info("migrating esb_call_log to InnoDB/utf8mb4; this locks and rebuilds the table",
		"current_engine", engine)
	if _, err := db.ExecContext(ctx, callLogInnoDBMigrateSQL); err != nil {
		logger.Warn("esb_call_log InnoDB migration failed; keeping legacy engine until next start",
			"current_engine", engine, "duration_ms", time.Since(started).Milliseconds(), "error", err)
		return
	}
	logger.Info("esb_call_log migrated to InnoDB/utf8mb4",
		"previous_engine", engine, "duration_ms", time.Since(started).Milliseconds())
}

func (s *MySQLStore) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *MySQLStore) Close() error                   { return s.db.Close() }

// ClaimRequest atomically reserves (systemCode, requestID) using the composite
// primary key. A duplicate-key error means another worker already claimed this
// pair, so (false, nil) is returned; other database errors are surfaced.
func (s *MySQLStore) ClaimRequest(ctx context.Context, systemCode, requestID string) (bool, error) {
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `INSERT INTO esb_request_claim
		(system_code, request_id, claim_status, created_at, updated_at)
		VALUES (?, ?, 'CLAIMED', ?, ?)`, systemCode, requestID, now, now)
	if err != nil {
		var mysqlErr *gomysql.MySQLError
		if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
			return false, nil
		}
		return false, fmt.Errorf("claim request: %w", err)
	}
	return true, nil
}

// CompleteRequest marks a claimed request as successfully forwarded.
func (s *MySQLStore) CompleteRequest(ctx context.Context, systemCode, requestID, status string) error {
	if len(status) > 16 {
		status = status[:16]
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE esb_request_claim SET claim_status = ?, updated_at = ? WHERE system_code = ? AND request_id = ?`,
		status, time.Now().UnixMilli(), systemCode, requestID)
	if err != nil {
		return fmt.Errorf("complete request claim: %w", err)
	}
	return nil
}

// ReleaseRequest removes a claim after a failed forward so the same
// (systemCode, requestID) can be claimed again on manual retry.
func (s *MySQLStore) ReleaseRequest(ctx context.Context, systemCode, requestID string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM esb_request_claim WHERE system_code = ? AND request_id = ?`,
		systemCode, requestID)
	if err != nil {
		return fmt.Errorf("release request claim: %w", err)
	}
	return nil
}

// ReapStaleClaims deletes claims that are still CLAIMED with an updated_at
// older than beforeMillis. It lets a background reaper release rows leaked by
// a crashed process so a request_id is not locked forever. It returns the
// number of rows removed.
func (s *MySQLStore) ReapStaleClaims(ctx context.Context, beforeMillis int64) (int64, error) {
	result, err := s.db.ExecContext(ctx,
		`DELETE FROM esb_request_claim WHERE claim_status = 'CLAIMED' AND updated_at < ?`,
		beforeMillis)
	if err != nil {
		return 0, fmt.Errorf("reap stale request claims: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("reap stale request claims: %w", err)
	}
	return removed, nil
}
