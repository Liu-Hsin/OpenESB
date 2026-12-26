package syncproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

type traceIDContextKey struct{}

type synchronizedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *synchronizedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *synchronizedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func fieldMap(fields []any) map[string]any {
	out := make(map[string]any, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		key, _ := fields[i].(string)
		out[key] = fields[i+1]
	}
	return out
}

func testCallLog() *esb.CallLog {
	return &esb.CallLog{RequestID: "req-1", SystemCode: "A", ServiceID: "SVC"}
}

func testTraceConfigRepo(target string) *testConfigRepo {
	return &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
		service: esb.Service{
			ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: target,
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
		},
	}
}

func TestLogFieldsTraceIDDefaultEmpty(t *testing.T) {
	h := newTestHandler("http://127.0.0.1:1", &testAuditRepo{})
	fields := fieldMap(h.logFields(context.Background(), testCallLog()))
	if fields["trace_id"] != "" {
		t.Fatalf("default trace_id = %v, want empty string", fields["trace_id"])
	}
	if fields["request_id"] != "req-1" || fields["system_code"] != "A" || fields["service_id"] != "SVC" {
		t.Fatalf("existing log fields changed: %v", fields)
	}
}

func TestLogFieldsTraceIDExtractor(t *testing.T) {
	h := NewHandler(HandlerConfig{
		Logger: slog.New(slog.NewJSONHandler(&synchronizedBuffer{}, nil)),
		TraceIDFromContext: func(ctx context.Context) string {
			trace, _ := ctx.Value(traceIDContextKey{}).(string)
			return trace
		},
	}, &testConfigRepo{}, &testAuditRepo{})
	ctx := context.WithValue(context.Background(), traceIDContextKey{}, "4bf92f3577b34da6a3ce929d0e0e4736")
	fields := fieldMap(h.logFields(ctx, testCallLog()))
	if fields["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("extracted trace_id = %v", fields["trace_id"])
	}
	if fields["request_id"] != "req-1" {
		t.Fatalf("request_id = %v, want req-1", fields["request_id"])
	}
}

func TestServeHTTPLogTraceIDAndRequestIDCorrelation(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	var gotUpstreamRequestID string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUpstreamRequestID = r.Header.Get("X-ESB-Request-Id")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cases := []struct {
		name        string
		extractor   func(context.Context) string
		wantTraceID string
	}{
		{"default empty trace_id", nil, ""},
		{"injected trace_id", func(ctx context.Context) string {
			trace, _ := ctx.Value(traceIDContextKey{}).(string)
			return trace
		}, traceID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := &synchronizedBuffer{}
			h := NewHandler(HandlerConfig{
				Logger:             slog.New(slog.NewJSONHandler(logs, nil)),
				TraceIDFromContext: tc.extractor,
			}, testTraceConfigRepo(upstream.URL), &testAuditRepo{insertErr: errors.New("audit unavailable")})

			req := requestFor(upstream.URL)
			if tc.wantTraceID != "" {
				*req = *req.WithContext(context.WithValue(req.Context(), traceIDContextKey{}, tc.wantTraceID))
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("response=%d body=%s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get("X-ESB-Request-Id") != "req-1" || gotUpstreamRequestID != "req-1" {
				t.Fatalf("X-ESB-Request-Id not preserved: response=%q upstream=%q",
					rec.Header().Get("X-ESB-Request-Id"), gotUpstreamRequestID)
			}

			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if len(lines) == 0 {
				t.Fatal("expected JSON log output")
			}
			found := false
			for _, line := range lines {
				if strings.TrimSpace(line) == "" {
					continue
				}
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("invalid JSON log line %q: %v", line, err)
				}
				if entry["request_id"] != "req-1" {
					continue
				}
				if entry["trace_id"] != tc.wantTraceID {
					t.Fatalf("log trace_id=%v want %q (line=%s)", entry["trace_id"], tc.wantTraceID, line)
				}
				if entry["system_code"] != "A" || entry["service_id"] != "SVC" {
					t.Fatalf("log correlation fields changed: %v", entry)
				}
				found = true
			}
			if !found {
				t.Fatalf("no log entry contained request_id=req-1: %s", logs.String())
			}
		})
	}
}
