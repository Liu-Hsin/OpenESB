package syncproxy

import (
	"context"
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
		if !breakers.allow("SVC") {
			t.Fatal("disabled breakers must allow every call")
		}
		breakers.record("SVC", false)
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
