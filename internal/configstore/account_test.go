package configstore

import (
	"context"
	"errors"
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
