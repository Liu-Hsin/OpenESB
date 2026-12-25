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
