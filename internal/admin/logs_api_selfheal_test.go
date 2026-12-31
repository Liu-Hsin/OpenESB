package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/openesb/forwardmq/pkg/esb"
)

func fmtWrap(format string, err error) error {
	return fmt.Errorf(format, err)
}

// flakyAuditRepo fails the first n read calls with the configured error, then
// succeeds, simulating a stale pooled connection being retired on retry.
type flakyAuditRepo struct {
	failingAuditRepo
	remaining atomic.Int32
}

func newFlakyAuditRepo(failures int32, err error) *flakyAuditRepo {
	return &flakyAuditRepo{
		failingAuditRepo: failingAuditRepo{err: err},
		remaining:        atomic.Int32{},
	}
}

func (m *flakyAuditRepo) init(failures int32, err error) {
	m.failingAuditRepo = failingAuditRepo{err: err}
	m.remaining.Store(failures)
}

func (m *flakyAuditRepo) Query(_ context.Context, _ esb.LogQuery) ([]esb.CallLog, int64, error) {
	if m.remaining.Add(-1) >= 0 {
		return nil, 0, m.err
	}
	return []esb.CallLog{{ID: 1, RequestID: "req-1", ESBStatus: "OK"}}, 1, nil
}

func (m *flakyAuditRepo) GetByID(_ context.Context, _ int64) (*esb.CallLog, error) {
	if m.remaining.Add(-1) >= 0 {
		return nil, m.err
	}
	return &esb.CallLog{ID: 1, RequestID: "req-1", ESBStatus: "OK"}, nil
}

func TestLogsQueryRecoversFromStaleConnection(t *testing.T) {
	repo := &flakyAuditRepo{}
	repo.init(1, gomysql.ErrInvalidConn)
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, &mockConfigRepo{}, repo, nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodGet, "/api/logs?page=1&page_size=10", nil)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200 after retry; body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Items []esb.CallLog `json:"items"`
		Total int64         `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, rec.Body.String())
	}
	if len(body.Items) != 1 || body.Items[0].RequestID != "req-1" || body.Total != 1 {
		t.Fatalf("unexpected payload: %+v", body)
	}
	if got := repo.remaining.Load(); got != -1 {
		t.Fatalf("retry count: remaining=%d, want -1 (exactly one retry)", got)
	}
}

func TestLogsQueryStaleConnectionExhaustedStillFailsSafe(t *testing.T) {
	repo := &flakyAuditRepo{}
	repo.init(2, gomysql.ErrInvalidConn) // both attempts fail
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, &mockConfigRepo{}, repo, nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodGet, "/api/logs", nil)))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500 when both attempts fail", rec.Code)
	}
	if repo.remaining.Load() != 0 {
		t.Fatalf("remaining=%d, want 0: must retry exactly once, not loop", repo.remaining.Load())
	}
}

func TestLogsGetByIDRecoversFromStaleConnection(t *testing.T) {
	repo := &flakyAuditRepo{}
	repo.init(1, errors.New("invalid connection")) // plain string variant
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, &mockConfigRepo{}, repo, nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodGet, "/api/logs/1", nil)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200 after retry; body=%s", rec.Code, rec.Body.String())
	}
	var log esb.CallLog
	if err := json.Unmarshal(rec.Body.Bytes(), &log); err != nil || log.ID != 1 {
		t.Fatalf("unexpected payload: err=%v body=%s", err, rec.Body.String())
	}
}

func TestIsInvalidConnVariants(t *testing.T) {
	wrapped := fmtWrap("count call logs: %w", gomysql.ErrInvalidConn)
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{gomysql.ErrInvalidConn, true},
		{wrapped, true},
		{errors.New("invalid connection"), true},
		{errors.New("dial tcp: connection refused"), false},
		{context.Canceled, false},
	}
	for _, tc := range cases {
		if got := isInvalidConn(tc.err); got != tc.want {
			t.Errorf("isInvalidConn(%v)=%t, want %t", tc.err, got, tc.want)
		}
	}
}
