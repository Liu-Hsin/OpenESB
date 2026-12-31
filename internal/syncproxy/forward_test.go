package syncproxy

import (
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/secretbox"
)

// setMasterKey installs a fresh master key so that downstream credentials
// can be sealed and opened. It returns the cipher built from that key.
func setMasterKey(t *testing.T) *secretbox.Box {
	t.Helper()
	key, err := secretbox.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(secretbox.MasterKeyEnv, key)
	// The cipher is cached on first use, so reset it for the new key.
	credentialBoxOnce = sync.Once{}
	credentialBox = nil
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestServicePassThroughHeadersNarrowForwardedHeaders(t *testing.T) {
	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
				PassThroughHeaders: []string{"X-Tenant"},
			},
		}, audit)

	request := requestFor(upstream.URL)
	request.Header.Set("X-Tenant", "acme")
	request.Header.Set("X-Other", "should-not-pass")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("response = %d body=%s", response.Code, response.Body.String())
	}
	if received.Get("X-Tenant") != "acme" {
		t.Fatalf("allowed header was not forwarded: %v", received)
	}
	if received.Get("X-Other") != "" {
		t.Fatalf("header outside the allow list was forwarded: %v", received)
	}
}

func TestServicePassThroughHeadersCannotWidenTheGlobalAllowList(t *testing.T) {
	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{
		PassThroughHeaders: []string{"X-Global"},
		Logger:             slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}, &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
		service: esb.Service{
			SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
			PassThroughHeaders: []string{"X-Global", "X-Service"},
		},
	}, audit)

	request := requestFor(upstream.URL)
	request.Header.Set("X-Global", "global")
	request.Header.Set("X-Service", "service")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("response = %d body=%s", response.Code, response.Body.String())
	}
	if received.Get("X-Global") != "global" {
		t.Fatalf("header named by both allow lists was not forwarded: %v", received)
	}
	if received.Get("X-Service") != "" {
		t.Fatalf("service allow list widened the global list: %v", received)
	}
}

func TestAllowedOutboundHeaderIntersectsServiceAndGlobalAllowlists(t *testing.T) {
	global := []string{"X-Tenant", "X-Trace-Id"}
	service := []string{"X-Tenant", "X-Region"}
	if !allowedOutboundHeader("X-Tenant", global, service) {
		t.Fatal("header named by both allow lists must be forwarded (intersection hit)")
	}
	if allowedOutboundHeader("X-Region", global, service) {
		t.Fatal("header only in the service list must be withheld when a global list exists (intersection miss)")
	}
	if allowedOutboundHeader("X-Service-Only", global, []string{"X-Service-Only"}) {
		t.Fatal("header in the service list only must be withheld because the global list exists")
	}
	if allowedOutboundHeader("X-Global-Only", []string{"X-Global-Only"}, service) {
		t.Fatal("header in the global list only must be withheld because the service list exists")
	}
	if !allowedOutboundHeader("X-Trace-Id", nil, nil) {
		t.Fatal("with no allow lists a non-sensitive header must be forwarded")
	}
	if allowedOutboundHeader("Authorization", nil, nil) {
		t.Fatal("with no allow lists a credential header must be withheld")
	}
}

func TestDownstreamBearerCredentialIsInjected(t *testing.T) {
	box := setMasterKey(t)
	sealed, err := box.Seal("downstream-token")
	if err != nil {
		t.Fatal(err)
	}

	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
				AuthType: "bearer", AuthCredential: sealed,
			},
		}, audit)

	request := requestFor(upstream.URL)
	request.Header.Set("Authorization", "caller-supplied")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if received.Get("Authorization") != "Bearer downstream-token" {
		t.Fatalf("downstream authorization = %q", received.Get("Authorization"))
	}
}

func TestDownstreamBasicCredentialIsInjected(t *testing.T) {
	box := setMasterKey(t)
	sealed, err := box.Seal("pa55word")
	if err != nil {
		t.Fatal(err)
	}

	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
				AuthType: "basic", AuthUsername: "svc", AuthCredential: sealed,
			},
		}, audit)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(upstream.URL))

	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte("svc:pa55word"))
	if received.Get("Authorization") != expected {
		t.Fatalf("downstream authorization = %q, want %q", received.Get("Authorization"), expected)
	}
}

func TestDownstreamAPIKeyCredentialUsesConfiguredHeader(t *testing.T) {
	box := setMasterKey(t)
	sealed, err := box.Seal("api-key-value")
	if err != nil {
		t.Fatal(err)
	}

	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
				AuthType: "api_key", AuthHeaderName: "X-Api-Key", AuthCredential: sealed,
			},
		}, audit)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, requestFor(upstream.URL))

	if received.Get("X-Api-Key") != "api-key-value" {
		t.Fatalf("downstream api key = %q", received.Get("X-Api-Key"))
	}
}

func TestDownstreamAuthIsNotAppliedWhenTypeIsNone(t *testing.T) {
	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
				AuthType:           "none",
				PassThroughHeaders: []string{"Authorization"},
			},
		}, audit)

	request := requestFor(upstream.URL)
	request.Header.Set("Authorization", "caller-supplied")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if received.Get("Authorization") != "caller-supplied" {
		t.Fatalf("caller authorization was modified: %q", received.Get("Authorization"))
	}
}

