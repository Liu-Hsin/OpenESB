package main

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStaticTestDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>esb</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app.js"), []byte("console.log(1)"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestStaticHandlerServesAssetsAndSPAFallback(t *testing.T) {
	dir := newStaticTestDir(t)
	h := newStaticHandler(dir)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "console.log") {
		t.Fatalf("asset: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/logs/123", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "esb") {
		t.Fatalf("spa fallback: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", rec.Code)
	}
}

func TestWebHandlerProxiesAPIAndServesSPA(t *testing.T) {
	dir := newStaticTestDir(t)
	type echoPayload struct {
		Method         string `json:"method"`
		Path           string `json:"path"`
		Query          string `json:"query"`
		Token          string `json:"token"`
		Body           string `json:"body"`
		ForwardedFor   string `json:"forwarded_for"`
		ForwardedProto string `json:"forwarded_proto"`
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Backend", "ok")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(echoPayload{
			Method:         r.Method,
			Path:           r.URL.Path,
			Query:          r.URL.RawQuery,
			Token:          r.Header.Get("X-Admin-Token"),
			Body:           string(body),
			ForwardedFor:   r.Header.Get("X-Forwarded-For"),
			ForwardedProto: r.Header.Get("X-Forwarded-Proto"),
		})
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := newWebHandler(dir, target, discardLogger())

	req := httptest.NewRequest(http.MethodPost, "/api/systems?foo=bar&x=1", strings.NewReader(`{"a":1}`))
	req.Header.Set("X-Admin-Token", "secret")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("proxy status: got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Backend") != "ok" {
		t.Fatalf("response header not propagated: %v", rec.Header())
	}
	var got echoPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode echo: %v body=%s", err, rec.Body.String())
	}
	if got.Method != http.MethodPost || got.Path != "/api/systems" || got.Query != "foo=bar&x=1" {
		t.Fatalf("request line not preserved: %+v", got)
	}
	if got.Token != "secret" || got.Body != `{"a":1}` {
		t.Fatalf("headers/body not preserved: %+v", got)
	}
	if got.ForwardedFor == "" || got.ForwardedProto != "http" {
		t.Fatalf("forwarded headers missing: %+v", got)
	}

	// SPA deep links must still be served locally instead of hitting the admin API.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/logs/123", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "esb") {
		t.Fatalf("spa fallback: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Non-API write methods to static paths remain rejected.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /, got %d", rec.Code)
	}
}

func TestWebHandlerReturnsJSONWhenAdminUnavailable(t *testing.T) {
	dir := newStaticTestDir(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL, err := url.Parse(closed.URL)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()

	h := newWebHandler(dir, closedURL, discardLogger())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/logs?page=1", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected JSON content type, got %q", ct)
	}
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error body: %v body=%s", err, rec.Body.String())
	}
	if payload["code"] != "ESB_50202" || payload["message"] == "" {
		t.Fatalf("unexpected error payload: %+v", payload)
	}
}

func TestWebHandlerWithoutUpstreamServesStaticOnly(t *testing.T) {
	dir := newStaticTestDir(t)
	h := newWebHandler(dir, nil, discardLogger())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/systems", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "esb") {
		t.Fatalf("expected static SPA fallback when proxy disabled: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWebLiveAndReadyEndpoints(t *testing.T) {
	dir := newStaticTestDir(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL, err := url.Parse(closed.URL)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()

	// An unreachable admin upstream must not affect web readiness.
	h := newWebHealthHandler(dir, newWebHandler(dir, closedURL, discardLogger()))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/live", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("live=%d body=%s", rec.Code, rec.Body.String())
	}
	var live map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &live); err != nil {
		t.Fatal(err)
	}
	if live["status"] != "alive" || live["role"] != "web" {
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
	if ready["status"] != "ready" || ready["role"] != "web" || ready["static"] != true || ready["degraded"] != false {
		t.Fatalf("unexpected ready body: %v", ready)
	}

	missing := newWebHealthHandler(filepath.Join(t.TempDir(), "absent"), http.NotFoundHandler())
	rec = httptest.NewRecorder()
	missing.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/ready", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing index.html: want 503, got %d", rec.Code)
	}
	var notReady map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &notReady); err != nil {
		t.Fatal(err)
	}
	if notReady["status"] != "not_ready" {
		t.Fatalf("unexpected not_ready body: %v", notReady)
	}
}

