package syncproxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestAuditHeadersMasksExtendedSensitiveHeaders(t *testing.T) {
	headers := http.Header{
		"Authorization":       {"Bearer abc"},
		"Cookie":              {"sid=1"},
		"X-Api-Key":           {"key"},
		"Set-Cookie":          {"sid=2"},
		"Proxy-Authorization": {"Basic abc"},
		"X-Csrf-Token":        {"csrf"},
		"X-Auth-Token":        {"auth"},
		"X-Trace-Id":          {"trace-1"},
	}
	recorded := auditHeaders(headers, nil)
	for _, name := range []string{
		"Authorization", "Cookie", "X-Api-Key", "Set-Cookie",
		"Proxy-Authorization", "X-Csrf-Token", "X-Auth-Token",
	} {
		if recorded[name] != "***" {
			t.Errorf("header %s = %q, want ***", name, recorded[name])
		}
	}
	if recorded["X-Trace-Id"] != "trace-1" {
		t.Fatalf("non-sensitive header altered: %v", recorded)
	}
}

func TestMaskAuditBodyNestedJSON(t *testing.T) {
	body := []byte(`{
		"user": {"name": "alice", "password": "p1", "PASSWORD": 123},
		"items": [
			{"access_token": "tok", "api_key": "k", "public": 7},
			{"nested": {"card_no": "6222", "id_card": "110", "mobile": "138", "phone": "010"}}
		],
		"secret": {"inner": "hidden"},
		"keep": "visible"
	}`)
	fields := parseAuditMaskFields(defaultAuditMaskFieldsCSV)
	masked := maskAuditBody(body, fields, "application/json; charset=utf-8")
	var got map[string]any
	if err := json.Unmarshal(masked, &got); err != nil {
		t.Fatalf("masked output is not valid JSON: %v", err)
	}
	user := got["user"].(map[string]any)
	if user["name"] != "alice" || user["password"] != "***" || user["PASSWORD"] != "***" {
		t.Fatalf("nested user masking wrong: %v", user)
	}
	items := got["items"].([]any)
	first := items[0].(map[string]any)
	if first["access_token"] != "***" || first["api_key"] != "***" || first["public"] != float64(7) {
		t.Fatalf("array element masking wrong: %v", first)
	}
	nested := items[1].(map[string]any)["nested"].(map[string]any)
	for _, key := range []string{"card_no", "id_card", "mobile", "phone"} {
		if nested[key] != "***" {
			t.Errorf("nested key %s = %v, want ***", key, nested[key])
		}
	}
	if got["secret"] != "***" {
		t.Fatalf("object-valued sensitive field must be replaced entirely: %v", got["secret"])
	}
	if got["keep"] != "visible" {
		t.Fatalf("non-sensitive key altered: %v", got)
	}
}

func TestMaskAuditBodyNonJSONAndConfiguredFields(t *testing.T) {
	fields := parseAuditMaskFields(defaultAuditMaskFieldsCSV)
	for _, tc := range []struct {
		name        string
		body        string
		contentType string
	}{
		{"plain text", "password=abc", "text/plain"},
		{"binary", "base64:AAAA", ""},
		{"malformed json", `{"password":"abc"`, "application/json"},
		{"json under text/plain", `{"password":"abc"}`, "text/plain"},
		{"json without sensitive fields", `{"hello":"world"}`, "application/json"},
	} {
		input := []byte(tc.body)
		if got := maskAuditBody(input, fields, tc.contentType); string(got) != tc.body {
			t.Errorf("%s: body changed to %q", tc.name, got)
		}
	}

	custom := parseAuditMaskFields("customer_id, ssn")
	input := []byte(`{"customer_id":"C1","ssn":"123","password":"keep"}`)
	got := maskAuditBody(input, custom, "application/json")
	if string(got) != `{"customer_id":"***","password":"keep","ssn":"***"}` {
		t.Fatalf("custom fields = %s", got)
	}
	if string(maskAuditBody(input, nil, "application/json")) != string(input) {
		t.Fatal("empty mask field list must disable masking")
	}
}

func TestMaskFieldsFromEnvAndHandlerInjection(t *testing.T) {
	fields := auditMaskFieldsFromEnv()
	if len(fields) != 8 || fields[0] != "password" || fields[7] != "phone" {
		t.Fatalf("default env mask fields = %v", fields)
	}
	t.Setenv(auditMaskFieldsEnv, "ssn, secret_code")
	fields = auditMaskFieldsFromEnv()
	if len(fields) != 2 || fields[0] != "ssn" || fields[1] != "secret_code" {
		t.Fatalf("configured env mask fields = %v", fields)
	}
	t.Setenv(auditMaskFieldsEnv, "")
	if len(auditMaskFieldsFromEnv()) != 0 {
		t.Fatal("empty env value must disable field masking")
	}
}

