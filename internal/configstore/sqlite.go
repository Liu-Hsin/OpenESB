package configstore

import (
	"context"
	"database/sql"
	"encoding/json"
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
	db   *sql.DB
	path string
}

var _ esb.ConfigRepo = (*SQLiteStore)(nil)
var _ esb.AccountRepo = (*SQLiteStore)(nil)
var _ esb.AdminAuditRepo = (*SQLiteStore)(nil)

const systemColumns = `id, system_code, description, enabled, created_at, updated_at`

const serviceColumns = `id, system_id, service_id, service_name, description, target_url,
	http_method, timeout_ms, transform_rule_json, pass_through_headers, auth_type,
	auth_username, auth_header_name, auth_credential, enabled, allow_private_target,
	created_at, updated_at`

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
	store := &SQLiteStore{db: db, path: path}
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
	if err := s.ensureSystemSchema(ctx); err != nil {
		return err
	}
	if err := s.ensureServiceSchema(ctx); err != nil {
		return err
	}
	if err := s.ensureAccountSchema(ctx); err != nil {
		return err
	}
	if err := s.ensureAdminAuditSchema(ctx); err != nil {
		return err
	}
	return nil
}

// ensureAdminAuditSchema creates the administrative audit table.
func (s *SQLiteStore) ensureAdminAuditSchema(ctx context.Context) error {
	const create = `
CREATE TABLE IF NOT EXISTS sys_admin_audit (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	actor TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL,
	target_type TEXT NOT NULL DEFAULT '',
	target_id TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sys_admin_audit_created ON sys_admin_audit(created_at);`
	for _, statement := range strings.Split(create, ";") {
		trimmed := strings.TrimSpace(statement)
		if trimmed == "" {
			continue
		}
		if _, err := s.db.ExecContext(ctx, trimmed); err != nil {
			return fmt.Errorf("initialize SQLite admin audit schema: %w", err)
		}
	}
	return nil
}

// InsertAdminAudit persists one administrative audit record.
func (s *SQLiteStore) InsertAdminAudit(ctx context.Context, entry *esb.AdminAuditEntry) error {
	if entry == nil {
		return errors.New("admin audit entry is required")
	}
	created := entry.CreatedAt
	if created <= 0 {
		created = time.Now().UnixMilli()
	}
	detail := entry.Detail
	if len(detail) > 8192 {
		detail = detail[:8192]
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO sys_admin_audit
		(actor, role, action, target_type, target_id, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		entry.Actor, entry.Role, entry.Action, entry.TargetType, entry.TargetID, detail, created)
	if err != nil {
		return fmt.Errorf("insert admin audit: %w", err)
	}
	if id, err := result.LastInsertId(); err == nil {
		entry.ID = id
	}
	entry.CreatedAt = created
	return nil
}

// ListAdminAudit returns the newest administrative audit records first.
func (s *SQLiteStore) ListAdminAudit(ctx context.Context, limit int) ([]esb.AdminAuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, actor, role, action, target_type, target_id, detail, created_at
		FROM sys_admin_audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list admin audit: %w", err)
	}
	defer rows.Close()
	items := make([]esb.AdminAuditEntry, 0)
	for rows.Next() {
		var item esb.AdminAuditEntry
		if err := rows.Scan(&item.ID, &item.Actor, &item.Role, &item.Action,
			&item.TargetType, &item.TargetID, &item.Detail, &item.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan admin audit: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate admin audit: %w", err)
	}
	return items, nil
}

// DeleteAdminAuditBefore removes administrative audit records created before
// cutoffMillis (Unix epoch milliseconds) and returns the removed row count.
// It backs the ESB_ADMIN_AUDIT_RETENTION_DAYS retention job so sys_admin_audit
// does not grow without bound.
func (s *SQLiteStore) DeleteAdminAuditBefore(ctx context.Context, cutoffMillis int64) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM sys_admin_audit WHERE created_at < ?`, cutoffMillis)
	if err != nil {
		return 0, fmt.Errorf("delete admin audit before cutoff: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("delete admin audit before cutoff: %w", err)
	}
	return removed, nil
}

// ensureSystemSchema creates the system table and migrates legacy layouts.
//
// Legacy databases stored a NOT NULL UNIQUE system_name column that carried
// the X-ESB-System-Name header value. The identifier is now system_code alone,
// so system_name is folded into the free-form description and dropped.
func (s *SQLiteStore) ensureSystemSchema(ctx context.Context) error {
	const create = `
CREATE TABLE IF NOT EXISTS sys_system (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	system_code TEXT NOT NULL UNIQUE,
	description TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);`
	if _, err := s.db.ExecContext(ctx, create); err != nil {
		return fmt.Errorf("initialize SQLite config schema: %w", err)
	}
	legacy, err := s.hasColumn(ctx, "sys_system", "system_name")
	if err != nil {
		return err
	}
	if !legacy {
		return nil
	}
	backup, err := s.backupBeforeMigration(ctx)
	if err != nil {
		return fmt.Errorf("backup SQLite config before system schema migration: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
		return fmt.Errorf("disable foreign keys for system migration: %w", err)
	}
	restoreFK := true
	defer func() {
		if restoreFK {
			_, _ = s.db.ExecContext(ctx, "PRAGMA foreign_keys=ON")
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin system config migration: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	statements := []string{
		`DROP TABLE IF EXISTS sys_system_migrated`,
		`CREATE TABLE sys_system_migrated (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			system_code TEXT NOT NULL UNIQUE,
			description TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`INSERT INTO sys_system_migrated (id, system_code, description, enabled, created_at, updated_at)
			SELECT id, system_code,
				CASE WHEN TRIM(COALESCE(description, '')) <> '' THEN description ELSE system_name END,
				enabled, created_at, updated_at FROM sys_system`,
		`DROP TABLE sys_system`,
		`ALTER TABLE sys_system_migrated RENAME TO sys_system`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			if backup != "" {
				return fmt.Errorf("migrate system config schema (backup at %s): %w", backup, err)
			}
			return fmt.Errorf("migrate system config schema: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit system config migration: %w", err)
	}
	committed = true
	if _, err := s.db.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		return fmt.Errorf("restore foreign keys after system migration: %w", err)
	}
	restoreFK = false
	return s.verifyForeignKeys(ctx)
}

