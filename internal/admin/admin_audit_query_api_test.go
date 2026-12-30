package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/internal/configstore"
	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/password"
)

func newAdminAuditAPITestHandler(t *testing.T) (http.Handler, *configstore.SQLiteStore) {
	t.Helper()
	repo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	cfg := AdminConfig{StrictSSRF: true, StrictSSRFSet: true, DisableStatic: true}
	return NewHandlerWithAccounts(cfg, repo, nil, repo, nil), repo
}

func doJSON(handler http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestAuthLifecycleWritesAdminAuditWithoutSecrets(t *testing.T) {
	handler, repo := newAdminAuditAPITestHandler(t)
	strongPassword := "Sup3r-Secret-Pass!2026"
	// Create accounts directly in repo with hashed password.
	hashed := hashTestPassword(t, strongPassword)
	adminAcc := &esb.Account{Username: "alice", Role: esb.RoleAdmin, Enabled: true, PasswordHash: hashed}
	if err := repo.CreateAccount(context.Background(), adminAcc); err != nil {
		t.Fatal(err)
	}
	disabledHash := hashTestPassword(t, strongPassword)
	if err := repo.CreateAccount(context.Background(), &esb.Account{Username: "dave", Role: esb.RoleViewer, Enabled: false, PasswordHash: disabledHash}); err != nil {
		t.Fatal(err)
	}

	// 1. Successful login.
	rec := doJSON(handler, http.MethodPost, "/api/auth/login",
		`{"username":"alice","password":"`+strongPassword+`"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", rec.Code, rec.Body.String())
	}
	var session sessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil || session.Token == "" {
		t.Fatalf("decode session: %v", err)
	}

	// 2. Wrong password.
	badSecret := "Wrong-Password-77889900"
	if rec := doJSON(handler, http.MethodPost, "/api/auth/login",
		`{"username":"alice","password":"`+badSecret+`"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad password status=%d", rec.Code)
	}
	// 3. Unknown username.
	if rec := doJSON(handler, http.MethodPost, "/api/auth/login",
		`{"username":"ghost","password":"`+badSecret+`"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown user status=%d", rec.Code)
	}
	// 4. Disabled account (same 401 external contract).
	if rec := doJSON(handler, http.MethodPost, "/api/auth/login",
		`{"username":"dave","password":"`+strongPassword+`"}`, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user status=%d", rec.Code)
	}
	// 5. Logout with valid session token.
	if rec := doJSON(handler, http.MethodPost, "/api/auth/logout", "", session.Token); rec.Code != http.StatusNoContent {
		t.Fatalf("logout status=%d", rec.Code)
	}

	entries, total, err := repo.QueryAdminAudit(context.Background(), esb.AdminAuditQuery{PageSize: 100})
	if err != nil {
		t.Fatalf("QueryAdminAudit: %v", err)
	}
	var gotSuccess, gotFailureInvalid, gotFailureDisabled, gotLogout bool
	for _, e := range entries {
		joined := e.Actor + "|" + e.Role + "|" + e.Detail + "|" + e.TargetID + "|" + e.Action
		if strings.Contains(joined, strongPassword) || strings.Contains(joined, badSecret) ||
			(session.Token != "" && strings.Contains(joined, session.Token)) || strings.Contains(joined, hashed) {
			t.Fatalf("audit entry leaked secret/token/hash: %+v", e)
		}
		switch e.Action {
		case "auth.login.success":
			gotSuccess = true
			if e.Actor != "alice" || e.Role != "admin" || e.TargetType != "session" {
				t.Fatalf("bad login success entry: %+v", e)
			}
		case "auth.login.failure":
			if e.TargetType != "session" || e.Role != "" {
				t.Fatalf("failure entry should have target_type=session and empty role: %+v", e)
			}
			if e.Actor == "alice" && e.Detail == "invalid_credentials" {
				gotFailureInvalid = true
			}
			if e.Actor == "ghost" && e.Detail == "invalid_credentials" {
				gotFailureInvalid = true
			}
			if e.Actor == "dave" && e.Detail == "account_disabled" {
				gotFailureDisabled = true
			}
		case "auth.logout":
			gotLogout = true
			if e.Actor != "alice" || e.Role != "admin" || e.TargetType != "session" {
				t.Fatalf("bad logout entry: %+v", e)
			}
		}
	}
	if !gotSuccess || !gotFailureInvalid || !gotFailureDisabled || !gotLogout {
		t.Fatalf("missing expected auth audit entries (total=%d): success=%v invalid=%v disabled=%v logout=%v entries=%+v",
			total, gotSuccess, gotFailureInvalid, gotFailureDisabled, gotLogout, entries)
	}
}

func TestLoginRateLimitedProducesAuditFailure(t *testing.T) {
	t.Setenv(LoginMaxFailuresEnv, "3")
	t.Setenv(LoginWindowSecEnv, "60")
	t.Setenv(TrustedProxiesEnv, "none")
	handler, repo := newAdminAuditAPITestHandler(t)
	hash := hashTestPassword(t, "Correct-Horse-Battery-1")
	if err := repo.CreateAccount(context.Background(), &esb.Account{
		Username: "carl", Role: esb.RoleOperator, Enabled: true, PasswordHash: hash,
	}); err != nil {
		t.Fatal(err)
	}

	saw429 := false
	for i := 0; i < 10; i++ {
		rec := doJSON(handler, http.MethodPost, "/api/auth/login", `{"username":"carl","password":"wrong"}`, "")
		if rec.Code == http.StatusTooManyRequests {
			saw429 = true
			if rec.Header().Get("Retry-After") == "" {
				t.Fatal("429 lost Retry-After header")
			}
			var body map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if body["code"] != "TOO_MANY_ATTEMPTS" {
				t.Fatalf("429 code changed: %v", body)
			}
			break
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unexpected status during failure loop: %d", rec.Code)
		}
	}
	if !saw429 {
		t.Fatal("expected login rate limiter to return 429")
	}
	entries, _, err := repo.QueryAdminAudit(context.Background(), esb.AdminAuditQuery{Action: "auth.login.failure"})
	if err != nil {
		t.Fatal(err)
	}
	foundRateLimited := false
	for _, e := range entries {
		if e.Detail == "rate_limited" && e.Actor == "carl" {
			foundRateLimited = true
		}
	}
	if !foundRateLimited {
		t.Fatalf("expected rate_limited audit failure entry, got %+v", entries)
	}
}

func TestAdminAuditQueryRBACAndFilters(t *testing.T) {
	handler, repo := newAdminAuditAPITestHandler(t)
	mkSession := func(name, token string, role esb.Role) string {
		acc := &esb.Account{Username: name, Role: role, Enabled: true, PasswordHash: hashTestPassword(t, "Pass-12345678")}
		if err := repo.CreateAccount(context.Background(), acc); err != nil {
			t.Fatal(err)
		}
		if err := repo.CreateSession(context.Background(), &esb.Session{
			Token: token, AccountID: acc.ID, ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
		return token
	}
	adminToken := mkSession("root", "sess-admin-token-001", esb.RoleAdmin)
	opToken := mkSession("opuser", "sess-op-token-001", esb.RoleOperator)
	viewerToken := mkSession("viewuser", "sess-viewer-token-001", esb.RoleViewer)

	base := int64(1760000000000)
	for i := 0; i < 25; i++ {
		actor := "opuser"
		action := "system.update"
		if i%2 == 0 {
			actor = "root"
		}
		if i < 5 {
			action = "service.create"
		}
		if err := repo.InsertAdminAudit(context.Background(), &esb.AdminAuditEntry{
			Actor: actor, Action: action, TargetType: "system", TargetID: "s-" + strconv.Itoa(i),
			Detail: "payload-" + strconv.Itoa(i), CreatedAt: base + int64(i)*1000,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// RBAC: 401 unauthenticated, 200 admin/static token, 403 operator/viewer.
	if rec := doJSON(handler, http.MethodGet, "/api/admin-audit", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated expected 401, got %d", rec.Code)
	}
	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{"admin", adminToken, http.StatusOK},
		{"operator", opToken, http.StatusForbidden},
		{"viewer", viewerToken, http.StatusForbidden},
	} {
		rec := doJSON(handler, http.MethodGet, "/api/admin-audit", "", tc.token)
		if rec.Code != tc.want {
			t.Fatalf("%s GET /api/admin-audit = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	// Pagination and actor filter.
	rec := doJSON(handler, http.MethodGet, "/api/admin-audit?page=2&page_size=4&actor=root", "", adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin filtered query failed: %d %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items    []esb.AdminAuditEntry `json:"items"`
		Total    int64                 `json:"total"`
		Page     int                   `json:"page"`
		PageSize int                   `json:"page_size"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 13 || page.Page != 2 || page.PageSize != 4 || len(page.Items) != 4 {
		t.Fatalf("unexpected page result: total=%d page=%d size=%d len=%d", page.Total, page.Page, page.PageSize, len(page.Items))
	}
	for _, item := range page.Items {
		if item.Actor != "root" {
			t.Fatalf("actor filter leaked row: %+v", item)
		}
	}

	// Time filter (RFC3339 and Unix ms), action and keyword filter.
	rfcStart := timeFormatRFC3339(base + 10000)
	for _, q := range []string{
		"start_time=" + rfcStart,
		"start_time=" + strconv.FormatInt(base+10000, 10),
		"keyword=payload-24",
	} {
		r := doJSON(handler, http.MethodGet, "/api/admin-audit?"+q, "", adminToken)
		if r.Code != http.StatusOK {
			t.Fatalf("query %s failed: %d %s", q, r.Code, r.Body.String())
		}
		var p struct {
			Total int64 `json:"total"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &p)
		if q == "keyword=payload-24" && p.Total != 1 {
			t.Fatalf("keyword total=%d", p.Total)
		}
		if strings.HasPrefix(q, "start_time=") && p.Total != 15 {
			t.Fatalf("time filter total=%d, want 15", p.Total)
		}
	}
	actionOnly := doJSON(handler, http.MethodGet, "/api/admin-audit?action=service.create", "", adminToken)
	var actionResp struct {
		Total int64 `json:"total"`
	}
	_ = json.Unmarshal(actionOnly.Body.Bytes(), &actionResp)
	if actionResp.Total != 5 {
		t.Fatalf("action filter expected 5 service.create rows, got %d", actionResp.Total)
	}

	// Invalid params -> 400, non-GET -> 405.
	for _, bad := range []string{"page=0", "page_size=101", "start_time=bogus"} {
		if r := doJSON(handler, http.MethodGet, "/api/admin-audit?"+bad, "", adminToken); r.Code != http.StatusBadRequest {
			t.Fatalf("%s expected 400, got %d", bad, r.Code)
		}
	}
	if r := doJSON(handler, http.MethodPost, "/api/admin-audit", `{}`, adminToken); r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST expected 405, got %d", r.Code)
	}
}

func TestAdminAuditQueryRepoUnsupportedReturns503(t *testing.T) {
	// mockConfigRepo implements esb.ConfigRepo but neither AdminAuditRepo nor AdminAuditQueryRepo.
	h := NewHandlerWithAccounts(AdminConfig{APIToken: "static-admin-token-123456", StrictSSRF: true},
		&mockConfigRepo{}, &mockAuditRepo{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/admin-audit", nil)
	req.Header.Set("X-Admin-Token", "static-admin-token-123456")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	_ = json.Unmarshal(bytes.TrimSpace(rec.Body.Bytes()), &body)
	if body["code"] != "REPOSITORY_UNAVAILABLE" {
		t.Fatalf("unexpected error code: %v", body)
	}
}

func hashTestPassword(t *testing.T, plain string) string {
	t.Helper()
	h, err := password.Hash(plain)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func timeFormatRFC3339(unixMS int64) string {
	return time.UnixMilli(unixMS).UTC().Format(time.RFC3339)
}
