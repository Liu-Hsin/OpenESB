package syncproxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

type testConfigRepo struct {
	system  esb.System
	service esb.Service
}

func (m *testConfigRepo) GetSystemByCode(_ context.Context, code string) (*esb.System, error) {
	if code != m.system.SystemCode {
		return nil, esb.ErrNotFound
	}
	system := m.system
	return &system, nil
}
func (m *testConfigRepo) GetService(_ context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	if systemID != m.system.ID || serviceID != m.service.ServiceID {
		return nil, esb.ErrNotFound
	}
	service := m.service
	return &service, nil
}
func (m *testConfigRepo) GetServiceByID(_ context.Context, id int64) (*esb.Service, error) {
	if id != m.service.ID {
		return nil, esb.ErrNotFound
	}
	service := m.service
	return &service, nil
}
func (m *testConfigRepo) ListSystems(context.Context) ([]esb.System, error) { return nil, nil }
func (m *testConfigRepo) CreateSystem(context.Context, *esb.System) error   { return nil }
func (m *testConfigRepo) UpdateSystem(context.Context, *esb.System) error   { return nil }
func (m *testConfigRepo) DeleteSystem(context.Context, int64) error         { return nil }
func (m *testConfigRepo) ListServices(context.Context, int64) ([]esb.Service, error) {
	return nil, nil
}
func (m *testConfigRepo) CreateService(context.Context, *esb.Service) error { return nil }
func (m *testConfigRepo) UpdateService(context.Context, *esb.Service) error { return nil }
func (m *testConfigRepo) DeleteService(context.Context, int64) error        { return nil }

type testAuditRepo struct {
	mu        sync.Mutex
	logs      []esb.CallLog
	exists    bool
	insertErr error
}

func (m *testAuditRepo) Insert(_ context.Context, call *esb.CallLog) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.insertErr != nil {
		return 0, m.insertErr
	}
	call.ID = int64(len(m.logs) + 1)
	m.logs = append(m.logs, *call)
	return call.ID, nil
}
func (m *testAuditRepo) GetByID(context.Context, int64) (*esb.CallLog, error) {
	return nil, esb.ErrNotFound
}
func (m *testAuditRepo) ExistsSuccessfulRequest(context.Context, string, string) (bool, error) {
	return m.exists, nil
}
func (m *testAuditRepo) Query(context.Context, esb.LogQuery) ([]esb.CallLog, int64, error) {
	return nil, 0, nil
}
func (m *testAuditRepo) snapshot() []esb.CallLog {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]esb.CallLog(nil), m.logs...)
}

func newTestHandler(target string, audit *testAuditRepo) *Handler {
	return NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: target,
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
			},
		}, audit)
}

func requestFor(target string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/Esb/Service/A?x=1&x=2", strings.NewReader(`{"hello":"world"}`))
	request.Header.Set("X-ESB-System-Name", "A")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	request.Header.Set("X-ESB-Request-Id", "req-1")
	request.Header.Set("Authorization", "secret")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-ESB-Untrusted", "remove-me")
	return request
}

func TestServeHTTPForwardsAndAuditsFullExchange(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RawQuery != "x=1&x=2" {
			t.Errorf("request method/query = %s %q", r.Method, r.URL.RawQuery)
		}
		if r.Header.Get("X-ESB-Untrusted") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected forwarded headers: %v", r.Header)
		}
		if r.Header.Get("X-ESB-Request-Id") != "req-1" || r.Header.Get("X-ESB-Service-Id") != "SVC" {
			t.Errorf("ESB headers not added: %v", r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"hello":"world"}` {
			t.Errorf("upstream body=%q", body)
		}
		w.Header().Set("X-Upstream", "yes")
		w.Header().Set("Connection", "X-Internal-Hop")
		w.Header().Set("X-Internal-Hop", "drop")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"created":true}`)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := newTestHandler(upstream.URL+"/resource", audit)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(upstream.URL))
	if response.Code != http.StatusCreated || response.Body.String() != `{"created":true}` {
		t.Fatalf("response = %d %q", response.Code, response.Body.String())
	}
	if response.Header().Get("X-Upstream") != "yes" || response.Header().Get("X-ESB-Request-Id") != "req-1" {
		t.Fatalf("response headers=%v", response.Header())
	}
	if response.Header().Get("X-Internal-Hop") != "" {
		t.Fatalf("hop-by-hop header leaked: %v", response.Header())
	}
	logs := audit.snapshot()
	if len(logs) != 1 {
		t.Fatalf("audit log count=%d", len(logs))
	}
	call := logs[0]
	if call.ESBStatus != "OK" || call.RespStatus != http.StatusCreated ||
		call.ReqHeaders["Authorization"] != "***" || call.ReqBody != `{"hello":"world"}` ||
		len(call.ReqParams["x"]) != 2 || call.RespBody != `{"created":true}` {
		t.Fatalf("unexpected audit log: %+v", call)
	}
}

