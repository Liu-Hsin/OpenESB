package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/secretbox"
)

// newAuthenticatedHandler builds a handler with an explicit admin token so
// tests exercise the real authentication path instead of open mode.
func newAuthenticatedHandler(cfgRepo esb.ConfigRepo) http.Handler {
	return NewHandler(AdminConfig{APIToken: "test-shared", StrictSSRF: true}, cfgRepo, &mockAuditRepo{}, &mockRetryer{})
}

func authedRequest(method, target string, body io.Reader) *http.Request {
	request := httptest.NewRequest(method, target, body)
	request.Header.Set("X-Admin-Token", "test-shared")
	return request
}

func TestSecretBoxRoundTrip(t *testing.T) {
	key, err := secretbox.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("super-secret-token")
	if err != nil {
		t.Fatal(err)
	}
	if sealed == "super-secret-token" || strings.Contains(sealed, "super-secret-token") {
		t.Fatalf("secret was not encrypted: %q", sealed)
	}
	opened, err := box.Open(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if opened != "super-secret-token" {
		t.Fatalf("opened = %q", opened)
	}
}

func TestSecretBoxRejectsWrongKeyAndTampering(t *testing.T) {
	key, err := secretbox.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("token")
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := secretbox.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	otherBox, err := secretbox.New(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherBox.Open(sealed); err == nil {
		t.Fatal("credential opened with a different key")
	}
	tampered := []byte(sealed)
	tampered[len(tampered)-1] ^= 'A' ^ 'B'
	if _, err := box.Open(string(tampered)); err == nil {
		t.Fatal("tampered credential opened successfully")
	}
}

func TestSecretBoxRejectsInvalidMasterKey(t *testing.T) {
	if _, err := secretbox.New(""); err == nil {
		t.Fatal("empty master key accepted")
	}
	if _, err := secretbox.New("not-base64!!"); err == nil {
		t.Fatal("malformed master key accepted")
	}
	if _, err := secretbox.New("c2hvcnQ="); err == nil {
		t.Fatal("short master key accepted")
	}
}

// setMasterKey installs a fresh master key for the duration of a test so
// that credential encryption is available.
func setMasterKey(t *testing.T) {
	t.Helper()
	key, err := secretbox.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(secretbox.MasterKeyEnv, key)
}

func TestServiceCredentialIsNeverEchoed(t *testing.T) {
	setMasterKey(t)
	cfgRepo := &mockConfigRepo{}
	handler := newAuthenticatedHandler(cfgRepo)

	request := authedRequest(http.MethodPost, "/api/services",
		strings.NewReader(`{"system_id":1,"service_id":"SVC","service_name":"Create",
			"description":"creates an order","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"auth_type":"bearer",
			"auth_credential":"super-secret-token","enabled":true}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	if strings.Contains(body, "super-secret-token") {
		t.Fatalf("credential leaked in response: %s", body)
	}
	var created serviceView
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.AuthCredentialSet {
		t.Fatal("credential presence was not reported")
	}
	if created.AuthCredentialMask == "" {
		t.Fatal("credential mask was not produced")
	}
	if created.Description != "creates an order" {
		t.Fatalf("description = %q", created.Description)
	}

	// The repository must hold the encrypted form, never the plaintext.
	if len(cfgRepo.services) != 1 {
		t.Fatalf("stored services = %d", len(cfgRepo.services))
	}
	stored := cfgRepo.services[0].AuthCredential
	if stored == "super-secret-token" {
		t.Fatal("credential was stored in plaintext")
	}
	if stored == "" {
		t.Fatal("credential was not stored")
	}
}

func TestServiceCredentialOmittedOnUpdateKeepsExisting(t *testing.T) {
	setMasterKey(t)
	cfgRepo := &mockConfigRepo{}
	handler := newAuthenticatedHandler(cfgRepo)

	request := authedRequest(http.MethodPost, "/api/services",
		strings.NewReader(`{"system_id":1,"service_id":"SVC","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"auth_type":"bearer",
			"auth_credential":"first-token","enabled":true}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	original := cfgRepo.services[0].AuthCredential
	if original == "" {
		t.Fatal("credential was not stored on create")
	}

	update := authedRequest(http.MethodPut, "/api/services/1",
		strings.NewReader(`{"system_id":1,"service_id":"SVC","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"auth_type":"bearer","enabled":true}`))
	updateResponse := httptest.NewRecorder()
	handler.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", updateResponse.Code, updateResponse.Body.String())
	}
	if got := cfgRepo.services[0].AuthCredential; got != original {
		t.Fatalf("omitted credential changed the stored value: %q", got)
	}
}

func TestServicePassThroughHeadersAreNormalizedAndValidated(t *testing.T) {
	cfgRepo := &mockConfigRepo{}
	handler := newAuthenticatedHandler(cfgRepo)

	request := authedRequest(http.MethodPost, "/api/services",
		strings.NewReader(`{"system_id":1,"service_id":"SVC","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"pass_through_headers":["X-Tenant","x-tenant"," X-Trace "],
			"enabled":true}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	stored := cfgRepo.services[0].PassThroughHeaders
	if len(stored) != 2 || stored[0] != "X-Tenant" || stored[1] != "X-Trace" {
		t.Fatalf("normalized headers = %v", stored)
	}
}

func TestServiceRejectsReservedPassThroughHeaders(t *testing.T) {
	for _, header := range []string{"X-ESB-Request-Id", "Host", "Content-Length", "Connection"} {
		cfgRepo := &mockConfigRepo{}
		handler := newAuthenticatedHandler(cfgRepo)
		body := `{"system_id":1,"service_id":"SVC","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"pass_through_headers":["` + header + `"],"enabled":true}`
		request := authedRequest(http.MethodPost, "/api/services", strings.NewReader(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("reserved header %q accepted: %d", header, response.Code)
		}
	}
}

func TestServiceRejectsIncompleteAuthConfiguration(t *testing.T) {
	cases := []string{
		`{"auth_type":"bearer"}`,
		`{"auth_type":"basic"}`,
		`{"auth_type":"basic","auth_username":"svc"}`,
		`{"auth_type":"api_key"}`,
		`{"auth_type":"api_key","auth_header_name":"X-Api-Key"}`,
		`{"auth_type":"custom_header","auth_credential":"token"}`,
		`{"auth_type":"unknown"}`,
	}
	for _, extra := range cases {
		cfgRepo := &mockConfigRepo{}
		handler := newAuthenticatedHandler(cfgRepo)
		body := `{"system_id":1,"service_id":"SVC","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"enabled":true,` +
			strings.TrimPrefix(strings.TrimSuffix(extra, "}"), "{") + "}"
		request := authedRequest(http.MethodPost, "/api/services", strings.NewReader(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("payload %s accepted: %d", extra, response.Code)
		}
	}
}

func TestServiceAcceptsCompleteAuthConfigurations(t *testing.T) {
	setMasterKey(t)
	cases := []string{
		`"auth_type":"none"`,
		`"auth_type":"bearer","auth_credential":"token"`,
		`"auth_type":"basic","auth_username":"svc","auth_credential":"password"`,
		`"auth_type":"api_key","auth_header_name":"X-Api-Key","auth_credential":"secret"`,
		`"auth_type":"custom_header","auth_header_name":"X-Signature","auth_credential":"secret"`,
	}
	for _, extra := range cases {
		cfgRepo := &mockConfigRepo{}
		handler := newAuthenticatedHandler(cfgRepo)
		body := `{"system_id":1,"service_id":"SVC","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"enabled":true,` + extra + `}`
		request := authedRequest(http.MethodPost, "/api/services", strings.NewReader(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusCreated {
			t.Errorf("payload %s rejected: %d body=%s", extra, response.Code, response.Body.String())
		}
	}
}

func TestServiceRejectsCredentialWithoutMasterKey(t *testing.T) {
	t.Setenv(secretbox.MasterKeyEnv, "")
	cfgRepo := &mockConfigRepo{}
	handler := newAuthenticatedHandler(cfgRepo)
	request := authedRequest(http.MethodPost, "/api/services",
		strings.NewReader(`{"system_id":1,"service_id":"SVC","target_url":"https://api.example.com/v1",
			"http_method":"POST","timeout_ms":10000,"auth_type":"bearer",
			"auth_credential":"token","enabled":true}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("credential accepted without a master key: %d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"code":"CREDENTIAL_ENCRYPTION_UNAVAILABLE"`) {
		t.Fatalf("unexpected error code without a master key: %s", response.Body.String())
	}
	if len(cfgRepo.services) != 0 {
		t.Fatal("service was stored despite the credential failure")
	}
}

func TestServiceListHidesCredential(t *testing.T) {
	setMasterKey(t)
	cfgRepo := &mockConfigRepo{services: []esb.Service{{
		ID: 1, SystemID: 1, ServiceID: "SVC", TargetURL: "https://api.example.com/v1",
		HTTPMethod: "POST", TimeoutMS: 10000, AuthType: AuthTypeBearer, AuthCredential: "sealed-value",
	}}}
	handler := newAuthenticatedHandler(cfgRepo)
	request := authedRequest(http.MethodGet, "/api/services", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("list status=%d", response.Code)
	}
	if strings.Contains(response.Body.String(), "sealed-value") {
		t.Fatalf("credential leaked in list response: %s", response.Body.String())
	}
}
