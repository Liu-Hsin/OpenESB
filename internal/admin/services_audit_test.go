package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServiceAuditRecordsTargetTransitionAndCredentialPassthrough(t *testing.T) {
	handler, repo := newAuditTestHandler(t)
	token := "test-admin-token-0123456789abcdef"

	mutate := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("X-Admin-Token", token)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	// The service references a system, so create it first.
	system := mutate(http.MethodPost, "/api/systems",
		`{"system_code":"AUDSYS","description":"","enabled":true}`)
	if system.Code != http.StatusCreated {
		t.Fatalf("create system status=%d body=%s", system.Code, system.Body.String())
	}

	// Create with a credential-bearing passthrough header.
	created := mutate(http.MethodPost, "/api/services",
		`{"system_id":1,"service_id":"AUDSVC","service_name":"Audit",`+
			`"target_url":"https://api.example.com/v1","http_method":"POST","timeout_ms":10000,`+
			`"enabled":true,"pass_through_headers":["Authorization"]}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create service status=%d body=%s", created.Code, created.Body.String())
	}

	// Reroute the service to a new target.
	updated := mutate(http.MethodPut, "/api/services/1",
		`{"system_id":1,"service_id":"AUDSVC","service_name":"Audit",`+
			`"target_url":"https://api.example.com/v2","http_method":"POST","timeout_ms":10000,`+
			`"enabled":true,"pass_through_headers":["Authorization"]}`)
	if updated.Code != http.StatusOK {
		t.Fatalf("update service status=%d body=%s", updated.Code, updated.Body.String())
	}

	// A cosmetic update keeps the target, so no transition is recorded.
	renamed := mutate(http.MethodPut, "/api/services/1",
		`{"system_id":1,"service_id":"AUDSVC","service_name":"Renamed",`+
			`"target_url":"https://api.example.com/v2","http_method":"POST","timeout_ms":10000,`+
			`"enabled":true,"pass_through_headers":["Authorization"]}`)
	if renamed.Code != http.StatusOK {
		t.Fatalf("rename service status=%d body=%s", renamed.Code, renamed.Body.String())
	}

	// A create without credential headers records the negative boolean.
	plain := mutate(http.MethodPost, "/api/services",
		`{"system_id":1,"service_id":"AUDPLAIN","service_name":"Plain",`+
			`"target_url":"https://api.example.com/v1","http_method":"POST","timeout_ms":10000,"enabled":true}`)
	if plain.Code != http.StatusCreated {
		t.Fatalf("plain create status=%d body=%s", plain.Code, plain.Body.String())
	}

	entries, err := repo.ListAdminAudit(context.Background(), 20)
	if err != nil {
		t.Fatalf("list admin audit: %v", err)
	}

	var createDetails, updateDetails []string
	for _, entry := range entries {
		switch entry.Action {
		case "service.create":
			createDetails = append(createDetails, entry.Detail)
		case "service.update":
			updateDetails = append(updateDetails, entry.Detail)
		}
	}
	if len(createDetails) != 2 || len(updateDetails) != 2 {
		t.Fatalf("audit entries incomplete: creates=%d updates=%d (%+v)", len(createDetails), len(updateDetails), entries)
	}

	// The reroute update records the old -> new transition exactly once; the
	// rename records the unchanged stored target without a transition.
	reroutes := 0
	for _, detail := range updateDetails {
		if strings.Contains(detail,
			"target_url=https://api.example.com/v1 -> https://api.example.com/v2") {
			reroutes++
		} else if !strings.Contains(detail, "target_url=https://api.example.com/v2") ||
			strings.Contains(detail, " -> ") {
			t.Fatalf("unexpected update audit detail = %s", detail)
		}
	}
	if reroutes != 1 {
		t.Fatalf("target transition audited %d times, want 1", reroutes)
	}

	// Creates record whether credential-bearing passthrough headers were
	// configured, as a boolean only.
	sawTrue, sawFalse := false, false
	for _, detail := range createDetails {
		if !strings.Contains(detail, "target_url=https://api.example.com/v1") {
			t.Fatalf("unexpected create audit detail = %s", detail)
		}
		switch {
		case strings.Contains(detail, "credential_passthrough=true"):
			sawTrue = true
		case strings.Contains(detail, "credential_passthrough=false"):
			sawFalse = true
		default:
			t.Fatalf("create audit detail missing credential_passthrough: %s", detail)
		}
	}
	if !sawTrue || !sawFalse {
		t.Fatalf("credential_passthrough booleans incomplete: true=%t false=%t", sawTrue, sawFalse)
	}
}