func TestParseAdminUpstream(t *testing.T) {
	valid := map[string]string{
		"http://127.0.0.1:8081":      "http://127.0.0.1:8081",
		" http://127.0.0.1:8081/ ":   "http://127.0.0.1:8081",
		"https://esb-admin.internal": "https://esb-admin.internal",
		"http://[::1]:8081":          "http://[::1]:8081",
	}
	for raw, want := range valid {
		got, err := parseAdminUpstream(raw)
		if err != nil {
			t.Fatalf("parse %q: unexpected error %v", raw, err)
		}
		if got == nil || got.String() != want {
			t.Fatalf("parse %q: got %v want %s", raw, got, want)
		}
	}

	for _, raw := range []string{"", "off", " OFF "} {
		got, err := parseAdminUpstream(raw)
		if err != nil || got != nil {
			t.Fatalf("parse %q: want nil,nil got %v,%v", raw, got, err)
		}
	}

	invalid := []string{
		"ftp://127.0.0.1:8081",
		"http://",
		"http://user:pass@127.0.0.1:8081",
		"http://127.0.0.1:8081/base",
		"http://127.0.0.1:8081?x=1",
		"http://127.0.0.1:8081#frag",
	}
	for _, raw := range invalid {
		if got, err := parseAdminUpstream(raw); err == nil {
			t.Fatalf("parse %q: expected error, got %v", raw, got)
		}
	}
}

func assertWebSecurityHeaders(t *testing.T, label string, header http.Header, wantHSTS bool) {
	t.Helper()
	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": webContentSecurityPolicy,
	}
	for key, value := range want {
		if got := header.Get(key); got != value {
			t.Errorf("%s: %s = %q, want %q", label, key, got, value)
		}
	}
	hsts := header.Get("Strict-Transport-Security")
	if wantHSTS {
		if !strings.Contains(hsts, "max-age=31536000") || !strings.Contains(hsts, "includeSubDomains") {
			t.Errorf("%s: Strict-Transport-Security = %q, want max-age + includeSubDomains", label, hsts)
		}
	} else if hsts != "" {
		t.Errorf("%s: unexpected Strict-Transport-Security %q over plaintext", label, hsts)
	}
}

func TestWebSecurityHeadersOnAllResponses(t *testing.T) {
	dir := newStaticTestDir(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL, err := url.Parse(closed.URL)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()

	handler := securityHeaders(newWebHealthHandler(dir, newWebHandler(dir, closedURL, discardLogger())))
	for _, tc := range []struct {
		name   string
		method string
		path   string
	}{
		{"static asset", http.MethodGet, "/"},
		{"spa fallback", http.MethodGet, "/logs/1"},
		{"health", http.MethodGet, "/healthz/live"},
		{"proxy error", http.MethodGet, "/api/logs"},
		{"method not allowed", http.MethodPost, "/"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		assertWebSecurityHeaders(t, tc.name, rec.Header(), false)
	}

	tlsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, tlsReq)
	assertWebSecurityHeaders(t, "tls", rec.Header(), true)
}

func TestNewWebServerWriteTimeout(t *testing.T) {
	server := newWebServer(":8082", http.NotFoundHandler())
	if server.WriteTimeout != 60*time.Second {
		t.Fatalf("WriteTimeout = %v, want 60s", server.WriteTimeout)
	}
	if server.ReadHeaderTimeout != 5*time.Second || server.IdleTimeout != 90*time.Second {
		t.Fatalf("unexpected timeouts: readHeader=%v idle=%v", server.ReadHeaderTimeout, server.IdleTimeout)
	}
	if server.Addr != ":8082" || server.Handler == nil {
		t.Fatalf("server not configured: %+v", server)
	}
}
