package configstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

// hashSessionToken converts a plaintext bearer token into the hex encoded
// SHA-256 digest stored in sys_account_session.token. Only the digest is
// persisted, so a read of the configuration database cannot be replayed as a
// live session.
func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

const accountColumns = `id, username, display_name, role, enabled, password_hash, created_at, updated_at`

// ensureAccountSchema creates the account and session tables.
func (s *SQLiteStore) ensureAccountSchema(ctx context.Context) error {
	const create = `
CREATE TABLE IF NOT EXISTS sys_account (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL UNIQUE,
	display_name TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT 'viewer',
	enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	password_hash TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sys_account_session (
	token TEXT PRIMARY KEY,
	account_id INTEGER NOT NULL REFERENCES sys_account(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sys_account_session_account ON sys_account_session(account_id);
CREATE INDEX IF NOT EXISTS idx_sys_account_session_expires ON sys_account_session(expires_at);`
	for _, statement := range strings.Split(create, ";") {
		trimmed := strings.TrimSpace(statement)
		if trimmed == "" {
			continue
		}
		if _, err := s.db.ExecContext(ctx, trimmed); err != nil {
			return fmt.Errorf("initialize SQLite account schema: %w", err)
		}
	}
	return nil
}

func (s *SQLiteStore) GetAccountByID(ctx context.Context, id int64) (*esb.Account, error) {
	query := `SELECT ` + accountColumns + ` FROM sys_account WHERE id = ?`
	account, err := scanAccount(s.db.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read account: %w", err)
	}
	return account, nil
}

func (s *SQLiteStore) GetAccountByUsername(ctx context.Context, username string) (*esb.Account, error) {
	query := `SELECT ` + accountColumns + ` FROM sys_account WHERE username = ?`
	account, err := scanAccount(s.db.QueryRowContext(ctx, query, username))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read account by name: %w", err)
	}
	return account, nil
}

func (s *SQLiteStore) ListAccounts(ctx context.Context) ([]esb.Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+accountColumns+` FROM sys_account ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	defer rows.Close()
	items := make([]esb.Account, 0)
	for rows.Next() {
		account, err := scanAccount(rows)
		if err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		items = append(items, *account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate accounts: %w", err)
	}
	return items, nil
}

func (s *SQLiteStore) CreateAccount(ctx context.Context, account *esb.Account) error {
	if account == nil {
		return errors.New("account is required")
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `INSERT INTO sys_account
		(username, display_name, role, enabled, password_hash, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		account.Username, account.DisplayName, string(account.Role),
		boolInt(account.Enabled), account.PasswordHash, now, now)
	if err != nil {
		return mapSQLiteError("create account", err)
	}
	account.ID, err = result.LastInsertId()
	if err != nil {
		return fmt.Errorf("read account ID: %w", err)
	}
	account.CreatedAt, account.UpdatedAt = now, now
	return nil
}

// UpdateAccount persists new account fields. When the stored account is an
// enabled administrator and the update would disable or demote it, the
// last-admin check and the write run inside one transaction: the guard reads
// the count of other enabled administrators from the same snapshot the write
// is applied to, so two concurrent demotions can never both pass and leave
// the installation without any enabled administrator (esb.ErrLastAdmin).
func (s *SQLiteStore) UpdateAccount(ctx context.Context, account *esb.Account) error {
	if account == nil || account.ID < 1 {
		return errors.New("valid account is required")
	}
	now := time.Now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin account update: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	var currentRole string
	var currentEnabled int
	err = tx.QueryRowContext(ctx, `SELECT role, enabled FROM sys_account WHERE id = ?`, account.ID).
		Scan(&currentRole, &currentEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return esb.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read account for update: %w", err)
	}
	if currentEnabled != 0 && currentRole == string(esb.RoleAdmin) &&
		(!account.Enabled || account.Role != esb.RoleAdmin) {
		var others int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_account
			WHERE id <> ? AND enabled = 1 AND role = ?`, account.ID, string(esb.RoleAdmin)).Scan(&others); err != nil {
			return fmt.Errorf("count other enabled administrators: %w", err)
		}
		if others == 0 {
			return esb.ErrLastAdmin
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE sys_account SET username = ?, display_name = ?,
		role = ?, enabled = ?, password_hash = ?, updated_at = ? WHERE id = ?`,
		account.Username, account.DisplayName, string(account.Role),
		boolInt(account.Enabled), account.PasswordHash, now, account.ID)
	if err != nil {
		return mapSQLiteError("update account", err)
	}
	if err := requireChanged(result); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account update: %w", err)
	}
	committed = true
	account.UpdatedAt = now
	return nil
}

func (s *SQLiteStore) DeleteAccount(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM sys_account WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	return requireChanged(result)
}

func (s *SQLiteStore) CreateSession(ctx context.Context, session *esb.Session) error {
	if session == nil || session.Token == "" {
		return errors.New("session token is required")
	}
	created := time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sys_account_session
		(token, account_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hashSessionToken(session.Token), session.AccountID, created, session.ExpiresAt); err != nil {
		return mapSQLiteError("create session", err)
	}
	return nil
}

func (s *SQLiteStore) GetSession(ctx context.Context, token string) (*esb.Session, error) {
	if token == "" {
		return nil, esb.ErrNotFound
	}
	var session esb.Session
	err := s.db.QueryRowContext(ctx, `SELECT token, account_id, expires_at
		FROM sys_account_session WHERE token = ?`, hashSessionToken(token)).
		Scan(&session.Token, &session.AccountID, &session.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read session: %w", err)
	}
	return &session, nil
}

func (s *SQLiteStore) DeleteSession(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sys_account_session WHERE token = ?", hashSessionToken(token)); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *SQLiteStore) DeleteSessionsForAccount(ctx context.Context, accountID int64) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sys_account_session WHERE account_id = ?", accountID); err != nil {
		return fmt.Errorf("delete account sessions: %w", err)
	}
	return nil
}

func (s *SQLiteStore) PurgeExpiredSessions(ctx context.Context, now int64) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sys_account_session WHERE expires_at <= ?", now); err != nil {
		return fmt.Errorf("purge expired sessions: %w", err)
	}
	return nil
}

func scanAccount(row scanner) (*esb.Account, error) {
	var account esb.Account
	var role string
	var enabled int
	err := row.Scan(&account.ID, &account.Username, &account.DisplayName, &role,
		&enabled, &account.PasswordHash, &account.CreatedAt, &account.UpdatedAt)
	if err != nil {
		return nil, err
	}
	account.Role = esb.Role(role)
	account.Enabled = enabled != 0
	return &account, nil
}
