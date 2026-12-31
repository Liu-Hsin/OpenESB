package admin

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

type mockConfigRepo struct {
	systems  []esb.System
	services []esb.Service
}

func (m *mockConfigRepo) GetSystemByCode(context.Context, string) (*esb.System, error) {
	return nil, esb.ErrNotFound
}
func (m *mockConfigRepo) GetSystemByName(context.Context, string) (*esb.System, error) {
	return nil, esb.ErrNotFound
}
func (m *mockConfigRepo) GetService(context.Context, int64, string) (*esb.Service, error) {
	return nil, esb.ErrNotFound
}
func (m *mockConfigRepo) GetServiceByID(_ context.Context, id int64) (*esb.Service, error) {
	for _, item := range m.services {
		if item.ID == id {
			copied := item
			return &copied, nil
		}
	}
	return nil, esb.ErrNotFound
}
func (m *mockConfigRepo) ListSystems(context.Context) ([]esb.System, error) {
	return m.systems, nil
}
func (m *mockConfigRepo) CreateSystem(_ context.Context, s *esb.System) error {
	s.ID = 1
	m.systems = append(m.systems, *s)
	return nil
}
func (m *mockConfigRepo) UpdateSystem(context.Context, *esb.System) error {
	return nil
}
func (m *mockConfigRepo) DeleteSystem(context.Context, int64) error {
	return nil
}
func (m *mockConfigRepo) ListServices(context.Context, int64) ([]esb.Service, error) {
	return m.services, nil
}
func (m *mockConfigRepo) CreateService(_ context.Context, s *esb.Service) error {
	s.ID = 1
	m.services = append(m.services, *s)
	return nil
}
func (m *mockConfigRepo) UpdateService(_ context.Context, s *esb.Service) error {
	for i, item := range m.services {
		if item.ID == s.ID {
			m.services[i] = *s
			return nil
		}
	}
	return esb.ErrNotFound
}
func (m *mockConfigRepo) DeleteService(context.Context, int64) error {
	return nil
}
func (m *mockConfigRepo) Ping(context.Context) error {
	return nil
}

type mockAuditRepo struct {
	log esb.CallLog
}

func (m *mockAuditRepo) Insert(context.Context, *esb.CallLog) (int64, error) {
	return 1, nil
}
func (m *mockAuditRepo) GetByID(context.Context, int64) (*esb.CallLog, error) {
	copy := m.log
	return &copy, nil
}
func (m *mockAuditRepo) ExistsSuccessfulRequest(context.Context, string, string) (bool, error) {
	return false, nil
}
func (m *mockAuditRepo) Query(context.Context, esb.LogQuery) ([]esb.CallLog, int64, error) {
	return []esb.CallLog{m.log}, 1, nil
}
func (m *mockAuditRepo) Ping(context.Context) error {
	return nil
}

type mockRetryer struct{}

func (m *mockRetryer) Retry(_ context.Context, log *esb.CallLog) (*esb.CallLog, error) {
	copy := *log
	copy.ID = 99
	copy.RequestID = "retry-request"
	copy.AttemptNo++
	return &copy, nil
}

func TestSystemsCRUDAndAuth(t *testing.T) {
	cfgRepo := &mockConfigRepo{}
	handler := NewHandler(AdminConfig{APIToken: "secret", StrictSSRF: true}, cfgRepo, &mockAuditRepo{}, &mockRetryer{})

	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, "/api/systems", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d", unauth.Code)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/systems",
		strings.NewReader(`{"system_code":"A","description":"test","enabled":true}`))
	request.Header.Set("X-Admin-Token", "secret")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	var created esb.System
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || created.ID != 1 {
		t.Fatalf("created=%+v err=%v", created, err)
	}
}

func withAdminToken(request *http.Request) *http.Request {
	request.Header.Set("X-Admin-Token", "test-shared")
	return request
}

