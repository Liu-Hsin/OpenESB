package syncproxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

func circuitTestConfig() HandlerConfig {
	return HandlerConfig{
		CircuitEnabled:    true,
		CircuitWindow:     10 * time.Second,
		CircuitErrorRate:  0.5,
		CircuitMinSamples: 2,
		CircuitCooldown:   60 * time.Millisecond,
		CircuitProbes:     1,
	}
}

func TestServiceBreakersDisabled(t *testing.T) {
	breakers := newServiceBreakers(HandlerConfig{})
	for i := 0; i < 10; i++ {
		if !breakers.allow(tenantKey("A", "SVC")) {
			t.Fatal("disabled breakers must allow every call")
		}
		breakers.record(tenantKey("A", "SVC"), false)
	}
}

func TestServiceBreakerKeysAreScopedByTenant(t *testing.T) {
	if got := tenantKey("A", "SVC"); got != "A/SVC" {
		t.Fatalf("tenantKey = %q, want A/SVC", got)
	}
	breakers := newServiceBreakers(circuitTestConfig())
	keyA, keyB := tenantKey("A", "SVC"), tenantKey("B", "SVC")
	for i := 0; i < 2; i++ {
		if !breakers.allow(keyA) {
			t.Fatal("failures before the threshold must be allowed through")
		}
		breakers.record(keyA, false)
	}
	if breakers.allow(keyA) {
		t.Fatal("system A breaker should be open")
	}
	if !breakers.allow(keyB) {
		t.Fatal("system B breaker must stay closed when only system A failed")
	}
}

type multiSystemRepo struct {
	systems  map[string]esb.System
	services []esb.Service
}

func (m *multiSystemRepo) GetSystemByCode(_ context.Context, code string) (*esb.System, error) {
	system, ok := m.systems[code]
	if !ok {
		return nil, esb.ErrNotFound
	}
	return &system, nil
}

func (m *multiSystemRepo) GetService(_ context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	for _, service := range m.services {
		if service.SystemID == systemID && service.ServiceID == serviceID {
			copied := service
			return &copied, nil
		}
	}
	return nil, esb.ErrNotFound
}

func (m *multiSystemRepo) GetServiceByID(context.Context, int64) (*esb.Service, error) {
	return nil, esb.ErrNotFound
}
func (m *multiSystemRepo) ListSystems(context.Context) ([]esb.System, error) { return nil, nil }
func (m *multiSystemRepo) CreateSystem(context.Context, *esb.System) error   { return nil }
func (m *multiSystemRepo) UpdateSystem(context.Context, *esb.System) error   { return nil }
func (m *multiSystemRepo) DeleteSystem(context.Context, int64) error         { return nil }
func (m *multiSystemRepo) ListServices(context.Context, int64) ([]esb.Service, error) {
	return nil, nil
}
func (m *multiSystemRepo) CreateService(context.Context, *esb.Service) error { return nil }
func (m *multiSystemRepo) UpdateService(context.Context, *esb.Service) error { return nil }
func (m *multiSystemRepo) DeleteService(context.Context, int64) error        { return nil }

