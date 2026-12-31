package syncproxy

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestMergeQueryTargetWinsOnCollision(t *testing.T) {
	cases := []struct {
		name, target, inbound, want string
		wantErr                     bool
	}{
		{"target wins", "token=fixed&page=1", "token=evil&biz=2", "biz=2&page=1&token=fixed", false},
		{"empty target", "", "x=1&x=2", "x=1&x=2", false},
		{"empty inbound", "token=fixed", "", "token=fixed", false},
		{"multi-value inbound", "page=1", "x=1&x=2", "page=1&x=1&x=2", false},
		{"malformed inbound", "token=fixed", "%zz", "", true},
		{"malformed target", "%zz", "biz=1", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mergeQuery(tc.target, tc.inbound)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("mergeQuery(%q, %q) = %q, want error", tc.target, tc.inbound, got)
				}
				if got != "" {
					t.Fatalf("mergeQuery(%q, %q) error must not carry a partial query, got %q", tc.target, tc.inbound, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("mergeQuery(%q, %q) unexpected error: %v", tc.target, tc.inbound, err)
			}
			if got != tc.want {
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

// TestServeHTTPRejectsUnparseableQuery guards against the query-splitting
// flaw where URL.Query() silently dropped parse errors: a request such as
// "?id=123&x=%zz" used to be signed over the surviving parameters yet could
// reach the upstream with an emptied query.
func TestServeHTTPRejectsUnparseableQuery(t *testing.T) {
	var upstreamCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := newTestHandler(upstream.URL, audit)
	request := requestFor(upstream.URL)
	request.URL.RawQuery = "id=123&x=%zz"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "ESB_40001") ||
		!strings.Contains(response.Body.String(), "invalid query string") {
		t.Fatalf("response body = %s, want ESB_40001 invalid query string", response.Body.String())
	}
	if upstreamCalls != 0 {
		t.Fatalf("upstream called %d times, want 0", upstreamCalls)
	}
	logs := audit.snapshot()
	if len(logs) != 1 || logs[0].ESBStatus != "REJECTED" ||
		!strings.Contains(logs[0].ErrorMsg, "invalid query string") {
		t.Fatalf("rejection audit = %+v", logs)
	}
}

// TestServeHTTPRejectsSemicolonQuery covers the second parse divergence:
// url.ParseQuery refuses semicolon-separated pairs, which URL.Query() used to
// swallow while the raw query was still forwarded upstream.
func TestServeHTTPRejectsSemicolonQuery(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()

	handler := newTestHandler(upstream.URL, &testAuditRepo{})
	request := requestFor(upstream.URL)
	request.URL.RawQuery = "id=123;x=1"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", response.Code, response.Body.String())
	}
}

// TestServeHTTPSignedQueryMatchesUpstreamQuery proves the signed query and the
// forwarded query share one representation: the signature is computed over
// parsedQuery.Encode() and the upstream must receive exactly that query.
func TestServeHTTPSignedQueryMatchesUpstreamQuery(t *testing.T) {
	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	const secret = "signed-query-secret"
	handler := NewHandler(HandlerConfig{
		Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
		DataAuth: &DataAuthConfig{Secret: secret, Required: true},
	}, &testConfigRepo{
		system:  esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL, HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}, &testAuditRepo{})

	body := `{}`
	request := httptest.NewRequest(http.MethodPost, "/Esb/Service/A?id=123&biz=7", strings.NewReader(body))
	request.Header.Set("X-ESB-System-Name", "A")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	request.Header.Set("X-ESB-Request-Id", "req-signed")
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	// The canonical query the handler signs: the inbound query re-encoded.
	signedQuery := (url.Values{"id": {"123"}, "biz": {"7"}}).Encode()
	request.Header.Set("X-ESB-Timestamp", timestamp)
	request.Header.Set("X-ESB-Signature",
		signInboundRequest(secret, http.MethodPost, "req-signed", "A", "SVC", timestamp, "/Esb/Service/A", signedQuery, []byte(body)))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want signature over re-encoded query to pass", response.Code, response.Body.String())
	}
	if gotQuery != signedQuery {
		t.Fatalf("upstream query = %q, want %q (identical to signed query)", gotQuery, signedQuery)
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