func TestServeHTTPPassesUpstreamFailureAndDoesNotLoseAuditFailureResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Reason", "business-error")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "upstream failure")
	}))
	defer upstream.Close()
	audit := &testAuditRepo{insertErr: errors.New("database unavailable")}
	handler := newTestHandler(upstream.URL, audit)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(upstream.URL))
	if response.Code != http.StatusInternalServerError || response.Body.String() != "upstream failure" {
		t.Fatalf("response swallowed after audit failure: %d %q", response.Code, response.Body.String())
	}
	if response.Header().Get("X-Reason") != "business-error" {
		t.Fatalf("response header lost: %v", response.Header())
	}
}

func TestServeHTTPRejectsDuplicateAndMissingHeaders(t *testing.T) {
	for _, test := range []struct {
		name   string
		exists bool
		mutate func(*http.Request)
		status int
		code   string
	}{
		{name: "missing header", mutate: func(r *http.Request) { r.Header.Del("X-ESB-Service-Id") }, status: 400, code: "ESB_40001"},
		{name: "duplicate request", exists: true, mutate: func(*http.Request) {}, status: 409, code: "ESB_40901"},
		{name: "legacy service header", mutate: func(r *http.Request) {
			r.Header.Set("Service-Id", "SVC")
			r.Header.Del("X-ESB-Service-Id")
		}, status: 400, code: "ESB_40001"},
	} {
		t.Run(test.name, func(t *testing.T) {
			audit := &testAuditRepo{exists: test.exists}
			handler := newTestHandler("http://127.0.0.1:1", audit)
			request := requestFor("")
			test.mutate(request)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.code) {
				t.Fatalf("response=%d %s", response.Code, response.Body.String())
			}
			if len(audit.snapshot()) != 1 || audit.snapshot()[0].ESBStatus != "REJECTED" {
				t.Fatalf("rejection not audited: %+v", audit.snapshot())
			}
		})
	}
}

func TestStrictSSRFRejectsLoopbackTarget(t *testing.T) {
	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{
		StrictSSRF: true, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}, &testConfigRepo{
		system:  esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
		service: esb.Service{SystemID: 11, ServiceID: "SVC", TargetURL: "http://localhost:8080", Enabled: true},
	}, audit)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(""))
	if response.Code != http.StatusNotFound || len(audit.snapshot()) != 1 {
		t.Fatalf("SSRF response=%d audit=%+v", response.Code, audit.snapshot())
	}
}

func TestStrictSSRFAllowsPrivateTargetOnlyWithServicePermission(t *testing.T) {
	restoreBaselineHostPolicy(t)
	privateTarget := "http://" + net.JoinHostPort(net.IPv4(10, 20, 30, 40).String(), "8000") + "/resource"
	for _, test := range []struct {
		target              string
		privatePermissionOK bool
	}{
		{target: privateTarget, privatePermissionOK: true},
		{target: "http://[fd00::1]:8000/resource", privatePermissionOK: true},
		{target: "http://127.0.0.1:8000/resource"},
		{target: "http://169.254.1.1:8000/resource"},
		{target: "http://[::1]:8000/resource"},
		{target: "http://[fe80::1]:8000/resource"},
	} {
		if err := validateTarget(test.target, true, false); err == nil {
			t.Errorf("target without explicit permission %q accepted", test.target)
		}
		err := validateTarget(test.target, true, true)
		if (err == nil) != test.privatePermissionOK {
			t.Errorf("validateTarget(%q, private permission) err=%v", test.target, err)
		}
	}
}

// TestNonStrictSSRFStillEnforcesBaselineHostPolicy verifies that the
// baseline host policy (hostname blacklist + public-IP rule) is applied
// even when ESB_STRICT_SSRF=false, which now only disables the dial-layer
// deep validation.
func TestNonStrictSSRFStillEnforcesBaselineHostPolicy(t *testing.T) {
	restoreBaselineHostPolicy(t)
	for _, test := range []struct {
		target             string
		allowPrivateTarget bool
		wantErr            bool
	}{
		{target: "http://localhost:8000/resource", wantErr: true},
		{target: "http://127.0.0.1:8000/resource", wantErr: true},
		{target: "http://169.254.169.254/latest/meta-data", wantErr: true},
		{target: "http://metadata.google.internal/computeMetadata/v1", wantErr: true},
		{target: "http://10.0.0.1:8000/resource", wantErr: true},
		{target: "http://192.168.1.10:8000/resource", allowPrivateTarget: true},
		{target: "https://api.example.com/v1"},
	} {
		err := validateTarget(test.target, false, test.allowPrivateTarget)
		if (err != nil) != test.wantErr {
			t.Errorf("validateTarget(%q, strict=false, private=%v) err=%v, wantErr=%v",
				test.target, test.allowPrivateTarget, err, test.wantErr)
		}
	}
}

func TestServeHTTPHonorsRequestTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()
	audit := &testAuditRepo{}
	cfg := HandlerConfig{MaxTimeoutMS: 30, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	repo := &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
		service: esb.Service{SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL,
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}
	response := httptest.NewRecorder()
	NewHandler(cfg, repo, audit).ServeHTTP(response, requestFor(upstream.URL))
	if response.Code != http.StatusBadGateway || !strings.Contains(audit.snapshot()[0].ESBStatus, "TIMEOUT") {
		t.Fatalf("timeout response=%d audit=%+v", response.Code, audit.snapshot())
	}
}

func TestServiceTimeoutDefaultsMaxWhenUnset(t *testing.T) {
	cases := []struct {
		serviceMS, maxMS int
		want             time.Duration
	}{
		{1000, 0, time.Second},
		{0, 0, 10 * time.Second},
		{40000, 0, 30 * time.Second},
		{-1, -5, 10 * time.Second},
		{5000, 2000, 2 * time.Second},
	}
	for _, tc := range cases {
		if got := serviceTimeout(tc.serviceMS, tc.maxMS); got != tc.want {
			t.Errorf("serviceTimeout(%d, %d) = %v, want %v", tc.serviceMS, tc.maxMS, got, tc.want)
		}
	}
}

func TestServeHTTPConnectionRefusalIsAuditedAsGatewayFailure(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	target := upstream.URL
	upstream.Close()
	audit := &testAuditRepo{}
	response := httptest.NewRecorder()
	newTestHandler(target, audit).ServeHTTP(response, requestFor(target))
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "ESB_50201") {
		t.Fatalf("connection refusal response=%d %s", response.Code, response.Body.String())
	}
	logs := audit.snapshot()
	if len(logs) != 1 || logs[0].ESBStatus != "UPSTREAM_ERROR" {
		t.Fatalf("connection refusal audit=%+v", logs)
	}
}

func TestTransportPoolReusesHTTPClientByOrigin(t *testing.T) {
	pool := newTransportPool(HandlerConfig{}.withDefaults())
	first, _ := url.Parse("http://example.test/one")
	second, _ := url.Parse("http://EXAMPLE.TEST/two")
	third, _ := url.Parse("https://example.test/one")
	if pool.client(first, false) != pool.client(second, false) {
		t.Fatal("same origin should reuse an HTTP client")
	}
	if pool.client(first, false) == pool.client(third, false) {
		t.Fatal("different schemes must not share a transport")
	}
	if pool.client(first, false) == pool.client(first, true) {
		t.Fatal("private-target permissions must not share a transport")
	}
}

func TestServeHTTPPathSystemMismatchIsForbidden(t *testing.T) {
	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system:  esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{SystemID: 11, ServiceID: "SVC", TargetURL: "http://example.com", Enabled: true},
		}, audit)
	request := requestFor("")
	request.Header.Set("X-ESB-System-Name", "OTHER")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || len(audit.snapshot()) != 1 {
		t.Fatalf("mismatch response=%d audit=%+v", response.Code, audit.snapshot())
	}
}

func TestServeHTTPAcceptsSystemCodeHeaderMatchingPath(t *testing.T) {
	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system:  esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{SystemID: 11, ServiceID: "SVC", TargetURL: "http://example.com", Enabled: true},
		}, audit)
	request := requestFor("")
	request.Header.Set("X-ESB-System-Name", "A")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code == http.StatusForbidden {
		t.Fatalf("matching system code was rejected: %d body=%s", response.Code, response.Body.String())
	}
}

func TestServeHTTPDoesNotOutliveClientCancellationDuringAudit(t *testing.T) {
	audit := &testAuditRepo{}
	handler := newTestHandler("http://127.0.0.1:1", audit)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := requestFor("")
	request = request.WithContext(ctx)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if len(audit.snapshot()) != 1 {
		t.Fatal("audit insert should use bounded context independent of client cancellation")
	}
}
