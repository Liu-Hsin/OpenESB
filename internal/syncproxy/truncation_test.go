package syncproxy

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestTruncatedUpstreamResponseReturns502NotOriginalStatus(t *testing.T) {
	payload := strings.Repeat("x", 128)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, payload)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	cfg := HandlerConfig{
		Logger:       slog.New(slog.NewJSONHandler(io.Discard, nil)),
		MaxBodyBytes: 32,
	}
	handler := NewHandler(cfg, &testConfigRepo{
		system:  esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}, audit)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(""))

	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "ESB_50201") {
		t.Fatalf("body missing ESB_50201: %s", response.Body.String())
	}
	logs := audit.snapshot()
	if len(logs) != 1 {
		t.Fatalf("audit logs = %d, want 1", len(logs))
	}
	if logs[0].ESBStatus != "UPSTREAM_ERROR" || logs[0].RespStatus != http.StatusOK {
		t.Fatalf("audit status=%s resp_status=%d, want UPSTREAM_ERROR/200", logs[0].ESBStatus, logs[0].RespStatus)
	}
	if !strings.Contains(logs[0].ErrorMsg, "exceeded configured body limit") {
		t.Fatalf("audit error_msg=%q", logs[0].ErrorMsg)
	}
}

func TestCompleteUpstreamResponseStillReturnsOriginalStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	handler := NewHandler(HandlerConfig{
		Logger:       slog.New(slog.NewJSONHandler(io.Discard, nil)),
		MaxBodyBytes: 64,
	}, &testConfigRepo{
		system:  esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}, &testAuditRepo{})

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(""))
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), `"ok":true`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}
