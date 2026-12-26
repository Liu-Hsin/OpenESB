package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/openesb/forwardmq/internal/configstore"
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
		ready["mysql"] != false || ready["degraded"] != false || ready["audit_async"] != "disabled" {
		t.Fatalf("unexpected ready body: %v", ready)
	}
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