func TestAbbreviatedRequestIdHeaderIsRejected(t *testing.T) {
	for _, header := range []string{"X-Request-Id", "Request-Id"} {
		audit := &testAuditRepo{}
		handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
			&testConfigRepo{
				system:  esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
				service: esb.Service{SystemID: 11, ServiceID: "SVC", TargetURL: "http://example.com", Enabled: true},
			}, audit)
		request := requestFor("")
		request.Header.Set("X-ESB-Request-Id", "")
		request.Header.Set(header, "req-1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("abbreviated header %s was accepted: %d", header, response.Code)
		}
		if !strings.Contains(response.Body.String(), "X-ESB-Request-Id") {
			t.Errorf("error did not name the expected header: %s", response.Body.String())
		}
	}
}

func TestAbbreviatedSystemNameHeaderIsRejected(t *testing.T) {
	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system:  esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{SystemID: 11, ServiceID: "SVC", TargetURL: "http://example.com", Enabled: true},
		}, audit)
	request := requestFor("")
	request.Header.Set("X-ESB-System-Name", "")
	request.Header.Set("X-System-Name", "A")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("abbreviated system header was accepted: %d", response.Code)
	}
	if !strings.Contains(response.Body.String(), "X-ESB-System-Name") {
		t.Fatalf("error did not name the expected header: %s", response.Body.String())
	}
}

func TestServiceIDHeaderRequiresXESBPrefix(t *testing.T) {
	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system:  esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{SystemID: 11, ServiceID: "SVC", TargetURL: "http://example.com", Enabled: true},
		}, audit)

	request := requestFor("")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code == http.StatusBadRequest {
		t.Fatalf("X-ESB-Service-Id spelling was rejected: %d body=%s",
			response.Code, response.Body.String())
	}

	legacy := requestFor("")
	legacy.Header.Set("Service-Id", "SVC")
	legacy.Header.Del("X-ESB-Service-Id")
	legacyResponse := httptest.NewRecorder()
	handler.ServeHTTP(legacyResponse, legacy)
	if legacyResponse.Code != http.StatusBadRequest ||
		!strings.Contains(legacyResponse.Body.String(), "X-ESB-Service-Id") {
		t.Fatalf("legacy Service-Id was not rejected with guidance: %d body=%s",
			legacyResponse.Code, legacyResponse.Body.String())
	}
}

func TestCredentialHeadersAreNotForwardedByDefault(t *testing.T) {
	for _, name := range []string{"Authorization", "Cookie", "X-Api-Key", "X-Auth-Token", "X-CSRF-Token", "proxy-authorization"} {
		if allowedOutboundHeader(name, nil, nil) {
			t.Errorf("%s must not be forwarded when no allow list is configured", name)
		}
	}
	if !allowedOutboundHeader("X-Trace-Id", nil, nil) {
		t.Error("non-credential header should still be forwarded by default")
	}
	for _, name := range []string{"Authorization", "Cookie", "X-Api-Key", "X-Auth-Token", "X-CSRF-Token"} {
		if !allowedOutboundHeader(name, []string{name}, nil) {
			t.Errorf("%s should pass when named in the global allow list", name)
		}
		if !allowedOutboundHeader(name, nil, []string{name}) {
			t.Errorf("%s should pass when named in the service allow list", name)
		}
	}
	if allowedOutboundHeader("Authorization", []string{"X-Tenant"}, nil) {
		t.Error("Authorization must not pass a global allow list that does not name it")
	}
	if allowedOutboundHeader("proxy-authorization", []string{"proxy-authorization"}, nil) {
		t.Error("Proxy-Authorization is hop-by-hop and must never pass")
	}
}

func TestCredentialsAreWithheldFromUpstreamWithoutAllowlist(t *testing.T) {
	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
			},
		}, &testAuditRepo{})

	request := requestFor(upstream.URL)
	request.Header.Set("Cookie", "sid=1")
	request.Header.Set("X-Api-Key", "k")
	request.Header.Set("X-Auth-Token", "t")
	request.Header.Set("X-CSRF-Token", "c")
	request.Header.Set("X-Trace-Id", "trace-1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	for _, name := range []string{"Authorization", "Cookie", "X-Api-Key", "X-Auth-Token", "X-CSRF-Token"} {
		if got := received.Get(name); got != "" {
			t.Errorf("credential header %s leaked upstream: %q", name, got)
		}
	}
	if received.Get("X-Trace-Id") != "trace-1" {
		t.Fatalf("non-sensitive header was not forwarded: %v", received)
	}
}

func TestExplicitAllowlistPermitsCredentialHeader(t *testing.T) {
	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{
				SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL + "/resource",
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
				PassThroughHeaders: []string{"Authorization"},
			},
		}, &testAuditRepo{})

	request := requestFor(upstream.URL)
	request.Header.Set("Authorization", "Bearer caller-token")
	request.Header.Set("Cookie", "sid=1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if received.Get("Authorization") != "Bearer caller-token" {
		t.Fatalf("explicitly allowed Authorization not forwarded: %q", received.Get("Authorization"))
	}
	if received.Get("Cookie") != "" {
		t.Fatalf("unlisted Cookie forwarded: %q", received.Get("Cookie"))
	}
}