func TestLogsRetryAndPagination(t *testing.T) {
	audit := &mockAuditRepo{log: esb.CallLog{ID: 7, RequestID: "req-1", ESBStatus: "UPSTREAM_ERROR"}}
	handler := NewHandler(AdminConfig{APIToken: "test-shared", StrictSSRF: true}, &mockConfigRepo{}, audit, &mockRetryer{})

	list := httptest.NewRecorder()
	handler.ServeHTTP(list, withAdminToken(httptest.NewRequest(http.MethodGet, "/api/logs?page=1&page_size=20", nil)))
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"total":1`) {
		t.Fatalf("list status=%d body=%s", list.Code, list.Body.String())
	}

	retry := httptest.NewRecorder()
	handler.ServeHTTP(retry, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/logs/7/retry", nil)))
	if retry.Code != http.StatusCreated || !strings.Contains(retry.Body.String(), `"request_id":"retry-request"`) {
		t.Fatalf("retry status=%d body=%s", retry.Code, retry.Body.String())
	}
}

func TestStaticAndSPAFallback(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("<html>spa</html>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "asset.txt"), []byte("asset"), 0600); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(AdminConfig{WebDir: root}, &mockConfigRepo{}, &mockAuditRepo{}, nil)

	asset := httptest.NewRecorder()
	handler.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/asset.txt", nil))
	if asset.Code != http.StatusOK || asset.Body.String() != "asset" {
		t.Fatalf("asset status=%d body=%q", asset.Code, asset.Body.String())
	}

	spa := httptest.NewRecorder()
	handler.ServeHTTP(spa, httptest.NewRequest(http.MethodGet, "/logs/7", nil))
	if spa.Code != http.StatusOK || !strings.Contains(spa.Body.String(), "spa") {
		t.Fatalf("spa status=%d body=%q", spa.Code, spa.Body.String())
	}

	traversal := httptest.NewRecorder()
	handler.ServeHTTP(traversal, httptest.NewRequest(http.MethodGet, "/../secret", nil))
	if traversal.Code == http.StatusOK {
		t.Fatal("directory traversal unexpectedly served")
	}

	for _, path := range []string{"/Esb", "/Esb/Service/A"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("%s returned %d, want 404 instead of SPA", path, response.Code)
		}
	}
}

func TestServiceValidation(t *testing.T) {
	h := &handler{cfg: AdminConfig{StrictSSRF: true}.withDefaults()}
	valid := esb.Service{SystemID: 1, ServiceID: "SVC", HTTPMethod: "POST",
		TargetURL: "https://api.example.com/v1", TimeoutMS: 10000}
	if !h.validService(valid) {
		t.Fatal("valid public service rejected")
	}
	for _, target := range []string{
		"http://127.0.0.1/hook",
		"http://localhost/hook",
		"https://[::1]/hook",
	} {
		valid.TargetURL = target
		if h.validService(valid) {
			t.Errorf("unsafe target accepted: %s", target)
		}
	}
	valid.TargetURL = "https://api.example.com/v1"
	valid.TransformRuleJSON = `{"request_map":{"source":"target"}}`
	if !h.validService(valid) {
		t.Fatal("valid transform rule rejected")
	}
	valid.TransformRuleJSON = `{"request_map":"not-a-map"}`
	if h.validService(valid) {
		t.Fatal("invalid transform rule accepted")
	}
}

func TestServiceValidationRequiresServicePermissionForPrivateTargets(t *testing.T) {
	h := &handler{cfg: AdminConfig{StrictSSRF: true}.withDefaults()}
	privateTarget := "http://" + net.JoinHostPort(net.IPv4(10, 20, 30, 40).String(), "8000") + "/resource"
	service := esb.Service{
		SystemID: 1, ServiceID: "SVC", HTTPMethod: "POST",
		TargetURL: privateTarget, TimeoutMS: 10000,
	}
	if h.validService(service) {
		t.Fatal("private service without explicit permission accepted")
	}
	service.AllowPrivateTarget = true
	if !h.validService(service) {
		t.Fatal("private service with explicit permission rejected")
	}
	service.TargetURL = "http://[fd00::1]:8000/resource"
	if !h.validService(service) {
		t.Fatal("IPv6 ULA service with explicit permission rejected")
	}
	for _, target := range []string{
		"http://127.0.0.1:8000/resource",
		"http://169.254.1.1:8000/resource",
		"http://[::1]:8000/resource",
		"http://[fe80::1]:8000/resource",
		"http://metadata/resource",
	} {
		service.TargetURL = target
		if h.validService(service) {
			t.Errorf("always-blocked target accepted with private permission: %s", target)
		}
	}
}

func TestServicesListCanReturnAllServices(t *testing.T) {
	repo := &mockConfigRepo{services: []esb.Service{{ID: 1, ServiceID: "SVC"}}}
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, repo, &mockAuditRepo{}, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, withAdminToken(httptest.NewRequest(http.MethodGet, "/api/services", nil)))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"SVC"`) {
		t.Fatalf("services status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestLogRetryRejectsSuccessfulCallAndInvalidFilters(t *testing.T) {
	audit := &mockAuditRepo{log: esb.CallLog{ID: 7, RequestID: "req-1", ESBStatus: "OK"}}
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, &mockConfigRepo{}, audit, &mockRetryer{})

	retry := httptest.NewRecorder()
	handler.ServeHTTP(retry, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/logs/7/retry", nil)))
	if retry.Code != http.StatusConflict {
		t.Fatalf("retry status=%d body=%s", retry.Code, retry.Body.String())
	}

	for _, path := range []string{
		"/api/logs?page=NaN",
		"/api/logs?page_size=101",
		"/api/logs?start_time=not-a-time",
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, withAdminToken(httptest.NewRequest(http.MethodGet, path, nil)))
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d, want 400", path, response.Code)
		}
	}
}

