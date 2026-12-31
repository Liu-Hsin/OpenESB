package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

type failingAuditRepo struct {
	err error
}

func (m *failingAuditRepo) Insert(context.Context, *esb.CallLog) (int64, error) {
	return 0, m.err
}

func (m *failingAuditRepo) GetByID(context.Context, int64) (*esb.CallLog, error) {
	return nil, m.err
}

func (m *failingAuditRepo) ExistsSuccessfulRequest(context.Context, string, string) (bool, error) {
	return false, m.err
}

func (m *failingAuditRepo) Query(context.Context, esb.LogQuery) ([]esb.CallLog, int64, error) {
	return nil, 0, m.err
}

func (m *failingAuditRepo) Ping(context.Context) error {
	return m.err
}

type captureSlogHandler struct {
	buf *bytes.Buffer
}

func (c *captureSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (c *captureSlogHandler) Handle(_ context.Context, rec slog.Record) error {
	c.buf.WriteString(rec.Message)
	rec.Attrs(func(attr slog.Attr) bool {
		c.buf.WriteString(" " + attr.Key + "=" + attr.Value.String())
		return true
	})
	c.buf.WriteByte('\n')
	return nil
}

func (c *captureSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *captureSlogHandler) WithGroup(string) slog.Handler      { return c }

func captureDefaultSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(&captureSlogHandler{buf: buf}))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buf
}

func TestLogsQueryFailureLogsDiagnosticsAndReturnsSafeMessage(t *testing.T) {
	const (
		secret   = "S3cr3tP@ss!"
		rawError = "dial tcp 10.0.0.1:3306: connect: connection refused; esb:" + secret + "@tcp(10.0.0.1:3306)/openesb?parseTime=true; SELECT * FROM esb_call_log WHERE id=1"
		wantCode = "AUDIT_QUERY_FAILED"
		wantMsg  = "audit log query failed; check ESB_MYSQL_DSN and /healthz"
	)
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, &mockConfigRepo{},
		&failingAuditRepo{err: errors.New(rawError)}, nil)
	logs := captureDefaultSlog(t)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodGet,
		"/api/logs?page=2&page_size=10", nil)))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, rec.Body.String())
	}
	if body["code"] != wantCode || body["message"] != wantMsg {
		t.Fatalf("response=%+v, want code=%s message=%s", body, wantCode, wantMsg)
	}
	for _, leaked := range []string{secret, "SELECT *", "esb_call_log", "dial tcp 10.0.0.1", "10.0.0.1:3306"} {
		if strings.Contains(rec.Body.String(), leaked) {
			t.Errorf("response leaked %q", leaked)
		}
	}

	logged := logs.String()
	if !strings.Contains(logged, "audit log query failed") ||
		!strings.Contains(logged, "connect: connection refused") {
		t.Errorf("server log missing diagnostic error: %s", logged)
	}
	for _, want := range []string{"error=", "page=2", "page_size=10"} {
		if !strings.Contains(logged, want) {
			t.Errorf("server log missing %q: %s", want, logged)
		}
	}
	for _, leaked := range []string{secret, "SELECT *", "esb_call_log", "@tcp("} {
		if strings.Contains(logged, leaked) {
			t.Errorf("server log leaked %q: %s", leaked, logged)
		}
	}
}

func TestLogsNilAuditRepoKeeps503(t *testing.T) {
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, &mockConfigRepo{}, nil, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodGet, "/api/logs", nil)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["code"] != "REPOSITORY_UNAVAILABLE" || body["message"] != "audit repository unavailable" {
		t.Fatalf("response=%+v, want 503 REPOSITORY_UNAVAILABLE", body)
	}
}

func TestRedactAuditQueryError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		keep      string
		forbidden []string
	}{
		{
			name:      "dsn userinfo and sql",
			err:       errors.New("query failed: esb:TopSecret@tcp(db:3306)/esb?parseTime=true; SELECT id FROM esb_call_log"),
			keep:      "query failed",
			forbidden: []string{"TopSecret", "@tcp(", "SELECT id"},
		},
		{
			name:      "key value password",
			err:       errors.New("connect failed: user=esb password=TopSecret db=esb"),
			keep:      "connect failed",
			forbidden: []string{"TopSecret"},
		},
		{
			name:      "plain error unchanged",
			err:       errors.New("mysql server has gone away"),
			keep:      "mysql server has gone away",
			forbidden: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := redactAuditQueryError(tc.err)
			if !strings.Contains(got, tc.keep) {
				t.Errorf("redacted=%q, want to keep %q", got, tc.keep)
			}
			for _, forbidden := range tc.forbidden {
				if strings.Contains(got, forbidden) {
					t.Errorf("redacted=%q, leaked %q", got, forbidden)
				}
			}
		})
	}
}
