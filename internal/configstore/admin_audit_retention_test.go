package configstore

import (
	"context"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestSQLiteDeleteAdminAuditBeforeRemovesOnlyOlderRows(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer store.Close()

	now := time.Now().UnixMilli()
	day := int64(24 * time.Hour / time.Millisecond)
	entries := []*esb.AdminAuditEntry{
		{Actor: "old-actor", Action: "system.create", TargetType: "system", CreatedAt: now - 2*day},
		{Actor: "mid-actor", Action: "account.create", TargetType: "account", CreatedAt: now - day},
		{Actor: "new-actor", Action: "service.create", TargetType: "service", CreatedAt: now},
	}
	for i, entry := range entries {
		if err := store.InsertAdminAudit(context.Background(), entry); err != nil {
			t.Fatalf("insert entry %d: %v", i, err)
		}
	}

	removed, err := store.DeleteAdminAuditBefore(context.Background(), now)
	if err != nil {
		t.Fatalf("delete admin audit: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}

	remaining, err := store.ListAdminAudit(context.Background(), 10)
	if err != nil {
		t.Fatalf("list admin audit: %v", err)
	}
	if len(remaining) != 1 {
		t.Fatalf("remaining entries = %d, want 1", len(remaining))
	}
	if remaining[0].Actor != "new-actor" || remaining[0].CreatedAt != now {
		t.Fatalf("unexpected survivor: %+v", remaining[0])
	}

	// A repeat run inside the window must be a no-op.
	if removed, err := store.DeleteAdminAuditBefore(context.Background(), now); err != nil || removed != 0 {
		t.Fatalf("second purge removed=%d err=%v, want 0/nil", removed, err)
	}

	// Cutoff in the far past removes nothing but must not error.
	if removed, err := store.DeleteAdminAuditBefore(context.Background(), 0); err != nil || removed != 0 {
		t.Fatalf("past cutoff removed=%d err=%v, want 0/nil", removed, err)
	}
}

func TestSQLiteImplementsAdminAuditRepoWithRetention(t *testing.T) {
	var _ esb.AdminAuditRepo = (*SQLiteStore)(nil)
}
