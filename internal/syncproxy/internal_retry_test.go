package syncproxy

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInternalRetryHandlerFailsClosedWithoutToken(t *testing.T) {
	handler := NewInternalRetryHandler(
		NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}, &testConfigRepo{}, &testAuditRepo{}),
		"",
	)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/retry", strings.NewReader(`{}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503 when no internal token is configured, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ESB_50302") {
		t.Fatalf("response body=%s", rec.Body.String())
	}
}

func TestInternalRetryHandlerMapsMaskedRefusalToConflict(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	proxy := newRetryTestHandler(HandlerConfig{}, upstream.URL, &testAuditRepo{})
	handler := NewInternalRetryHandler(proxy, "internal-secret")

	old := retryCandidate()
	old.ReqBody = `{"password":"***"}`
	payload, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/internal/retry", bytes.NewReader(payload))
	req.Header.Set("X-Internal-Token", "internal-secret")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "RETRY_NOT_ALLOWED") || !strings.Contains(rec.Body.String(), old.RequestID) {
		t.Fatalf("unexpected body=%s", rec.Body.String())
	}
	if upstreamHits != 0 {
		t.Fatalf("upstream hits=%d, want 0", upstreamHits)
	}
}

func TestInternalRetryHandlerHidesInternalErrors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "sensitive upstream stack")
	}))
	defer upstream.Close()
	var logs strings.Builder
	proxy := newRetryTestHandler(HandlerConfig{
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	}, upstream.URL, &testAuditRepo{})
	handler := NewInternalRetryHandler(proxy, "internal-secret")

	payload, err := json.Marshal(retryCandidate())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/internal/retry", bytes.NewReader(payload))
	req.Header.Set("X-Internal-Token", "internal-secret")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s, want 502", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "retry failed") || !strings.Contains(body, "old-req") {
		t.Fatalf("expected generic message and request_id, body=%s", body)
	}
	for _, leaked := range []string{upstream.URL, "upstream returned HTTP 500", "sensitive upstream stack"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("response leaked internal detail %q: %s", leaked, body)
		}
	}
	if !strings.Contains(logs.String(), "internal retry failed") || !strings.Contains(logs.String(), "upstream returned HTTP 500") {
		t.Fatalf("server log missing error detail: %s", logs.String())
	}
}
