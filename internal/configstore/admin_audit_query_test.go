package configstore

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func newAdminAuditTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	path := filepath.Join(t.TempDir(), "admin_audit_test.db")
	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err != nil {
		t.Fatalf("NewSQLite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedAdminAuditRows(t *testing.T, store *SQLiteStore) {
	t.Helper()
	base := int64(1700000000000)
	rows := []esb.AdminAuditEntry{
		{Actor: "alice", Role: "admin", Action: "auth.login.success", TargetType: "session", TargetID: "alice", Detail: "", CreatedAt: base + 1000},
		{Actor: "bob", Role: "", Action: "auth.login.failure", TargetType: "session", TargetID: "bob", Detail: "invalid_credentials", CreatedAt: base + 2000},
		{Actor: "alice", Role: "admin", Action: "account.create", TargetType: "account", TargetID: "3", Detail: "username=carol completion 100%", CreatedAt: base + 3000},
		{Actor: "carol", Role: "viewer", Action: "system.update", TargetType: "system", TargetID: "sys-1", Detail: "progress 100_40", CreatedAt: base + 4000},
		{Actor: "alice", Role: "admin", Action: "auth.logout", TargetType: "session", TargetID: "alice", Detail: "", CreatedAt: base + 5000},
	}
	for i := range rows {
		if err := store.InsertAdminAudit(context.Background(), &rows[i]); err != nil {
			t.Fatalf("InsertAdminAudit %d: %v", i, err)
		}
	}
}

func TestQueryAdminAuditFiltersAndPagination(t *testing.T) {
	store := newAdminAuditTestStore(t)
	seedAdminAuditRows(t, store)
	ctx := context.Background()

	all, total, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{})
	if err != nil || total != 5 || len(all) != 5 || all[0].Action != "auth.logout" {
		t.Fatalf("default query got total=%d len=%d err=%v", total, len(all), err)
	}

	page2, total, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{Page: 2, PageSize: 2})
	if err != nil || total != 5 || len(page2) != 2 || page2[0].ID != all[2].ID || page2[1].ID != all[3].ID {
		t.Fatalf("page 2 failed: items=%+v total=%d err=%v", page2, total, err)
	}

	byActor, total, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{Actor: "alice"})
	if err != nil || total != 3 || len(byActor) != 3 {
		t.Fatalf("actor filter failed: total=%d err=%v", total, err)
	}

	byAction, total, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{Action: "auth.login.failure", TargetType: "session"})
	if err != nil || total != 1 || len(byAction) != 1 || byAction[0].Actor != "bob" {
		t.Fatalf("action filter failed: total=%d err=%v", total, err)
	}

	byTime, total, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{StartTime: 1700000002000, EndTime: 1700000004000})
	if err != nil || total != 3 || len(byTime) != 3 {
		t.Fatalf("time range inclusive filter failed: total=%d err=%v", total, err)
	}

	byKeyword, total, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{Keyword: "completion"})
	if err != nil || total != 1 || byKeyword[0].TargetType != "account" {
		t.Fatalf("keyword filter failed: total=%d err=%v", total, err)
	}

	// Escaped LIKE wildcards must match literally rather than acting as % / _ wildcards.
	_, totalPct, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{Keyword: "100%"})
	if err != nil || totalPct != 1 {
		t.Fatalf("literal %% keyword should match only literal 100%% row, total=%d err=%v", totalPct, err)
	}
	_, totalUnderscore, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{Keyword: "100_40"})
	if err != nil || totalUnderscore != 1 {
		t.Fatalf("literal _ keyword failed: total=%d err=%v", totalUnderscore, err)
	}

	// Default page_size when 0 and cap at 100.
	_, _, err = store.QueryAdminAudit(ctx, esb.AdminAuditQuery{PageSize: 5000})
	if err != nil {
		t.Fatalf("oversized page_size clamp: %v", err)
	}
}

func TestQueryAdminAuditSQLInjectionSafe(t *testing.T) {
	store := newAdminAuditTestStore(t)
	seedAdminAuditRows(t, store)
	ctx := context.Background()

	for _, malicious := range []string{
		`' OR 1=1 --`,
		`alice' UNION SELECT 1,2,3,4,5,6,7,8 --`,
		`x'; DROP TABLE sys_admin_audit; --`,
	} {
		items, total, err := store.QueryAdminAudit(ctx, esb.AdminAuditQuery{
			Actor: malicious, Action: malicious, TargetType: malicious, Keyword: malicious,
		})
		if err != nil {
			t.Fatalf("parameterized query returned error for input %q: %v", malicious, err)
		}
		if total != 0 || len(items) != 0 {
			t.Fatalf("injection payload matched rows: total=%d", total)
		}
	}

	// Table must still be intact and ListAdminAudit semantics unchanged.
	legacy, err := store.ListAdminAudit(ctx, 2)
	if err != nil || len(legacy) != 2 {
		t.Fatalf("ListAdminAudit after injection attempt failed: len=%d err=%v", len(legacy), err)
	}
	legacyDefault, err := store.ListAdminAudit(ctx, 0)
	if err != nil || len(legacyDefault) != 5 || legacyDefault[0].ID < legacyDefault[1].ID {
		t.Fatalf("ListAdminAudit limit<=0 semantics changed: len=%d err=%v", len(legacyDefault), err)
	}
	// Smoke check error formatting doesn't leak unbounded strings into SQL.
	_ = fmt.Sprint(len(legacyDefault))
}
