package syncproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

type pingConfigRepo struct {
	esb.ConfigRepo
	err error
}

func (r pingConfigRepo) Ping(context.Context) error { return r.err }

type pingAuditRepo struct {
	esb.AuditRepo
	err error
}

func (r pingAuditRepo) Ping(context.Context) error { return r.err }

type stubAuditStats struct {
	written, dropped, failed, queued int64
}

func (s stubAuditStats) Stats() (int64, int64, int64, int64) {
	return s.written, s.dropped, s.failed, s.queued
}

func callHealth(t *testing.T, h http.Handler, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s body %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, body
}

func TestLiveHandlerAlwaysOK(t *testing.T) {
	h := LiveHandler("proxy")
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/healthz/live", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", method, rec.Code)
		}
	}
	code, body := callHealth(t, h, "/healthz/live")
	if code != http.StatusOK || body["status"] != "alive" || body["role"] != "proxy" {
		t.Fatalf("unexpected live response: code=%d body=%v", code, body)
	}
}

func TestProxyReadyStateMatrix(t *testing.T) {
	cases := []struct {
		name       string
		sqliteErr  error
		stats      AuditStatsProvider
		maxFailure int64
		wantCode   int
		wantStatus string
		wantDegr   bool
	}{
		{"sqlite ok no mysql", nil, nil, 0, http.StatusOK, "ready", true},
		{"sqlite failed", errors.New("sqlite down"), nil, 0, http.StatusServiceUnavailable, "not_ready", true},
		{"mysql unreachable still ready", nil, stubAuditStats{dropped: 3, failed: 4}, 0, http.StatusOK, "ready", true},
		{"audit failures within threshold", nil, stubAuditStats{dropped: 2, failed: 3}, 5, http.StatusOK, "ready", true},
		{"audit failures exceed threshold", nil, stubAuditStats{dropped: 2, failed: 4}, 5, http.StatusServiceUnavailable, "not_ready", true},
		{"sqlite failed overrides audit", errors.New("sqlite down"), stubAuditStats{failed: 100}, 1, http.StatusServiceUnavailable, "not_ready", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := ProxyReadyCheck(pingConfigRepo{err: tc.sqliteErr}, tc.stats, tc.maxFailure)
			code, body := callHealth(t, ReadyHandler("proxy", check), "/healthz/ready")
			if code != tc.wantCode || body["status"] != tc.wantStatus || body["role"] != "proxy" {
				t.Fatalf("code=%d body=%v want code=%d status=%s", code, body, tc.wantCode, tc.wantStatus)
			}
			wantDegraded := tc.wantDegr || ExportFailureCount() > 0
			if body["degraded"] != wantDegraded {
				t.Fatalf("degraded=%v want %v (body=%v)", body["degraded"], wantDegraded, body)
			}
			if tc.stats == nil {
				if body["audit_async"] != "disabled" || body["mysql"] != false ||
					body["audit_disabled"] != true || body["degraded"] != true {
					t.Fatalf("expected degraded disabled audit_async: %v", body)
				}
			} else {
				audit, ok := body["audit_async"].(map[string]any)
				if !ok || audit["dropped"] == nil || audit["failed"] == nil || audit["written"] == nil || audit["queued"] == nil {
					t.Fatalf("missing audit_async stats: %v", body["audit_async"])
				}
				if body["mysql"] != true || body["audit_disabled"] != false {
					t.Fatalf("expected mysql channel configured: %v", body)
				}
			}
		})
	}
}

func TestAdminReadyStateMatrix(t *testing.T) {
	cases := []struct {
		name       string
		sqliteErr  error
		mysqlErr   error
		wantCode   int
		wantStatus string
		wantSQL    bool
		wantMySQL  bool
		wantDegr   bool
	}{
		{"all healthy", nil, nil, http.StatusOK, "ready", true, true, false},
		{"mysql unreachable degraded 200", nil, errors.New("mysql down"), http.StatusOK, "ready", true, false, true},
		{"sqlite failed", errors.New("sqlite down"), nil, http.StatusServiceUnavailable, "not_ready", false, true, false},
		{"both failed", errors.New("sqlite down"), errors.New("mysql down"), http.StatusServiceUnavailable, "not_ready", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := AdminReadyCheck(pingConfigRepo{err: tc.sqliteErr}, pingAuditRepo{err: tc.mysqlErr})
			code, body := callHealth(t, ReadyHandler("admin", check), "/healthz/ready")
			if code != tc.wantCode || body["status"] != tc.wantStatus || body["role"] != "admin" {
				t.Fatalf("code=%d body=%v want code=%d status=%s", code, body, tc.wantCode, tc.wantStatus)
			}
			if body["sqlite"] != tc.wantSQL || body["mysql"] != tc.wantMySQL || body["degraded"] != tc.wantDegr {
				t.Fatalf("unexpected dependency flags: %v", body)
			}
		})
	}
}

