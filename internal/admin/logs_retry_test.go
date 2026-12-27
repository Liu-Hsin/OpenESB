package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/internal/syncproxy"
	"github.com/openesb/forwardmq/pkg/esb"
)

type errorRetryer struct {
	created *esb.CallLog
	err     error
}

func (e *errorRetryer) Retry(_ context.Context, _ *esb.CallLog) (*esb.CallLog, error) {
	return e.created, e.err
}

func failingRetryLog() esb.CallLog {
	return esb.CallLog{ID: 7, RequestID: "req-7", SystemCode: "A", ServiceID: "SVC", ESBStatus: "UPSTREAM_ERROR"}
}

func TestLogsRetryMapsMaskedRefusalToConflict(t *testing.T) {
	audit := &mockAuditRepo{log: failingRetryLog()}
	retryer := &errorRetryer{err: fmt.Errorf("wrapped: %w", syncproxy.ErrMaskedRecordRetryRefused)}
	handler := NewHandler(AdminConfig{APIToken: "test-shared", StrictSSRF: true}, &mockConfigRepo{}, audit, retryer)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/logs/7/retry", nil)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "RETRY_NOT_ALLOWED") {
		t.Fatalf("body=%s, want RETRY_NOT_ALLOWED", rec.Body.String())
	}
}

func TestLogsRetryHidesInternalErrorDetails(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	audit := &mockAuditRepo{log: failingRetryLog()}
	internal := errors.New("dial tcp 10.0.0.5:3306: sql: connection refused for http://internal-host:9000/secret")
	retryer := &errorRetryer{err: internal}
	handler := NewHandler(AdminConfig{APIToken: "test-shared", StrictSSRF: true}, &mockConfigRepo{}, audit, retryer)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/logs/7/retry", nil)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s, want 502", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"RETRY_FAILED"`) || !strings.Contains(body, `"retry failed"`) || !strings.Contains(body, `"req-7"`) {
		t.Fatalf("expected generic retry failed + request_id, body=%s", body)
	}
	for _, leaked := range []string{"10.0.0.5", "internal-host", "connection refused", "sql"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("response leaked internal detail %q: %s", leaked, body)
		}
	}
	if !strings.Contains(logs.String(), "internal-host") || !strings.Contains(logs.String(), "10.0.0.5") {
		t.Fatalf("server log missing internal error detail: %s", logs.String())
	}
}
