package configstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestAccountRepoCRUD(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: filepath.Join(t.TempDir(), "accounts.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	account := &esb.Account{
		Username: "alice", DisplayName: "Alice", Role: esb.RoleOperator,
		Enabled: true, PasswordHash: "hash-alice",
	}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	if account.ID == 0 || account.CreatedAt == 0 {
		t.Fatalf("account metadata was not assigned: %+v", account)
	}

	found, err := store.GetAccountByUsername(ctx, "alice")
	if err != nil || found.ID != account.ID || found.Role != esb.RoleOperator {
		t.Fatalf("GetAccountByUsername = %+v, %v", found, err)
	}
	byID, err := store.GetAccountByID(ctx, account.ID)
	if err != nil || byID.Username != "alice" {
		t.Fatalf("GetAccountByID = %+v, %v", byID, err)
	}
	if err := store.CreateAccount(ctx, &esb.Account{
		Username: "alice", Role: esb.RoleViewer, PasswordHash: "hash",
	}); !errors.Is(err, esb.ErrDuplicate) {
		t.Fatalf("duplicate account error = %v", err)
	}

	account.Role = esb.RoleAdmin
	account.Enabled = false
	if err := store.UpdateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	updated, err := store.GetAccountByID(ctx, account.ID)
	if err != nil || updated.Role != esb.RoleAdmin || updated.Enabled {
		t.Fatalf("updated account = %+v, %v", updated, err)
	}

	items, err := store.ListAccounts(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("ListAccounts = %+v, %v", items, err)
	}

	if err := store.DeleteAccount(ctx, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetAccountByID(ctx, account.ID); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("deleted account lookup error = %v", err)
	}
}