// backupBeforeMigration writes a consistent copy of the on-disk database with
// VACUUM INTO before a destructive schema migration. In-memory and URI
// databases are skipped. An existing backup file is never overwritten; a
// timestamped name is used instead.
func (s *SQLiteStore) backupBeforeMigration(ctx context.Context) (string, error) {
	if s.path == "" || s.path == ":memory:" || strings.HasPrefix(s.path, "file:") {
		return "", nil
	}
	abs, err := filepath.Abs(s.path)
	if err != nil {
		return "", fmt.Errorf("resolve SQLite path: %w", err)
	}
	backup := abs + ".pre-migration.bak"
	if _, err := os.Stat(backup); err == nil {
		stamp := time.Now().UTC().Format("20060102T150405.000000000")
		backup = abs + ".pre-migration-" + stamp + ".bak"
		for suffix := 1; ; suffix++ {
			if _, err := os.Stat(backup); err != nil {
				break
			}
			backup = fmt.Sprintf("%s.pre-migration-%s-%d.bak", abs, stamp, suffix)
		}
	}
	quoted := "'" + strings.ReplaceAll(backup, "'", "''") + "'"
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO "+quoted); err != nil {
		return "", err
	}
	return backup, nil
}

// ensureServiceSchema creates the service table and adds columns that older
// databases are missing. New columns are appended so existing rows keep
// working with their defaults.
func (s *SQLiteStore) ensureServiceSchema(ctx context.Context) error {
	const create = `
CREATE TABLE IF NOT EXISTS sys_service (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	system_id INTEGER NOT NULL REFERENCES sys_system(id) ON DELETE RESTRICT,
	service_id TEXT NOT NULL,
	service_name TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	target_url TEXT NOT NULL,
	http_method TEXT NOT NULL DEFAULT 'POST',
	timeout_ms INTEGER NOT NULL DEFAULT 10000 CHECK (timeout_ms > 0),
	transform_rule_json TEXT NOT NULL DEFAULT '',
	pass_through_headers TEXT NOT NULL DEFAULT '[]',
	auth_type TEXT NOT NULL DEFAULT 'none',
	auth_username TEXT NOT NULL DEFAULT '',
	auth_header_name TEXT NOT NULL DEFAULT '',
	auth_credential TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	allow_private_target INTEGER NOT NULL DEFAULT 0 CHECK (allow_private_target IN (0, 1)),
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	UNIQUE (system_id, service_id)
);
CREATE INDEX IF NOT EXISTS idx_sys_service_system_id ON sys_service(system_id);`
	for _, statement := range strings.Split(create, ";") {
		trimmed := strings.TrimSpace(statement)
		if trimmed == "" {
			continue
		}
		if _, err := s.db.ExecContext(ctx, trimmed); err != nil {
			return fmt.Errorf("initialize SQLite service schema: %w", err)
		}
	}
	additions := []struct {
		column string
		define string
	}{
		{"description", "TEXT NOT NULL DEFAULT ''"},
		{"pass_through_headers", "TEXT NOT NULL DEFAULT '[]'"},
		{"auth_type", "TEXT NOT NULL DEFAULT 'none'"},
		{"auth_username", "TEXT NOT NULL DEFAULT ''"},
		{"auth_header_name", "TEXT NOT NULL DEFAULT ''"},
		{"auth_credential", "TEXT NOT NULL DEFAULT ''"},
		{"allow_private_target", "INTEGER NOT NULL DEFAULT 0 CHECK (allow_private_target IN (0, 1))"},
	}
	for _, addition := range additions {
		exists, err := s.hasColumn(ctx, "sys_service", addition.column)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		statement := "ALTER TABLE sys_service ADD COLUMN " + addition.column + " " + addition.define
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("add service column %s: %w", addition.column, err)
		}
	}
	return nil
}