func TestWebReadyStateMatrix(t *testing.T) {
	dir := t.TempDir()
	code, body := callHealth(t, ReadyHandler("web", WebReadyCheck(dir)), "/healthz/ready")
	if code != http.StatusServiceUnavailable || body["status"] != "not_ready" || body["static"] != false {
		t.Fatalf("missing index.html should not be ready: code=%d body=%v", code, body)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>esb</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body = callHealth(t, ReadyHandler("web", WebReadyCheck(dir)), "/healthz/ready")
	if code != http.StatusOK || body["status"] != "ready" || body["role"] != "web" || body["static"] != true {
		t.Fatalf("index.html present should be ready: code=%d body=%v", code, body)
	}
	// A directory named index.html is not a valid static entry point.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "index.html"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, _ = callHealth(t, ReadyHandler("web", WebReadyCheck(dir2)), "/healthz/ready")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("directory index.html should not be ready, got %d", code)
	}
}

func TestHealthRoutesDelegatesLegacyPath(t *testing.T) {
	legacy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("legacy:" + r.URL.Path))
	})
	h := HealthRoutes(legacy, "proxy", ProxyReadyCheck(pingConfigRepo{}, nil, 0))
	code, body := callHealth(t, h, "/healthz/live")
	if code != http.StatusOK || body["status"] != "alive" {
		t.Fatalf("live: code=%d body=%v", code, body)
	}
	code, body = callHealth(t, h, "/healthz/ready")
	if code != http.StatusOK || body["status"] != "ready" {
		t.Fatalf("ready: code=%d body=%v", code, body)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "legacy:/healthz" {
		t.Fatalf("legacy path changed: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

type windowedAuditStats struct {
	stubAuditStats
	recent int64
}

func (s windowedAuditStats) RecentFailures(time.Duration) int64 { return s.recent }

type dedupFallbackAuditStats struct {
	stubAuditStats
	fallbacks int64
}

func (s dedupFallbackAuditStats) DedupFallbacks() int64 { return s.fallbacks }

func TestProxyReadyExposesDedupFallbacksAndDegrades(t *testing.T) {
	stats := dedupFallbackAuditStats{fallbacks: 3}
	result := ProxyReadyCheck(pingConfigRepo{}, stats, 0)(context.Background())
	if result.Body["dedup_fallbacks"] != int64(3) {
		t.Fatalf("dedup_fallbacks=%v, want 3 (body=%v)", result.Body["dedup_fallbacks"], result.Body)
	}
	if result.Body["degraded"] != true {
		t.Fatalf("dedup fallbacks must mark readiness degraded: %v", result.Body)
	}
	if !result.Ready {
		t.Fatalf("dedup fallbacks alone must not make the proxy not_ready: %+v", result)
	}

	stats.fallbacks = 0
	result = ProxyReadyCheck(pingConfigRepo{}, stats, 0)(context.Background())
	if result.Body["dedup_fallbacks"] != int64(0) {
		t.Fatalf("dedup_fallbacks=%v, want 0 (body=%v)", result.Body["dedup_fallbacks"], result.Body)
	}
	if ExportFailureCount() == 0 && result.Body["degraded"] != false {
		t.Fatalf("zero dedup fallbacks must not degrade readiness: %v", result.Body)
	}

	// Providers without DedupFallbacks stay untouched.
	plain := ProxyReadyCheck(pingConfigRepo{}, stubAuditStats{}, 0)(context.Background())
	if _, ok := plain.Body["dedup_fallbacks"]; ok {
		t.Fatalf("unexpected dedup_fallbacks for provider without DedupFallbacks: %v", plain.Body)
	}
}

func TestProxyReadyRecoversWithSlidingWindow(t *testing.T) {
	stats := &windowedAuditStats{stubAuditStats: stubAuditStats{dropped: 100, failed: 100}, recent: 10}
	check := ProxyReadyCheck(pingConfigRepo{}, stats, 5)
	code, body := callHealth(t, ReadyHandler("proxy", check), "/healthz/ready")
	if code != http.StatusServiceUnavailable || body["audit_failures_window"] != float64(10) {
		t.Fatalf("during outage: code=%d body=%v", code, body)
	}
	stats.recent = 0
	code, body = callHealth(t, ReadyHandler("proxy", check), "/healthz/ready")
	if code != http.StatusOK || body["status"] != "ready" {
		t.Fatalf("after window slide: code=%d body=%v", code, body)
	}
}

func TestProxyReadyExposesAuditDisabledMetric(t *testing.T) {
	t.Cleanup(func() { SetAuditDisabled(false) })
	result := ProxyReadyCheck(pingConfigRepo{}, nil, 0)(context.Background())
	if result.Body["audit_disabled"] != true || result.Body["degraded"] != true ||
		result.Body["audit_async"] != "disabled" || !AuditDisabled() {
		t.Fatalf("disabled audit must be reported as degraded: %+v", result)
	}
	var out bytes.Buffer
	if err := WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "# TYPE esb_audit_disabled gauge\nesb_audit_disabled 1\n") {
		t.Fatalf("prometheus output missing esb_audit_disabled 1:\n%s", out.String())
	}
	result = ProxyReadyCheck(pingConfigRepo{}, stubAuditStats{}, 0)(context.Background())
	if result.Body["audit_disabled"] != false || AuditDisabled() {
		t.Fatalf("configured audit must clear degradation: %+v", result)
	}
	if err := WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "esb_audit_disabled 0\n") {
		t.Fatalf("prometheus output missing esb_audit_disabled 0:\n%s", out.String())
	}
}