// TestUpdateAccountRejectsDemotingLastAdmin verifies the transactional
// last-admin guard. Concurrent demotions are simulated with sequential calls:
// each call sees the committed state at its own transaction snapshot, so a
// rejected demotion must leave the last enabled administrator untouched.
func TestUpdateAccountRejectsDemotingLastAdmin(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	last := &esb.Account{Username: "root", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, last); err != nil {
		t.Fatal(err)
	}

	demote := &esb.Account{ID: last.ID, Username: "root", DisplayName: "Root",
		Role: esb.RoleViewer, Enabled: true, PasswordHash: "hash"}
	if err := store.UpdateAccount(ctx, demote); !errors.Is(err, esb.ErrLastAdmin) {
		t.Fatalf("demote last admin error = %v, want ErrLastAdmin", err)
	}
	disable := &esb.Account{ID: last.ID, Username: "root", DisplayName: "Root",
		Role: esb.RoleAdmin, Enabled: false, PasswordHash: "hash"}
	if err := store.UpdateAccount(ctx, disable); !errors.Is(err, esb.ErrLastAdmin) {
		t.Fatalf("disable last admin error = %v, want ErrLastAdmin", err)
	}
	stored, err := store.GetAccountByID(ctx, last.ID)
	if err != nil || !stored.Enabled || stored.Role != esb.RoleAdmin {
		t.Fatalf("last admin was modified: %+v, %v", stored, err)
	}

	// Updates that keep an enabled administrator enabled are never blocked,
	// even when it is the only admin.
	rename := &esb.Account{ID: last.ID, Username: "root", DisplayName: "Root Renamed",
		Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.UpdateAccount(ctx, rename); err != nil {
		t.Fatalf("cosmetic update of last admin = %v", err)
	}

	// A disabled administrator account carries no guard: it can be updated
	// freely because it does not satisfy the invariant.
	if err := store.DeleteAccount(ctx, last.ID); err != nil {
		t.Fatal(err)
	}
	off := &esb.Account{Username: "off", Role: esb.RoleAdmin, Enabled: false, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, off); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount(ctx, &esb.Account{ID: off.ID, Username: "off",
		Role: esb.RoleViewer, Enabled: false, PasswordHash: "hash"}); err != nil {
		t.Fatalf("update disabled admin = %v", err)
	}

	// Once a second enabled administrator exists, either one may be demoted.
	root := &esb.Account{Username: "root", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, root); err != nil {
		t.Fatal(err)
	}
	backup := &esb.Account{Username: "backup", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount(ctx, &esb.Account{ID: root.ID, Username: "root",
		Role: esb.RoleOperator, Enabled: true, PasswordHash: "hash"}); err != nil {
		t.Fatalf("demote admin with backup = %v", err)
	}
	// Demoting the backup in turn would leave "backup" as the last admin,
	// so only a further enabled administrator unlocks it.
	carol := &esb.Account{Username: "carol", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, carol); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount(ctx, &esb.Account{ID: backup.ID, Username: "backup",
		Role: esb.RoleViewer, Enabled: true, PasswordHash: "hash"}); err != nil {
		t.Fatalf("demote non-last admin = %v", err)
	}
}

func TestAccountSessionLifecycle(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	account := &esb.Account{
		Username: "alice", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash",
	}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	session := &esb.Session{
		Token: "token-1", AccountID: account.ID,
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}
	if err := store.CreateSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	found, err := store.GetSession(ctx, "token-1")
	if err != nil || found.AccountID != account.ID {
		t.Fatalf("GetSession = %+v, %v", found, err)
	}
	if want := hashSessionToken("token-1"); found.Token != want {
		t.Fatalf("GetSession token = %q, want digest %q", found.Token, want)
	}
	if _, err := store.GetSession(ctx, "missing"); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("missing session error = %v", err)
	}

	// A second session for the same account is removed together.
	second := &esb.Session{Token: "token-2", AccountID: account.ID, ExpiresAt: session.ExpiresAt}
	if err := store.CreateSession(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteSessionsForAccount(ctx, account.ID); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"token-1", "token-2"} {
		if _, err := store.GetSession(ctx, token); !errors.Is(err, esb.ErrNotFound) {
			t.Fatalf("session %s survived: %v", token, err)
		}
	}
}

func TestAccountSessionPurgeRemovesExpiredOnly(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	account := &esb.Account{Username: "alice", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).UnixMilli()
	future := time.Now().Add(time.Hour).UnixMilli()
	for _, session := range []*esb.Session{
		{Token: "expired", AccountID: account.ID, ExpiresAt: past},
		{Token: "valid", AccountID: account.ID, ExpiresAt: future},
	} {
		if err := store.CreateSession(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PurgeExpiredSessions(ctx, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetSession(ctx, "expired"); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("expired session survived: %v", err)
	}
	if _, err := store.GetSession(ctx, "valid"); err != nil {
		t.Fatalf("valid session was purged: %v", err)
	}
}

func TestAccountDeletionRemovesSessions(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	account := &esb.Account{Username: "alice", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	session := &esb.Session{Token: "token-1", AccountID: account.ID, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	if err := store.CreateSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteAccount(ctx, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetSession(ctx, "token-1"); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("session survived account deletion: %v", err)
	}
}

func TestSessionTokenIsHashedInDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	account := &esb.Account{Username: "alice", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	const plaintext = "plain-session-token-never-stored-123"
	session := &esb.Session{
		Token: plaintext, AccountID: account.ID,
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}
	if err := store.CreateSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if session.Token != plaintext {
		t.Fatalf("CreateSession mutated the plaintext input: %q", session.Token)
	}

	var stored string
	if err := store.db.QueryRowContext(ctx, `SELECT token FROM sys_account_session WHERE account_id = ?`, account.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(plaintext))
	want := hex.EncodeToString(sum[:])
	if stored != want {
		t.Fatalf("stored token = %q, want sha256 hex %q", stored, want)
	}
	if stored == plaintext {
		t.Fatal("plaintext token was stored in the database")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(plaintext)) {
		t.Fatal("plaintext session token found in the SQLite database file")
	}

	found, err := store.GetSession(ctx, plaintext)
	if err != nil || found.AccountID != account.ID || found.Token != want {
		t.Fatalf("GetSession by plaintext = %+v, %v; want token %q", found, err, want)
	}
	if err := store.DeleteSession(ctx, plaintext); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_account_session`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("session survived DeleteSession by plaintext: %d rows", remaining)
	}
}

func TestLegacyPlaintextSessionIsInvalidated(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	account := &esb.Account{Username: "alice", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	const legacy = "legacy-plaintext-token"
	if _, err := store.db.ExecContext(ctx, `INSERT INTO sys_account_session
		(token, account_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		legacy, account.ID, time.Now().UnixMilli(), time.Now().Add(time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetSession(ctx, legacy); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("legacy plaintext session was accepted: %v", err)
	}
	if err := store.DeleteSession(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_account_session WHERE token = ?`, legacy).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("legacy plaintext row was touched by hashed DeleteSession: %d remaining", remaining)
	}
}

func TestPurgeExpiredSessionsUsesHashedTokens(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	account := &esb.Account{Username: "alice", Role: esb.RoleAdmin, Enabled: true, PasswordHash: "hash"}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession(ctx, &esb.Session{
		Token: "expired-token", AccountID: account.ID,
		ExpiresAt: time.Now().Add(-time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession(ctx, &esb.Session{
		Token: "valid-token", AccountID: account.ID,
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PurgeExpiredSessions(ctx, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetSession(ctx, "expired-token"); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("expired hashed session survived purge: %v", err)
	}
	if _, err := store.GetSession(ctx, "valid-token"); err != nil {
		t.Fatalf("valid session was purged: %v", err)
	}
	var stored string
	if err := store.db.QueryRowContext(ctx, `SELECT token FROM sys_account_session`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != hashSessionToken("valid-token") {
		t.Fatalf("remaining token is not hashed: %q", stored)
	}
}