func (s *SQLiteStore) hasColumn(ctx context.Context, table, column string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return false, fmt.Errorf("inspect %s schema: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, fmt.Errorf("scan %s schema: %w", table, err)
		}
		if name == column {
			return true, rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("iterate %s schema: %w", table, err)
	}
	return false, nil
}

func (s *SQLiteStore) verifyForeignKeys(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("check foreign keys: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("foreign key check failed after schema migration")
	}
	return rows.Err()
}

func (s *SQLiteStore) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *SQLiteStore) Close() error                   { return s.db.Close() }

func (s *SQLiteStore) GetSystemByCode(ctx context.Context, code string) (*esb.System, error) {
	var value esb.System
	var enabled int
	err := s.db.QueryRowContext(ctx, `SELECT `+systemColumns+` FROM sys_system WHERE system_code = ?`, code).
		Scan(&value.ID, &value.SystemCode, &value.Description, &enabled, &value.CreatedAt, &value.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read system: %w", err)
	}
	value.Enabled = enabled != 0
	return &value, nil
}

func (s *SQLiteStore) GetService(ctx context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	query := `SELECT ` + serviceColumns + ` FROM sys_service WHERE system_id = ? AND service_id = ?`
	value, err := scanService(s.db.QueryRowContext(ctx, query, systemID, serviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read service: %w", err)
	}
	return value, nil
}

func (s *SQLiteStore) GetServiceByID(ctx context.Context, id int64) (*esb.Service, error) {
	query := `SELECT ` + serviceColumns + ` FROM sys_service WHERE id = ?`
	value, err := scanService(s.db.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read service: %w", err)
	}
	return value, nil
}

func (s *SQLiteStore) ListSystems(ctx context.Context) ([]esb.System, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+systemColumns+` FROM sys_system ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list systems: %w", err)
	}
	defer rows.Close()
	items := make([]esb.System, 0)
	for rows.Next() {
		var item esb.System
		var enabled int
		if err := rows.Scan(&item.ID, &item.SystemCode, &item.Description,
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
		(system_code, description, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)`, item.SystemCode, item.Description, boolInt(item.Enabled), now, now)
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
	result, err := s.db.ExecContext(ctx, `UPDATE sys_system SET system_code = ?, description = ?,
		enabled = ?, updated_at = ? WHERE id = ?`,
		item.SystemCode, item.Description, boolInt(item.Enabled), now, item.ID)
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
	query := `SELECT ` + serviceColumns + ` FROM sys_service`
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
	headers, err := encodeHeaderList(item.PassThroughHeaders)
	if err != nil {
		return fmt.Errorf("encode pass-through headers: %w", err)
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `INSERT INTO sys_service
		(system_id, service_id, service_name, description, target_url, http_method, timeout_ms,
		 transform_rule_json, pass_through_headers, auth_type, auth_username, auth_header_name,
		 auth_credential, enabled, allow_private_target, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, item.SystemID, item.ServiceID,
		item.ServiceName, item.Description, item.TargetURL, item.HTTPMethod, item.TimeoutMS,
		item.TransformRuleJSON, headers, item.AuthType, item.AuthUsername, item.AuthHeaderName,
		item.AuthCredential, boolInt(item.Enabled), boolInt(item.AllowPrivateTarget), now, now)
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
	headers, err := encodeHeaderList(item.PassThroughHeaders)
	if err != nil {
		return fmt.Errorf("encode pass-through headers: %w", err)
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `UPDATE sys_service SET system_id = ?, service_id = ?,
		service_name = ?, description = ?, target_url = ?, http_method = ?, timeout_ms = ?,
		transform_rule_json = ?, pass_through_headers = ?, auth_type = ?, auth_username = ?,
		auth_header_name = ?, auth_credential = ?, enabled = ?, allow_private_target = ?,
		updated_at = ? WHERE id = ?`,
		item.SystemID, item.ServiceID, item.ServiceName, item.Description, item.TargetURL,
		item.HTTPMethod, item.TimeoutMS, item.TransformRuleJSON, headers, item.AuthType,
		item.AuthUsername, item.AuthHeaderName, item.AuthCredential, boolInt(item.Enabled),
		boolInt(item.AllowPrivateTarget), now, item.ID)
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
	var headers string
	err := row.Scan(&item.ID, &item.SystemID, &item.ServiceID, &item.ServiceName, &item.Description,
		&item.TargetURL, &item.HTTPMethod, &item.TimeoutMS, &item.TransformRuleJSON, &headers,
		&item.AuthType, &item.AuthUsername, &item.AuthHeaderName, &item.AuthCredential,
		&enabled, &allowPrivateTarget, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		return nil, err
	}
	item.Enabled = enabled != 0
	item.AllowPrivateTarget = allowPrivateTarget != 0
	decoded, err := decodeHeaderList(headers)
	if err != nil {
		return nil, err
	}
	item.PassThroughHeaders = decoded
	return &item, nil
}

func encodeHeaderList(values []string) (string, error) {
	if len(values) == 0 {
		return "[]", nil
	}
	data, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func decodeHeaderList(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal([]byte(trimmed), &values); err != nil {
		return nil, fmt.Errorf("decode pass-through headers: %w", err)
	}
	return values, nil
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
