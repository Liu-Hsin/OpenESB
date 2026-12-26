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

func TestMergeQueryTargetWinsOnCollision(t *testing.T) {
	cases := []struct {
		name, target, inbound, want string
	}{
		{"target wins", "token=fixed&page=1", "token=evil&biz=2", "biz=2&page=1&token=fixed"},
		{"empty target", "", "x=1&x=2", "x=1&x=2"},
		{"empty inbound", "token=fixed", "", "token=fixed"},
		{"multi-value inbound", "page=1", "x=1&x=2", "page=1&x=1&x=2"},
		{"malformed inbound", "token=fixed", "%zz", "token=fixed"},
		{"malformed target", "%zz", "biz=1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeQuery(tc.target, tc.inbound); got != tc.want {
				t.Fatalf("mergeQuery(%q, %q) = %q, want %q", tc.target, tc.inbound, got, tc.want)
			}
		})
	}
}

func TestForwardCannotOverrideFixedTargetQuery(t *testing.T) {
	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system:  esb.System{ID: 11, SystemCode: "A", Enabled: true},
			service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/ok?token=fixed&version=1", HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
		}, &testAuditRepo{})

	request := httptest.NewRequest(http.MethodPost, "/Esb/Service/A?token=evil&biz=7", strings.NewReader(`{}`))
	request.Header.Set("X-ESB-System-Name", "A")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	request.Header.Set("X-ESB-Request-Id", "req-query")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if gotQuery != "biz=7&token=fixed&version=1" {
		t.Fatalf("upstream query = %q, want fixed target parameters preserved", gotQuery)
	}
}

func TestBaggageIsNeverForwarded(t *testing.T) {
	if allowedOutboundHeader("baggage", nil, nil) {
		t.Fatal("baggage must never be allowed outbound")
	}
	var gotBaggage string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBaggage = r.Header.Get("baggage")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system:  esb.System{ID: 11, SystemCode: "A", Enabled: true},
			service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
		}, &testAuditRepo{})

	request := httptest.NewRequest(http.MethodPost, "/Esb/Service/A", strings.NewReader(`{}`))
	request.Header.Set("X-ESB-System-Name", "A")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	request.Header.Set("X-ESB-Request-Id", "req-baggage")
	request.Header.Set("baggage", "secret=leak")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK || gotBaggage != "" {
		t.Fatalf("status=%d upstream baggage=%q, want empty", response.Code, gotBaggage)
	}
}
