package auditstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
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

var _ esb.AuditRepo = (*MySQLStore)(nil)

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
	db.SetConnMaxLifetime(30 * time.Minute)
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
	db.SetConnMaxLifetime(30 * time.Minute)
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
)`

func (s *MySQLStore) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *MySQLStore) Close() error                   { return s.db.Close() }
