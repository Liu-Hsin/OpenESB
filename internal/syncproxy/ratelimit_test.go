package syncproxy

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

type twoTenantConfigRepo struct {
	testConfigRepo
	systems  map[string]esb.System
	services map[string]esb.Service
}

func (m *twoTenantConfigRepo) GetSystemByCode(_ context.Context, code string) (*esb.System, error) {
	system, ok := m.systems[code]
	if !ok {
		return nil, esb.ErrNotFound
	}
	return &system, nil
}

func (m *twoTenantConfigRepo) GetService(_ context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	for _, service := range m.services {
		if service.SystemID == systemID && service.ServiceID == serviceID {
			return &service, nil
		}
	}
	return nil, esb.ErrNotFound
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func handlerWithConfig(target string, audit *testAuditRepo, cfg HandlerConfig) *Handler {
	cfg.Logger = quietLogger()
	return NewHandler(cfg, &testConfigRepo{
		system:  esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
		service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: target, HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}, audit)
}

func TestRateLimiterDisabledAllowsEverything(t *testing.T) {
	limiter := newRateLimiter(0, 0, 0)
	for i := 0; i < 100; i++ {
		if ok, wait := limiter.allow("A/SVC", time.Now()); !ok || wait != 0 {
			t.Fatalf("disabled limiter rejected call %d: ok=%v wait=%v", i, ok, wait)
		}
	}
}

func TestRateLimiterGlobalAndTenantBuckets(t *testing.T) {
	limiter := newRateLimiter(2, 1, 4)
	now := time.Now()
	if ok, _ := limiter.allow("A/SVC", now); !ok {
		t.Fatal("first call should pass")
	}
	if ok, wait := limiter.allow("A/SVC", now); ok || wait <= 0 {
		t.Fatalf("tenant bucket should reject second call: ok=%v wait=%v", ok, wait)
	}
	// A different tenant has its own token, and the global bucket still has one.
	if ok, _ := limiter.allow("B/SVC", now); !ok {
		t.Fatal("different tenant should pass while global tokens remain")
	}
	if ok, _ := limiter.allow("C/SVC", now); ok {
		t.Fatal("global bucket should be exhausted")
	}
}

func TestRateLimiterRefillsOverTime(t *testing.T) {
	limiter := newRateLimiter(0, 2, 4)
	now := time.Now()
	if ok, _ := limiter.allow("A/SVC", now); !ok {
		t.Fatal("first call should pass")
	}
	if ok, _ := limiter.allow("A/SVC", now); !ok {
		t.Fatal("second call should pass")
	}
	if ok, _ := limiter.allow("A/SVC", now); ok {
		t.Fatal("third call should be rejected")
	}
	if ok, _ := limiter.allow("A/SVC", now.Add(time.Second)); !ok {
		t.Fatal("tokens should refill after one second")
	}
}

func TestRateLimiterTenantLRUEviction(t *testing.T) {
	limiter := newRateLimiter(0, 10, 2)
	now := time.Now()
	for _, key := range []string{"A/S1", "B/S2", "C/S3"} {
		if ok, _ := limiter.allow(key, now); !ok {
			t.Fatalf("key %s should be admitted", key)
		}
	}
	if len(limiter.tenants) > limiter.maxTenants {
		t.Fatalf("tenant map grew beyond limit: %d", len(limiter.tenants))
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	for _, test := range []struct {
		wait time.Duration
		want int64
	}{
		{0, 1}, {100 * time.Millisecond, 1}, {time.Second, 1}, {1500 * time.Millisecond, 2},
	} {
		if got := retryAfterSeconds(test.wait); got != test.want {
			t.Errorf("retryAfterSeconds(%v) = %d, want %d", test.wait, got, test.want)
		}
	}
}

func TestServeHTTPRateLimitedReturns429WithAuditAndRetryAfter(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := handlerWithConfig(upstream.URL, audit, HandlerConfig{GlobalQPS: 1})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(upstream.URL))
	if response.Code != http.StatusOK {
		t.Fatalf("first call status=%d body=%s", response.Code, response.Body.String())
	}

	limited := httptest.NewRecorder()
	handler.ServeHTTP(limited, requestFor(upstream.URL))
	if limited.Code != http.StatusTooManyRequests || !strings.Contains(limited.Body.String(), "ESB_42901") {
		t.Fatalf("expected 429 / ESB_42901, got %d %s", limited.Code, limited.Body.String())
	}
	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header")
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls=%d, want 1", calls.Load())
	}
	logs := audit.snapshot()
	if len(logs) != 2 || logs[1].ESBStatus != "REJECTED" {
		t.Fatalf("expected REJECTED audit log, got %+v", logs)
	}
}

func TestServeHTTPTenantRateLimitIsIsolated(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	cfg := HandlerConfig{TenantQPS: 1}
	cfg.Logger = quietLogger()
	audit := &testAuditRepo{}
	handler := NewHandler(cfg, &twoTenantConfigRepo{
		systems: map[string]esb.System{
			"A": {ID: 11, SystemCode: "A", Enabled: true},
			"B": {ID: 21, SystemCode: "B", Enabled: true},
		},
		services: map[string]esb.Service{
			"SVC":  {ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, Enabled: true},
			"SVC2": {ID: 22, SystemID: 21, ServiceID: "SVC2", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, Enabled: true},
		},
	}, audit)

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, requestFor(upstream.URL))
	if first.Code != http.StatusOK {
		t.Fatalf("first tenant call status=%d", first.Code)
	}
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, requestFor(upstream.URL))
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("same tenant should be limited, got %d", second.Code)
	}

	other := requestFor(upstream.URL)
	other.URL.Path = "/Esb/Service/B"
	other.Header.Set("X-ESB-System-Name", "B")
	other.Header.Set("X-ESB-Service-Id", "SVC2")
	otherResp := httptest.NewRecorder()
	handler.ServeHTTP(otherResp, other)
	if otherResp.Code != http.StatusOK {
		t.Fatalf("different tenant should not be limited by A's bucket: status=%d body=%s",
			otherResp.Code, otherResp.Body.String())
	}
}
