package syncproxy

import (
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
