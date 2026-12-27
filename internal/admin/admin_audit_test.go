package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openesb/forwardmq/internal/configstore"
	"github.com/openesb/forwardmq/pkg/esb"
)

func newAuditTestHandler(t *testing.T) (http.Handler, *configstore.SQLiteStore) {
	t.Helper()
	repo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	cfg := AdminConfig{
		APIToken:      "test-admin-token-0123456789abcdef",
		StrictSSRF:    true,
		StrictSSRFSet: true,
		DisableStatic: true,
	}
	return NewHandlerWithAccounts(cfg, repo, nil, repo, nil), repo
}

func TestAdminMutationsWriteAdminAudit(t *testing.T) {
	handler, repo := newAuditTestHandler(t)
	token := "test-admin-token-0123456789abcdef"

	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Admin-Token", token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("/api/systems", `{"system_code":"AUDIT1","description":"","enabled":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("create system status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := post("/api/accounts", `{"username":"auditor1","display_name":"Auditor","role":"viewer","enabled":true,"password":"Str0ng-Password-2026"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create account status=%d body=%s", rec.Code, rec.Body.String())
	}

	entries, err := repo.ListAdminAudit(context.Background(), 10)
	if err != nil {
		t.Fatalf("list admin audit: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("expected at least 2 audit entries, got %d", len(entries))
	}
	byAction := map[string]esb.AdminAuditEntry{}
	for _, entry := range entries {
		byAction[entry.Action] = entry
	}
	sysEntry, ok := byAction["system.create"]
	if !ok {
		t.Fatal("missing system.create audit entry")
	}
	if sysEntry.Actor != "api-token" || sysEntry.TargetType != "system" || sysEntry.TargetID == "" {
		t.Fatalf("unexpected system audit entry: %+v", sysEntry)
	}
	accEntry, ok := byAction["account.create"]
	if !ok {
		t.Fatal("missing account.create audit entry")
	}
	if accEntry.Actor != "api-token" || accEntry.TargetType != "account" {
		t.Fatalf("unexpected account audit entry: %+v", accEntry)
	}
}