func TestCircuitBreakerIsIsolatedPerSystem(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer healthy.Close()

	repo := &multiSystemRepo{
		systems: map[string]esb.System{
			"A": {ID: 1, SystemCode: "A", Enabled: true},
			"B": {ID: 2, SystemCode: "B", Enabled: true},
		},
		services: []esb.Service{
			{ID: 11, SystemID: 1, ServiceID: "SVC", TargetURL: failing.URL,
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
			{ID: 12, SystemID: 2, ServiceID: "SVC", TargetURL: healthy.URL,
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
		},
	}
	handler := NewHandler(circuitTestConfig(), repo, &testAuditRepo{})
	request := func(system, requestID string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/Esb/Service/"+system, strings.NewReader(`{}`))
		r.Header.Set("X-ESB-System-Name", system)
		r.Header.Set("X-ESB-Service-Id", "SVC")
		r.Header.Set("X-ESB-Request-Id", requestID)
		return r
	}

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, request("A", fmt.Sprintf("req-a-%d", i)))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("system A call %d status=%d, want 500", i, rec.Code)
		}
	}
	openRec := httptest.NewRecorder()
	handler.ServeHTTP(openRec, request("A", "req-a-open"))
	if openRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("system A circuit should be open, got %d", openRec.Code)
	}

	healthyRec := httptest.NewRecorder()
	handler.ServeHTTP(healthyRec, request("B", "req-b-1"))
	if healthyRec.Code != http.StatusOK || !strings.Contains(healthyRec.Body.String(), `"ok":true`) {
		t.Fatalf("system B was affected by system A's circuit: %d %s", healthyRec.Code, healthyRec.Body.String())
	}
}

func TestCircuitBreakerOpensAndBlocksUpstream(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := handlerWithConfig(upstream.URL, audit, circuitTestConfig())
	for i := 0; i < 2; i++ {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, requestFor(upstream.URL))
		if resp.Code != http.StatusInternalServerError {
			t.Fatalf("call %d status=%d, want 500", i, resp.Code)
		}
	}

	blocked := httptest.NewRecorder()
	handler.ServeHTTP(blocked, requestFor(upstream.URL))
	if blocked.Code != http.StatusServiceUnavailable || !strings.Contains(blocked.Body.String(), "ESB_50301") {
		t.Fatalf("expected 503 / ESB_50301, got %d %s", blocked.Code, blocked.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls=%d, want 2 (circuit must short-circuit)", calls.Load())
	}
	logs := audit.snapshot()
	if len(logs) != 3 || logs[2].ESBStatus != "REJECTED" {
		t.Fatalf("expected REJECTED audit log for circuit open, got %+v", logs)
	}
}

func TestCircuitBreakerIgnoresBusiness4xx(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()

	handler := handlerWithConfig(upstream.URL, &testAuditRepo{}, circuitTestConfig())
	for i := 0; i < 4; i++ {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, requestFor(upstream.URL))
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("call %d status=%d, want 400 (no circuit open)", i, resp.Code)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("upstream calls=%d, want 4", calls.Load())
	}
}

func TestCircuitBreakerRecoversAfterCooldown(t *testing.T) {
	var healthy atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if healthy.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	handler := handlerWithConfig(upstream.URL, &testAuditRepo{}, circuitTestConfig())
	for i := 0; i < 2; i++ {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, requestFor(upstream.URL))
	}
	blocked := httptest.NewRecorder()
	handler.ServeHTTP(blocked, requestFor(upstream.URL))
	if blocked.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected circuit open, got %d", blocked.Code)
	}

	healthy.Store(true)
	time.Sleep(80 * time.Millisecond)
	for i := 0; i < 2; i++ {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, requestFor(upstream.URL))
		if resp.Code != http.StatusOK {
			t.Fatalf("post-cooldown call %d status=%d, want 200", i, resp.Code)
		}
	}
}

func TestManualRetryBypassesCircuitBreaker(t *testing.T) {
	var healthy atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if healthy.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	handler := handlerWithConfig(upstream.URL, &testAuditRepo{}, circuitTestConfig())
	for i := 0; i < 2; i++ {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, requestFor(upstream.URL))
	}
	healthy.Store(true)
	old := &esb.CallLog{
		RequestID: "old-req-1", SystemCode: "A", ServiceID: "SVC",
		SrcPath: "/Esb/Service/A", TargetURL: upstream.URL,
		HTTPMethod: http.MethodPost, ReqBody: "{}", AttemptNo: 1,
	}
	call, err := handler.Retry(context.Background(), old)
	if err != nil || call == nil || call.ESBStatus != "OK" {
		t.Fatalf("manual retry should bypass an open circuit: call=%+v err=%v", call, err)
	}
}
