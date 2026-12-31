package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/internal/configstore"
	"github.com/openesb/forwardmq/internal/syncproxy"
)

func TestProxyHealthDoesNotRequireMySQL(t *testing.T) {
	cfgRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer cfgRepo.Close()

	h := newHandler(proxyConfig{StrictSSRF: true, InternalToken: "secret"}, cfgRepo, noopAuditRepo{}, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz=%d body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["status"] != "ok" || got["sqlite"] != true || got["role"] != "proxy" {
		t.Fatalf("unexpected health body: %v", got)
	}
	if got["degraded"] != true || got["audit_disabled"] != true || got["audit_async"] != "disabled" {
		t.Fatalf("legacy healthz must report audit degradation: %v", got)
	}
}

func TestProxyLiveAndReadyEndpoints(t *testing.T) {
	cfgRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer cfgRepo.Close()

	h := newHandler(proxyConfig{StrictSSRF: true, InternalToken: "secret"}, cfgRepo, noopAuditRepo{}, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/live", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("live=%d body=%s", rec.Code, rec.Body.String())
	}
	var live map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &live); err != nil {
		t.Fatal(err)
	}
	if live["status"] != "alive" || live["role"] != "proxy" {
		t.Fatalf("unexpected live body: %v", live)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/ready", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ready=%d body=%s", rec.Code, rec.Body.String())
	}
	var ready map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ready); err != nil {
		t.Fatal(err)
	}
	if ready["status"] != "ready" || ready["role"] != "proxy" || ready["sqlite"] != true ||
		ready["mysql"] != false || ready["degraded"] != true ||
		ready["audit_disabled"] != true || ready["audit_async"] != "disabled" {
		t.Fatalf("unexpected ready body: %v", ready)
	}
}

func TestResolveAuditRepoRejectsMissingDSNByDefault(t *testing.T) {
	t.Setenv("ESB_ALLOW_NO_AUDIT", "")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	repo, asyncStore, err := resolveAuditRepo(proxyConfig{MySQLDSN: ""}, logger)
	if err == nil || err.Error() != auditDSNRequiredMessage {
		t.Fatalf("want explicit DSN error %q, got %v", auditDSNRequiredMessage, err)
	}
	for _, want := range []string{
		"ESB_MYSQL_DSN", "ESB_ALLOW_NO_AUDIT=true", "BOTH", "manual retry",
		"idempotency replay protection", "esb_request_claim", "duplicate submissions",
		"demos or emergencies", "esb_audit_disabled == 1",
	} {
		if !strings.Contains(auditDSNRequiredMessage, want) {
			t.Errorf("auditDSNRequiredMessage missing %q: %s", want, auditDSNRequiredMessage)
		}
	}
	if repo != nil || asyncStore != nil {
		t.Fatalf("no audit repo should be returned on refusal: repo=%v store=%v", repo, asyncStore)
	}
}

