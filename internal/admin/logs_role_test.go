package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func richCallLog() esb.CallLog {
	return esb.CallLog{
		ID: 7, RequestID: "req-7", SystemCode: "A", ServiceID: "SVC",
		SrcPath: "/Esb/Service/A", TargetURL: "http://127.0.0.1:9000/svc",
		HTTPMethod:  http.MethodPost,
		ReqHeaders:  map[string]string{"Authorization": "***"},
		ReqParams:   map[string][]string{"q": {"1"}},
		ReqBody:     `{"password":"***"}`,
		RespHeaders: map[string]string{"Set-Cookie": "***"},
		RespStatus:  200, RespBody: `{"token":"***"}`,
		ESBStatus: "OK", DurationMS: 12, CreatedAt: 1700000000000,
	}
}

func requestLogsWithToken(path, headerName, token string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(headerName, token)
	return req
}

func assertLogHasFullPayload(t *testing.T, payload map[string]any) {
	t.Helper()
	for _, field := range []string{
		"request_id", "esb_status", "resp_status", "duration_ms", "created_at",
		"req_body", "resp_body", "req_headers_json", "resp_headers_json", "req_params_json",
	} {
		if _, ok := payload[field]; !ok {
			t.Errorf("full payload missing field %s: %v", field, payload)
		}
	}
}

func assertLogIsMetadataOnly(t *testing.T, payload map[string]any) {
	t.Helper()
	allowed := make(map[string]bool, len(viewerAllowedLogFields))
	for _, field := range viewerAllowedLogFields {
		allowed[field] = true
		if _, ok := payload[field]; !ok {
			t.Errorf("viewer metadata missing field %s: %v", field, payload)
		}
	}
	for field := range payload {
		if !allowed[field] {
			t.Errorf("viewer payload leaked field %s: %v", field, payload)
		}
	}
	for _, field := range []string{
		"target_url", "src_path", "error_msg", "req_body", "resp_body",
		"req_headers", "resp_headers", "req_params",
		"req_headers_json", "resp_headers_json", "req_params_json",
	} {
		if _, ok := payload[field]; ok {
			t.Errorf("viewer payload leaked field %s: %v", field, payload)
		}
	}
}

func TestViewerLogPayloadIgnoresTopologyAndErrors(t *testing.T) {
	call := richCallLog()
	call.ErrorMsg = "dial tcp 10.0.0.5:9000: connection refused"
	call.RetryOfRequestID = "req-origin"
	call.AttemptNo = 2
	payload := viewerLogPayload(call)
	assertLogIsMetadataOnly(t, payload)
	if payload["retry_of_request_id"] != "req-origin" || payload["attempt_no"] != float64(2) {
		t.Fatalf("viewer payload lost whitelisted metadata: %v", payload)
	}
	for _, secret := range []string{"10.0.0.5", "127.0.0.1", "/svc", "/Esb/Service/A", "connection refused"} {
		for key, value := range payload {
			if strings.Contains(toString(value), secret) {
				t.Errorf("viewer payload field %s leaked %q: %v", key, secret, value)
			}
		}
	}
}

func toString(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func TestLogsRoleTrimsPayloadForViewerOnly(t *testing.T) {
	repo := newMemoryAccountRepo()
	viewer := repo.seedAccount(t, "viewer-user", "pw", esb.RoleViewer, true)
	operator := repo.seedAccount(t, "operator-user", "pw", esb.RoleOperator, true)
	adminUser := repo.seedAccount(t, "admin-user", "pw", esb.RoleAdmin, true)
	_ = viewer
	_ = operator
	_ = adminUser

	audit := &mockAuditRepo{log: richCallLog()}
	handler := NewHandlerWithAccounts(
		AdminConfig{APIToken: "super-token", StrictSSRF: true},
		&mockConfigRepo{}, audit, repo, &mockRetryer{})

	viewerToken := login(t, handler, "viewer-user", "pw")
	operatorToken := login(t, handler, "operator-user", "pw")
	adminToken := login(t, handler, "admin-user", "pw")

	type caller struct {
		name   string
		header string
		token  string
		viewer bool
	}
	callers := []caller{
		{"viewer session", "Authorization", "Bearer " + viewerToken, true},
		{"operator session", "Authorization", "Bearer " + operatorToken, false},
		{"admin session", "Authorization", "Bearer " + adminToken, false},
		{"X-Admin-Token super admin", "X-Admin-Token", "super-token", false},
	}
	for _, c := range callers {
		for _, path := range []string{"/api/logs?page=1&page_size=20", "/api/logs/7"} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, requestLogsWithToken(path, c.header, c.token))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s GET %s = %d %s", c.name, path, rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			var logPayload map[string]any
			if strings.Contains(path, "?") {
				items := payload["items"].([]any)
				if len(items) != 1 {
					t.Fatalf("%s items=%v", c.name, items)
				}
				logPayload = items[0].(map[string]any)
			} else {
				logPayload = payload
			}
			if c.viewer {
				assertLogIsMetadataOnly(t, logPayload)
			} else {
				assertLogHasFullPayload(t, logPayload)
			}
		}
	}

	// An unauthenticated caller still cannot read logs.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous logs status=%d", rec.Code)
	}
}
