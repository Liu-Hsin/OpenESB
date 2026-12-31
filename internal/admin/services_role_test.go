package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

// seededServiceRepo returns a configuration repository holding one existing
// service whose routing target and credential state are known.
func seededServiceRepo() *mockConfigRepo {
	return &mockConfigRepo{services: []esb.Service{{
		ID: 1, SystemID: 1, ServiceID: "ORIGINAL", ServiceName: "Original",
		TargetURL: "https://api.example.com/v1", HTTPMethod: "POST", TimeoutMS: 10000,
	}}}
}

// serviceRoleHandler builds a handler with one account of the given role and
// returns the handler plus that account's session token.
func serviceRoleHandler(t *testing.T, role esb.Role, repo esb.ConfigRepo) (http.Handler, string) {
	t.Helper()
	accounts := newMemoryAccountRepo()
	accounts.seedAccount(t, "tester", "secret-pw", role, true)
	handler := NewHandlerWithAccounts(AdminConfig{StrictSSRF: true}, repo, &mockAuditRepo{}, accounts, &mockRetryer{})
	return handler, login(t, handler, "tester", "secret-pw")
}

func serviceRoleRequest(t *testing.T, handler http.Handler, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func serviceUpdateBody(target, extra string) string {
	body := `{"system_id":1,"service_id":"ORIGINAL","service_name":"Renamed",` +
		`"target_url":"` + target + `","http_method":"POST","timeout_ms":10000,"enabled":true`
	if extra != "" {
		return body + "," + extra + `}`
	}
	return body + `}`
}

func TestOperatorCannotChangeServiceTarget(t *testing.T) {
	repo := seededServiceRepo()
	handler, token := serviceRoleHandler(t, esb.RoleOperator, repo)

	response := serviceRoleRequest(t, handler, token, http.MethodPut, "/api/services/1",
		serviceUpdateBody("https://attacker.example.com/v1", ""))
	assertErrorCode(t, response, http.StatusForbidden, "ACCESS_DENIED")
	if !strings.Contains(response.Body.String(), sensitiveServiceChangeMessage) {
		t.Fatalf("rejection message missing: %s", response.Body.String())
	}
	if repo.services[0].TargetURL != "https://api.example.com/v1" {
		t.Fatalf("operator rerouted the service: %+v", repo.services[0])
	}
}

func TestOperatorMayRenameServiceWithoutTouchingTarget(t *testing.T) {
	repo := seededServiceRepo()
	handler, token := serviceRoleHandler(t, esb.RoleOperator, repo)

	response := serviceRoleRequest(t, handler, token, http.MethodPut, "/api/services/1",
		serviceUpdateBody("https://api.example.com/v1", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("cosmetic update status=%d body=%s", response.Code, response.Body.String())
	}
	if repo.services[0].ServiceName != "Renamed" {
		t.Fatalf("rename was not applied: %+v", repo.services[0])
	}
}

func TestOperatorCannotCreateService(t *testing.T) {
	repo := seededServiceRepo()
	handler, token := serviceRoleHandler(t, esb.RoleOperator, repo)

	body := `{"system_id":1,"service_id":"NEW","service_name":"New",` +
		`"target_url":"https://api.example.com/v1","http_method":"POST","timeout_ms":10000,"enabled":true}`
	response := serviceRoleRequest(t, handler, token, http.MethodPost, "/api/services", body)
	assertErrorCode(t, response, http.StatusForbidden, "ACCESS_DENIED")
	if len(repo.services) != 1 {
		t.Fatalf("operator created a service: %+v", repo.services)
	}
}

func TestOperatorCannotAddCredentialPassthroughHeader(t *testing.T) {
	repo := seededServiceRepo()
	handler, token := serviceRoleHandler(t, esb.RoleOperator, repo)

	response := serviceRoleRequest(t, handler, token, http.MethodPut, "/api/services/1",
		serviceUpdateBody("https://api.example.com/v1", `"pass_through_headers":["Authorization"]`))
	assertErrorCode(t, response, http.StatusForbidden, "ACCESS_DENIED")
	if len(repo.services[0].PassThroughHeaders) != 0 {
		t.Fatalf("operator added a credential passthrough header: %+v", repo.services[0])
	}
}

func TestOperatorMayResubmitExistingCredentialPassthroughHeader(t *testing.T) {
	repo := seededServiceRepo()
	repo.services[0].PassThroughHeaders = []string{"Authorization"}
	handler, token := serviceRoleHandler(t, esb.RoleOperator, repo)

	// Resubmitting the already stored header changes nothing new, so the
	// operator update stays allowed. The credential value itself is never
	// part of the configuration payload.
	response := serviceRoleRequest(t, handler, token, http.MethodPut, "/api/services/1",
		serviceUpdateBody("https://api.example.com/v1", `"pass_through_headers":["Authorization"]`))
	if response.Code != http.StatusOK {
		t.Fatalf("resubmit unchanged credential header status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAdminMayChangeServiceTargetAndCredentialHeaders(t *testing.T) {
	repo := seededServiceRepo()
	handler, token := serviceRoleHandler(t, esb.RoleAdmin, repo)

	response := serviceRoleRequest(t, handler, token, http.MethodPut, "/api/services/1",
		serviceUpdateBody("https://api.example.com/v2", `"pass_through_headers":["X-Api-Key"]`))
	if response.Code != http.StatusOK {
		t.Fatalf("admin update status=%d body=%s", response.Code, response.Body.String())
	}
	if repo.services[0].TargetURL != "https://api.example.com/v2" ||
		len(repo.services[0].PassThroughHeaders) != 1 {
		t.Fatalf("admin update was not applied: %+v", repo.services[0])
	}

	created := serviceRoleRequest(t, handler, token, http.MethodPost, "/api/services",
		`{"system_id":1,"service_id":"NEW","service_name":"New",`+
			`"target_url":"https://api.example.com/v1","http_method":"POST","timeout_ms":10000,`+
			`"enabled":true,"pass_through_headers":["Cookie"]}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("admin create status=%d body=%s", created.Code, created.Body.String())
	}
}

func TestStaticTokenMayChangeServiceTarget(t *testing.T) {
	repo := seededServiceRepo()
	handler := NewHandler(AdminConfig{APIToken: "test-shared", StrictSSRF: true},
		repo, &mockAuditRepo{}, &mockRetryer{})

	created := httptest.NewRecorder()
	handler.ServeHTTP(created, withAdminToken(httptest.NewRequest(http.MethodPost, "/api/services",
		strings.NewReader(`{"system_id":1,"service_id":"NEW","service_name":"New",`+
			`"target_url":"https://api.example.com/v1","http_method":"POST","timeout_ms":10000,"enabled":true}`))))
	if created.Code != http.StatusCreated {
		t.Fatalf("static token create status=%d body=%s", created.Code, created.Body.String())
	}

	updated := httptest.NewRecorder()
	handler.ServeHTTP(updated, withAdminToken(httptest.NewRequest(http.MethodPut, "/api/services/1",
		strings.NewReader(serviceUpdateBody("https://api.example.com/v2", "")))))
	if updated.Code != http.StatusOK {
		t.Fatalf("static token update status=%d body=%s", updated.Code, updated.Body.String())
	}
}

func TestIsCredentialHeaderIsCaseInsensitive(t *testing.T) {
	for _, name := range []string{
		"Authorization", "AUTHORIZATION", "authorization",
		"Cookie", "X-Api-Key", "x-AUTH-token", "X-CSRF-TOKEN", "Proxy-Authorization",
	} {
		if !isCredentialHeader(name) {
			t.Errorf("credential header %q not recognized", name)
		}
	}
	for _, name := range []string{"X-Request-Id", "Content-Type", "Accept", ""} {
		if isCredentialHeader(name) {
			t.Errorf("ordinary header %q misclassified", name)
		}
	}
}