func TestServeHTTPMasksAuditBodyAndHeadersButNotTraffic(t *testing.T) {
	requestBody := `{"user":"alice","password":"plain-secret"}`
	responseBody := `{"token":"resp-secret","status":"ok"}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != requestBody {
			t.Errorf("upstream received masked body: %q", body)
		}
		if r.Header.Get("X-Auth-Token") != "client-token" {
			t.Errorf("upstream auth token lost: %v", r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "sid=secret")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, responseBody)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{
		Logger:          slogDiscard(),
		AuditMaskFields: []string{"password", "token"},
	}, &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{
			ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL,
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
			// Credential headers only flow when explicitly allowed.
			PassThroughHeaders: []string{"X-Auth-Token"},
		},
	}, audit)

	req := requestFor(upstream.URL)
	req.Body = io.NopCloser(strings.NewReader(requestBody))
	req.Header.Set("X-Auth-Token", "client-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != responseBody {
		t.Fatalf("caller response altered: %d %s", rec.Code, rec.Body.String())
	}
	logs := audit.snapshot()
	if len(logs) != 1 {
		t.Fatalf("audit log count=%d", len(logs))
	}
	call := logs[0]
	if call.ReqBody != `{"password":"***","user":"alice"}` || call.RespBody != `{"status":"ok","token":"***"}` {
		t.Fatalf("body not masked in audit: req=%s resp=%s", call.ReqBody, call.RespBody)
	}
	if call.ReqHeaders["X-Auth-Token"] != "***" || call.RespHeaders["Set-Cookie"] != "***" {
		t.Fatalf("sensitive headers not masked: req=%v resp=%v", call.ReqHeaders, call.RespHeaders)
	}
}

func TestMaskAuditParamsMasksSensitiveQueryValues(t *testing.T) {
	fields := parseAuditMaskFields(defaultAuditMaskFieldsCSV)
	values := url.Values{
		"password":     {"p1"},
		"access_token": {"tok"},
		"name":         {"alice", "bob"},
	}
	masked := maskAuditParams(values, fields)
	if len(masked["password"]) != 1 || masked["password"][0] != "***" {
		t.Fatalf("password = %v, want ***", masked["password"])
	}
	if len(masked["access_token"]) != 1 || masked["access_token"][0] != "***" {
		t.Fatalf("access_token = %v, want ***", masked["access_token"])
	}
	if len(masked["name"]) != 2 || masked["name"][0] != "alice" || masked["name"][1] != "bob" {
		t.Fatalf("non-sensitive param altered: %v", masked["name"])
	}
	if values.Get("password") != "p1" || values["name"][0] != "alice" {
		t.Fatalf("input values mutated: %v", values)
	}
	masked["name"][0] = "changed"
	if values["name"][0] != "alice" {
		t.Fatal("masked params alias the input slices")
	}
	if got := maskAuditParams(url.Values{"PASSWORD": {"p2"}}, fields)["PASSWORD"]; len(got) != 1 || got[0] != "***" {
		t.Fatalf("uppercase key not masked: %v", got)
	}
	if got := maskAuditParams(url.Values{"password": {"p2"}}, nil)["password"]; len(got) != 1 || got[0] != "p2" {
		t.Fatalf("empty mask field list must disable masking: %v", got)
	}
}

func TestServeHTTPMasksAuditQueryParams(t *testing.T) {
	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{
		Logger:          slogDiscard(),
		AuditMaskFields: []string{"password", "token"},
	}, &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{
			ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: "http://127.0.0.1:1",
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
		},
	}, audit)

	request := httptest.NewRequest(http.MethodPost,
		"/Esb/Service/A?password=secret&access_token=tok&keep=1", strings.NewReader(`{}`))
	request.Header.Set("X-ESB-System-Name", "A")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	request.Header.Set("X-ESB-Request-Id", "req-mask-query")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	logs := audit.snapshot()
	if len(logs) != 1 {
		t.Fatalf("audit log count=%d", len(logs))
	}
	params := logs[0].ReqParams
	if len(params["password"]) != 1 || params["password"][0] != "***" {
		t.Fatalf("audited password param = %v, want ***", params["password"])
	}
	if len(params["access_token"]) != 1 || params["access_token"][0] != "***" {
		t.Fatalf("audited access_token param = %v, want ***", params["access_token"])
	}
	if len(params["keep"]) != 1 || params["keep"][0] != "1" {
		t.Fatalf("audited keep param = %v, want 1", params["keep"])
	}
}

func slogDiscard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestDefaultSensitiveHeadersMaskSignatureAndInternalTokens(t *testing.T) {
	for _, name := range []string{"X-ESB-Signature", "X-Internal-Token", "X-Admin-Token"} {
		if !headerNameAllowed(name, defaultSensitiveHeaders) {
			t.Errorf("%s missing from defaultSensitiveHeaders", name)
		}
	}
	headers := http.Header{}
	headers.Set("X-ESB-Signature", "sha256=deadbeef")
	headers.Set("X-Internal-Token", "internal-secret")
	headers.Set("X-Admin-Token", "admin-secret")
	recorded := auditHeaders(headers, nil)
	for _, name := range []string{"X-Esb-Signature", "X-Internal-Token", "X-Admin-Token"} {
		if recorded[name] != "***" {
			t.Errorf("audited %s = %q, want ***", name, recorded[name])
		}
	}
}

func TestServeHTTPMasksSignatureAndInternalTokensInAudit(t *testing.T) {
	audit := &testAuditRepo{}
	handler := newTestHandler("http://127.0.0.1:1", audit)
	req := requestFor("")
	req.Header.Set("X-ESB-Signature", "sha256=deadbeef")
	req.Header.Set("X-Internal-Token", "internal-secret")
	req.Header.Set("X-Admin-Token", "admin-secret")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	logs := audit.snapshot()
	if len(logs) != 1 {
		t.Fatalf("audit logs=%d, want 1", len(logs))
	}
	for _, name := range []string{"X-Esb-Signature", "X-Internal-Token", "X-Admin-Token"} {
		if logs[0].ReqHeaders[name] != "***" {
			t.Errorf("audited header %s = %q, want ***", name, logs[0].ReqHeaders[name])
		}
	}
}
