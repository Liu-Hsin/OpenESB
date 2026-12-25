package configstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
	_ "modernc.org/sqlite"
)

type SQLiteConfig struct {
	Path string
}

type SQLiteStore struct {
	db *sql.DB
}

var _ esb.ConfigRepo = (*SQLiteStore)(nil)

func NewSQLite(cfg SQLiteConfig) (*SQLiteStore, error) {
	path := strings.TrimSpace(cfg.Path)
	if path == "" {
		path = "./data/esb_config.db"
	}
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, fmt.Errorf("create SQLite directory: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open SQLite config database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store := &SQLiteStore{db: db}
	if err := store.initialize(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *SQLiteStore) initialize(ctx context.Context) error {
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
	} {
		if _, err := s.db.ExecContext(ctx, pragma); err != nil {
			return fmt.Errorf("configure SQLite (%s): %w", pragma, err)
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS sys_system (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	system_code TEXT NOT NULL UNIQUE,
	system_name TEXT NOT NULL UNIQUE,
	description TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sys_service (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	system_id INTEGER NOT NULL REFERENCES sys_system(id) ON DELETE RESTRICT,
	service_id TEXT NOT NULL,
	service_name TEXT NOT NULL DEFAULT '',
	target_url TEXT NOT NULL,
	http_method TEXT NOT NULL DEFAULT 'POST',
	timeout_ms INTEGER NOT NULL DEFAULT 10000 CHECK (timeout_ms > 0),
	transform_rule_json TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	allow_private_target INTEGER NOT NULL DEFAULT 0 CHECK (allow_private_target IN (0, 1)),
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	UNIQUE (system_id, service_id)
);
CREATE INDEX IF NOT EXISTS idx_sys_service_system_id ON sys_service(system_id);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("initialize SQLite config schema: %w", err)
	}
	if err := s.ensureServicePrivateTargetColumn(ctx); err != nil {
		return err
	}
	return nil
}

func (s *SQLiteStore) ensureServicePrivateTargetColumn(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info(sys_service)")
	if err != nil {
		return fmt.Errorf("inspect service config schema: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return fmt.Errorf("scan service config schema: %w", err)
		}
		if name == "allow_private_target" {
			return rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate service config schema: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE sys_service
		ADD COLUMN allow_private_target INTEGER NOT NULL DEFAULT 0
		CHECK (allow_private_target IN (0, 1))`); err != nil {
		return fmt.Errorf("add private target service setting: %w", err)
	}
	return nil
}

func (s *SQLiteStore) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *SQLiteStore) Close() error                   { return s.db.Close() }

func (s *SQLiteStore) GetSystemByCode(ctx context.Context, code string) (*esb.System, error) {
	return s.getSystem(ctx, "system_code", code)
}

func (s *SQLiteStore) GetSystemByName(ctx context.Context, name string) (*esb.System, error) {
	return s.getSystem(ctx, "system_name", name)
}

func (s *SQLiteStore) getSystem(ctx context.Context, column, value string) (*esb.System, error) {
	if column != "system_code" && column != "system_name" {
		return nil, errors.New("invalid system lookup")
	}
	var valueOut esb.System
	var enabled int
	err := s.db.QueryRowContext(ctx, `SELECT id, system_code, system_name, description,
		enabled, created_at, updated_at FROM sys_system WHERE `+column+` = ?`, value).
		Scan(&valueOut.ID, &valueOut.SystemCode, &valueOut.SystemName, &valueOut.Description,
			&enabled, &valueOut.CreatedAt, &valueOut.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read system: %w", err)
	}
	valueOut.Enabled = enabled != 0
	return &valueOut, nil
}

func (s *SQLiteStore) GetService(ctx context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	value, err := scanService(s.db.QueryRowContext(ctx, `SELECT id, system_id, service_id,
		service_name, target_url, http_method, timeout_ms, transform_rule_json, enabled,
		allow_private_target, created_at, updated_at FROM sys_service WHERE system_id = ? AND service_id = ?`,
		systemID, serviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read service: %w", err)
	}
	return value, nil
}

func (s *SQLiteStore) ListSystems(ctx context.Context) ([]esb.System, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, system_code, system_name, description,
		enabled, created_at, updated_at FROM sys_system ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list systems: %w", err)
	}
	defer rows.Close()
	items := make([]esb.System, 0)
	for rows.Next() {
		var item esb.System
		var enabled int
		if err := rows.Scan(&item.ID, &item.SystemCode, &item.SystemName, &item.Description,
			&enabled, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan system: %w", err)
		}
		item.Enabled = enabled != 0
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate systems: %w", err)
	}
	return items, nil
}

func (s *SQLiteStore) CreateSystem(ctx context.Context, item *esb.System) error {
	if item == nil {
		return errors.New("system is required")
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `INSERT INTO sys_system
		(system_code, system_name, description, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`, item.SystemCode, item.SystemName, item.Description,
		boolInt(item.Enabled), now, now)
	if err != nil {
		return mapSQLiteError("create system", err)
	}
	item.ID, err = result.LastInsertId()
	if err != nil {
		return fmt.Errorf("read system ID: %w", err)
	}
	item.CreatedAt, item.UpdatedAt = now, now
	return nil
}

func (s *SQLiteStore) UpdateSystem(ctx context.Context, item *esb.System) error {
	if item == nil || item.ID < 1 {
		return errors.New("valid system is required")
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `UPDATE sys_system SET system_code = ?, system_name = ?,
		description = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		item.SystemCode, item.SystemName, item.Description, boolInt(item.Enabled), now, item.ID)
	if err != nil {
		return mapSQLiteError("update system", err)
	}
	if err := requireChanged(result); err != nil {
		return err
	}
	item.UpdatedAt = now
	return nil
}

func (s *SQLiteStore) DeleteSystem(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM sys_system WHERE id = ?", id)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "foreign key constraint failed") {
			return esb.ErrSystemHasServices
		}
		return fmt.Errorf("delete system: %w", err)
	}
	return requireChanged(result)
}

func (s *SQLiteStore) ListServices(ctx context.Context, systemID int64) ([]esb.Service, error) {
	query := `SELECT id, system_id, service_id, service_name, target_url, http_method,
		timeout_ms, transform_rule_json, enabled, allow_private_target, created_at, updated_at FROM sys_service`
	args := make([]any, 0, 1)
	if systemID > 0 {
		query += " WHERE system_id = ?"
		args = append(args, systemID)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id", args...)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	defer rows.Close()
	items := make([]esb.Service, 0)
	for rows.Next() {
		item, err := scanService(rows)
		if err != nil {
			return nil, fmt.Errorf("scan service: %w", err)
		}
		items = append(items, *item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate services: %w", err)
	}
	return items, nil
}

func (s *SQLiteStore) CreateService(ctx context.Context, item *esb.Service) error {
	if item == nil {
		return errors.New("service is required")
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `INSERT INTO sys_service
		(system_id, service_id, service_name, target_url, http_method, timeout_ms,
		 transform_rule_json, enabled, allow_private_target, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, item.SystemID, item.ServiceID,
		item.ServiceName, item.TargetURL, item.HTTPMethod, item.TimeoutMS,
		item.TransformRuleJSON, boolInt(item.Enabled), boolInt(item.AllowPrivateTarget), now, now)
	if err != nil {
		return mapSQLiteError("create service", err)
	}
	item.ID, err = result.LastInsertId()
	if err != nil {
		return fmt.Errorf("read service ID: %w", err)
	}
	item.CreatedAt, item.UpdatedAt = now, now
	return nil
}

func (s *SQLiteStore) UpdateService(ctx context.Context, item *esb.Service) error {
	if item == nil || item.ID < 1 {
		return errors.New("valid service is required")
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `UPDATE sys_service SET system_id = ?, service_id = ?,
		service_name = ?, target_url = ?, http_method = ?, timeout_ms = ?,
		transform_rule_json = ?, enabled = ?, allow_private_target = ?, updated_at = ? WHERE id = ?`,
		item.SystemID, item.ServiceID, item.ServiceName, item.TargetURL, item.HTTPMethod,
		item.TimeoutMS, item.TransformRuleJSON, boolInt(item.Enabled), boolInt(item.AllowPrivateTarget), now, item.ID)
	if err != nil {
		return mapSQLiteError("update service", err)
	}
	if err := requireChanged(result); err != nil {
		return err
	}
	item.UpdatedAt = now
	return nil
}

func (s *SQLiteStore) DeleteService(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM sys_service WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete service: %w", err)
	}
	return requireChanged(result)
}

type scanner interface {
	Scan(...any) error
}

func scanService(row scanner) (*esb.Service, error) {
	var item esb.Service
	var enabled, allowPrivateTarget int
	err := row.Scan(&item.ID, &item.SystemID, &item.ServiceID, &item.ServiceName,
		&item.TargetURL, &item.HTTPMethod, &item.TimeoutMS, &item.TransformRuleJSON,
		&enabled, &allowPrivateTarget, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		return nil, err
	}
	item.Enabled = enabled != 0
	item.AllowPrivateTarget = allowPrivateTarget != 0
	return &item, nil
}

func mapSQLiteError(action string, err error) error {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "unique constraint failed"):
		return fmt.Errorf("%s: %w", action, esb.ErrDuplicate)
	case strings.Contains(message, "foreign key constraint failed"):
		return fmt.Errorf("%s: %w", action, esb.ErrNotFound)
	default:
		return fmt.Errorf("%s: %w", action, err)
	}
}

func requireChanged(result sql.Result) error {
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check affected row count: %w", err)
	}
	if count == 0 {
		return esb.ErrNotFound
	}
	return nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