func TestJSONBodyLimitAndTrailingValues(t *testing.T) {
	handler := NewHandler(AdminConfig{APIToken: "test-shared"}, &mockConfigRepo{}, &mockAuditRepo{}, nil)
	body := `{"system_code":"A","enabled":true,"extra":"` +
		strings.Repeat("x", (1<<20)+1) + `"}`
	large := httptest.NewRecorder()
	handler.ServeHTTP(large, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/systems", strings.NewReader(body))))
	if large.Code != http.StatusBadRequest {
		t.Fatalf("large JSON status=%d, want 400", large.Code)
	}

	trailing := httptest.NewRecorder()
	handler.ServeHTTP(trailing, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/systems",
		strings.NewReader(`{"system_code":"A"} {}`))))
	if trailing.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON status=%d, want 400", trailing.Code)
	}
}

func TestOpenModeIsFailClosed(t *testing.T) {
	handler := NewHandler(AdminConfig{}, &mockConfigRepo{}, &mockAuditRepo{}, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/systems", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous admin access status=%d, want 401; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminSecurityHeadersOnAllResponses(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("<html>spa</html>"), 0600); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(AdminConfig{APIToken: "secret", WebDir: root}, &mockConfigRepo{}, &mockAuditRepo{}, nil)
	check := func(label string, header http.Header, wantHSTS bool) {
		t.Helper()
		want := map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "no-referrer",
			"Content-Security-Policy": contentSecurityPolicy,
		}
		for key, value := range want {
			if got := header.Get(key); got != value {
				t.Errorf("%s: %s = %q, want %q", label, key, got, value)
			}
		}
		hsts := header.Get("Strict-Transport-Security")
		if wantHSTS {
			if !strings.Contains(hsts, "max-age=31536000") || !strings.Contains(hsts, "includeSubDomains") {
				t.Errorf("%s: Strict-Transport-Security = %q", label, hsts)
			}
		} else if hsts != "" {
			t.Errorf("%s: unexpected Strict-Transport-Security %q", label, hsts)
		}
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		token  bool
		want   int
	}{
		{"health", http.MethodGet, "/healthz", false, http.StatusOK},
		{"static", http.MethodGet, "/", false, http.StatusOK},
		{"api authorized", http.MethodGet, "/api/systems", true, http.StatusOK},
		{"api unauthorized", http.MethodGet, "/api/systems", false, http.StatusUnauthorized},
		{"api not found", http.MethodGet, "/api/unknown", false, http.StatusNotFound},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.token {
			req.Header.Set("X-Admin-Token", "secret")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
		check(tc.name, rec.Header(), false)
	}

	tlsReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, tlsReq)
	check("tls", rec.Header(), true)
}
