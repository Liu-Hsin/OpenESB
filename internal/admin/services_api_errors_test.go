package admin

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/secretbox"
)

const (
	testCredentialPlaintext = "upstream-secret-plaintext"
	testActionableHint      = "credential encryption is not configured; set ESB_CREDENTIAL_KEY or ESB_CREDENTIAL_KEYS to a Base64-encoded 32-byte key"
)

func newServiceErrorHandler(cfgRepo esb.ConfigRepo, sealer *secretbox.Box) http.Handler {
	h := &handler{
		cfg:     AdminConfig{APIToken: "test-shared", StrictSSRF: true}.withDefaults(),
		cfgRepo: cfgRepo,
		sealer:  sealer,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", h.handleAPI)
	return securityHeaders(mux)
}

func servicePayload(extra string) string {
	base := `{"system_id":1,"service_id":"SVC","service_name":"Service",` +
		`"target_url":"https://api.example.com/v1","http_method":"POST","timeout_ms":10000`
	if extra != "" {
		return base + "," + extra + `}`
	}
	return base + `}`
}

func decodeServiceResponse(t *testing.T, raw string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, raw)
	}
	return body
}

func assertErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, status int, code, message string, forbidden []string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status=%d, want %d; body=%s", rec.Code, status, rec.Body.String())
	}
	body := decodeServiceResponse(t, rec.Body.String())
	if body["code"] != code || body["message"] != message {
		t.Fatalf("response=%+v, want code=%s message=%s", body, code, message)
	}
	for _, leaked := range forbidden {
		if strings.Contains(rec.Body.String(), leaked) {
			t.Errorf("response leaked %q: %s", leaked, rec.Body.String())
		}
	}
}

func newTestSealer(t *testing.T) *secretbox.Box {
	t.Helper()
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatalf("build test sealer: %v", err)
	}
	return box
}

func TestServiceCredentialEncryptionUnavailable(t *testing.T) {
	repo := &mockConfigRepo{services: []esb.Service{{
		ID: 1, SystemID: 1, ServiceID: "ORIGINAL", ServiceName: "Service",
		TargetURL: "https://api.example.com/v1", HTTPMethod: "POST", TimeoutMS: 10000,
		AuthType: AuthTypeBearer, AuthCredential: "v1-existing-ciphertext",
	}}}
	h := newServiceErrorHandler(repo, nil)
	body := servicePayload(`"auth_type":"bearer","auth_credential":"` + testCredentialPlaintext + `"`)

	for _, tc := range []struct {
		name   string
		method string
		path   string
	}{
		{"POST", http.MethodPost, "/api/services"},
		{"PUT", http.MethodPut, "/api/services/1"},
		{"PUT missing service", http.MethodPut, "/api/services/99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, withAdminToken(httptest.NewRequest(tc.method, tc.path, strings.NewReader(body))))
			assertErrorResponse(t, rec, http.StatusServiceUnavailable,
				"CREDENTIAL_ENCRYPTION_UNAVAILABLE", testActionableHint,
				[]string{testCredentialPlaintext, "v1-existing-ciphertext"})
		})
	}
	if len(repo.services) != 1 || repo.services[0].AuthCredential != "v1-existing-ciphertext" {
		t.Fatalf("failed requests mutated repository: %+v", repo.services)
	}
}

func TestServiceWithoutCredentialWorksWhenSealerNil(t *testing.T) {
	repo := &mockConfigRepo{services: []esb.Service{{
		ID: 1, SystemID: 1, ServiceID: "ORIGINAL", ServiceName: "Service",
		TargetURL: "https://api.example.com/v1", HTTPMethod: "POST", TimeoutMS: 10000,
		AuthType: AuthTypeBearer, AuthCredential: "v1-existing-ciphertext",
	}}}
	h := newServiceErrorHandler(repo, nil)

	created := httptest.NewRecorder()
	h.ServeHTTP(created, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/services",
		strings.NewReader(servicePayload(`"auth_type":"none"`)))))
	if created.Code != http.StatusCreated {
		t.Fatalf("POST status=%d, want 201; body=%s", created.Code, created.Body.String())
	}
	createdBody := decodeServiceResponse(t, created.Body.String())
	if createdBody["auth_credential_set"] != false {
		t.Fatalf("POST unexpected credential state: %+v", createdBody)
	}

	updated := httptest.NewRecorder()
	h.ServeHTTP(updated, withAdminToken(httptest.NewRequest(http.MethodPut, "/api/services/1",
		strings.NewReader(servicePayload(`"service_id":"UPDATED","auth_type":"bearer"`)))))
	if updated.Code != http.StatusOK {
		t.Fatalf("PUT status=%d, want 200; body=%s", updated.Code, updated.Body.String())
	}
	if len(repo.services) != 2 || repo.services[0].AuthCredential != "v1-existing-ciphertext" {
		t.Fatalf("existing credential not preserved: %+v", repo.services)
	}
}

