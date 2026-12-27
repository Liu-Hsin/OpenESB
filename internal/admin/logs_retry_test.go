package admin

import (
	"context"
	"fmt"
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