func TestResolveAuditRepoAllowsExplicitDegradation(t *testing.T) {
	t.Setenv("ESB_ALLOW_NO_AUDIT", "true")
	t.Cleanup(func() { syncproxy.SetAuditDisabled(false) })
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	repo, asyncStore, err := resolveAuditRepo(proxyConfig{MySQLDSN: ""}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := repo.(noopAuditRepo); !ok || asyncStore != nil {
		t.Fatalf("expected noop degradation: repo=%T store=%v", repo, asyncStore)
	}
	warn := logs.String()
	for _, want := range []string{
		"WARN", "AUDIT DISABLED", "full auditing", "request_id idempotency protection",
		"manual retry audit records", "esb_request_claim", "deduplication placeholder",
		"duplicate submissions", "ONLY for demos or emergencies", "ESB_MYSQL_DSN", "esb_audit_disabled == 1",
	} {
		if !strings.Contains(warn, want) {
			t.Errorf("startup warning missing %q:\n%s", want, warn)
		}
	}
	if !syncproxy.AuditDisabled() {
		t.Fatal("esb_audit_disabled metric should be 1")
	}
	var metrics bytes.Buffer
	if err := syncproxy.WritePrometheus(&metrics); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(metrics.String(), "esb_audit_disabled 1\n") {
		t.Fatalf("metrics missing esb_audit_disabled 1:\n%s", metrics.String())
	}
}

func TestResolveAuditRepoWithConfiguredDSN(t *testing.T) {
	t.Setenv("ESB_ALLOW_NO_AUDIT", "")
	t.Cleanup(func() { syncproxy.SetAuditDisabled(false) })
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	repo, asyncStore, err := resolveAuditRepo(proxyConfig{
		MySQLDSN: "user:password@tcp(127.0.0.1:3306)/esb_audit",
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if asyncStore == nil || repo != asyncStore || syncproxy.AuditDisabled() {
		t.Fatalf("expected async audit store enabled: repo=%T store=%v", repo, asyncStore)
	}
	_ = asyncStore.Close()
}

func TestProxyReadyThresholdConfigDefaultZero(t *testing.T) {
	t.Setenv("ESB_READY_MAX_AUDIT_FAILURES", "")
	if got := loadConfig().ReadyMaxAuditFailures; got != 0 {
		t.Fatalf("default max audit failures = %d, want 0", got)
	}
	t.Setenv("ESB_READY_MAX_AUDIT_FAILURES", "7")
	if got := loadConfig().ReadyMaxAuditFailures; got != 7 {
		t.Fatalf("configured max audit failures = %d, want 7", got)
	}
	if auditStatsProvider(nil) != nil {
		t.Fatal("nil async store must yield nil stats provider")
	}
}

func TestInternalRetryRequiresToken(t *testing.T) {
	cfgRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer cfgRepo.Close()

	h := newHandler(proxyConfig{StrictSSRF: true, InternalToken: "secret"}, cfgRepo, noopAuditRepo{}, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/retry", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without token, got %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/internal/retry", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("X-Internal-Token", "secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusUnauthorized {
		t.Fatal("valid token should pass authentication")
	}
}

func TestInternalRetryRouteAbsentWithoutToken(t *testing.T) {
	cfgRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer cfgRepo.Close()

	h := newHandler(proxyConfig{StrictSSRF: true}, cfgRepo, noopAuditRepo{}, nil)
	req := httptest.NewRequest(http.MethodPost, "/internal/retry", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("X-Internal-Token", "anything")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 when ESB_INTERNAL_TOKEN is unset, got %d", rec.Code)
	}
}

func newMetricsTestHandler(t *testing.T, token string) http.Handler {
	t.Helper()
	cfgRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfgRepo.Close() })
	return newHandler(proxyConfig{StrictSSRF: true, MetricsToken: token}, cfgRepo, noopAuditRepo{}, nil)
}

func TestMetricsAllowsLoopbackWithoutToken(t *testing.T) {
	h := newMetricsTestHandler(t, "")
	for _, remote := range []string{"127.0.0.1:5555", "[::1]:5555", "127.0.0.2:5555"} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("loopback %s: status=%d body=%s", remote, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("loopback %s: content-type=%q", remote, ct)
		}
	}
}

func TestMetricsRejectsRemoteWithoutToken(t *testing.T) {
	h := newMetricsTestHandler(t, "")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "203.0.113.9:4321"
	req.Header.Set("X-Metrics-Token", "anything")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote without configured token: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["code"] != "FORBIDDEN" {
		t.Fatalf("unexpected forbidden body: %s (%v)", rec.Body.String(), err)
	}
}

func TestMetricsTokenAuthentication(t *testing.T) {
	h := newMetricsTestHandler(t, "s3cr3t")
	cases := []struct {
		name       string
		remote     string
		header     string
		value      string
		wantStatus int
	}{
		{"remote no header", "203.0.113.9:4321", "", "", http.StatusForbidden},
		{"remote wrong token", "203.0.113.9:4321", "X-Metrics-Token", "wrong", http.StatusForbidden},
		{"remote metrics header", "203.0.113.9:4321", "X-Metrics-Token", "s3cr3t", http.StatusOK},
		{"remote bearer", "203.0.113.9:4321", "Authorization", "Bearer s3cr3t", http.StatusOK},
		{"remote bearer lowercase", "203.0.113.9:4321", "Authorization", "bearer s3cr3t", http.StatusOK},
		{"remote wrong bearer", "203.0.113.9:4321", "Authorization", "Bearer nope", http.StatusForbidden},
		{"loopback no token", "127.0.0.1:4321", "", "", http.StatusOK},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = tc.remote
		if tc.header != "" {
			req.Header.Set(tc.header, tc.value)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status=%d want %d body=%s", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}
}

func TestMetricsAuthDoesNotAffectHealthEndpoints(t *testing.T) {
	h := newMetricsTestHandler(t, "s3cr3t")
	for _, path := range []string{"/healthz", "/healthz/live", "/healthz/ready"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "203.0.113.9:4321"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s from remote: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestLoadConfigReadsMetricsToken(t *testing.T) {
	t.Setenv("ESB_METRICS_TOKEN", "  top-secret  ")
	if got := loadConfig().MetricsToken; got != "top-secret" {
		t.Fatalf("MetricsToken = %q, want top-secret", got)
	}
	t.Setenv("ESB_METRICS_TOKEN", "")
	if got := loadConfig().MetricsToken; got != "" {
		t.Fatalf("MetricsToken = %q, want empty", got)
	}
}

func TestLoadConfigReadsPassThroughHeaders(t *testing.T) {
	t.Setenv("ESB_PASS_THROUGH_HEADERS", "  Authorization , , X-Custom-Id ,x-custom-id,Authorization  ")
	got := loadConfig().PassThroughHeaders
	want := []string{"Authorization", "X-Custom-Id"}
	if len(got) != len(want) {
		t.Fatalf("PassThroughHeaders = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("PassThroughHeaders = %v, want %v", got, want)
		}
	}
	t.Setenv("ESB_PASS_THROUGH_HEADERS", "")
	if got := loadConfig().PassThroughHeaders; got != nil {
		t.Fatalf("PassThroughHeaders = %v, want nil", got)
	}
}