func TestServiceInvalidFieldsReturn400(t *testing.T) {
	repo := &mockConfigRepo{services: []esb.Service{{
		ID: 1, SystemID: 1, ServiceID: "ORIGINAL", ServiceName: "Service",
		TargetURL: "https://api.example.com/v1", HTTPMethod: "POST", TimeoutMS: 10000,
	}}}
	credential := `"auth_type":"bearer","auth_credential":"` + testCredentialPlaintext + `"`
	for _, tc := range []struct {
		name   string
		sealer *secretbox.Box
		extra  string
	}{
		{"timeout zero with sealer", newTestSealer(t), `"timeout_ms":0,` + credential},
		{"unsafe URL with sealer", newTestSealer(t), `"target_url":"http://127.0.0.1/hook",` + credential},
		{"timeout zero without sealer", nil, `"timeout_ms":0,` + credential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newServiceErrorHandler(repo, tc.sealer)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/services",
				strings.NewReader(servicePayload(tc.extra)))))
			assertErrorResponse(t, rec, http.StatusBadRequest, "INVALID_PARAM", "invalid service",
				[]string{testCredentialPlaintext, testActionableHint})
		})
	}
}

func TestServiceCredentialEncryptionSuccessDoesNotEchoPlaintext(t *testing.T) {
	sealer := newTestSealer(t)
	repo := &mockConfigRepo{services: []esb.Service{{
		ID: 1, SystemID: 1, ServiceID: "ORIGINAL", ServiceName: "Service",
		TargetURL: "https://api.example.com/v1", HTTPMethod: "POST", TimeoutMS: 10000,
	}}}
	h := newServiceErrorHandler(repo, sealer)
	body := servicePayload(`"auth_type":"bearer","auth_credential":"` + testCredentialPlaintext + `"`)

	created := httptest.NewRecorder()
	h.ServeHTTP(created, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/services", strings.NewReader(body))))
	if created.Code != http.StatusCreated {
		t.Fatalf("POST status=%d, want 201; body=%s", created.Code, created.Body.String())
	}
	createdBody := decodeServiceResponse(t, created.Body.String())
	if createdBody["auth_credential_set"] != true || createdBody["auth_credential_mask"] != "********" {
		t.Fatalf("POST credential view=%+v", createdBody)
	}

	updated := httptest.NewRecorder()
	h.ServeHTTP(updated, withAdminToken(httptest.NewRequest(http.MethodPut, "/api/services/1", strings.NewReader(body))))
	if updated.Code != http.StatusOK {
		t.Fatalf("PUT status=%d, want 200; body=%s", updated.Code, updated.Body.String())
	}
	updatedBody := decodeServiceResponse(t, updated.Body.String())
	if updatedBody["auth_credential_set"] != true || updatedBody["auth_credential_mask"] != "********" {
		t.Fatalf("PUT credential view=%+v", updatedBody)
	}

	for name, rec := range map[string]*httptest.ResponseRecorder{"POST": created, "PUT": updated} {
		for _, leaked := range []string{testCredentialPlaintext, "v2:", "v1-"} {
			if strings.Contains(rec.Body.String(), leaked) {
				t.Errorf("%s response leaked %q: %s", name, leaked, rec.Body.String())
			}
		}
	}
	for _, svc := range repo.services {
		if svc.ID == 1 {
			opened, err := sealer.Open(svc.AuthCredential)
			if err != nil || opened != testCredentialPlaintext {
				t.Fatalf("stored credential round-trip failed: opened=%q err=%v", opened, err)
			}
			if svc.AuthCredential == testCredentialPlaintext {
				t.Fatal("plaintext credential stored")
			}
		}
	}
}
