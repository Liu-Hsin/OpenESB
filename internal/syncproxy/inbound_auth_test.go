package syncproxy

import (
	"crypto/sha256"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

const testDataAuthSecret = "integration-hmac-secret"

func newDataAuthTestHandler(target string, audit *testAuditRepo, auth DataAuthConfig) *Handler {
	return NewHandler(HandlerConfig{
		Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
		DataAuth: &auth,
	}, &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
		service: esb.Service{
			ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: target,
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
		},
	}, audit)
}

func signTestRequest(t *testing.T, req *http.Request, secret, systemCode, serviceID, timestamp string, body []byte) {
	t.Helper()
	requestID := strings.TrimSpace(req.Header.Get("X-ESB-Request-Id"))
	req.Header.Set(inboundTimestampHeader, timestamp)
	req.Header.Set(inboundSignatureHeader, signInboundRequest(secret, req.Method, requestID, systemCode, serviceID,
		timestamp, req.URL.Path, req.URL.Query().Encode(), body))
}

func rejectedWith401(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "ESB_40101") {
		t.Fatalf("want 401 / ESB_40101, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestInboundAuthValidSignatureAndAudit(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"hello":"world"}` {
			t.Errorf("upstream body=%q", body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"created":true}`)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := newDataAuthTestHandler(upstream.URL+"/resource", audit,
		DataAuthConfig{Secret: testDataAuthSecret, Required: true})
	req := requestFor(upstream.URL)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signTestRequest(t, req, testDataAuthSecret, "A", "SVC", timestamp, []byte(`{"hello":"world"}`))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"created":true}` {
		t.Fatalf("valid signature rejected: %d %s", rec.Code, rec.Body.String())
	}
	logs := audit.snapshot()
	if len(logs) != 1 || logs[0].ESBStatus != "OK" {
		t.Fatalf("expected one OK audit log, got %+v", logs)
	}
}

func TestInboundAuthFailuresAuditAndMetric(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called on failed inbound authentication")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	now := time.Now()
	validTimestamp := strconv.FormatInt(now.Unix(), 10)
	body := []byte(`{"hello":"world"}`)
	cases := []struct {
		name   string
		secret string
		mutate func(*http.Request)
	}{
		{
			name:   "missing signature headers",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				req.Header.Del(inboundTimestampHeader)
				req.Header.Del(inboundSignatureHeader)
			},
		},
		{
			name:   "wrong signature",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				req.Header.Set(inboundSignatureHeader, signInboundRequest("other-secret", req.Method, "req-1", "A", "SVC",
					validTimestamp, req.URL.Path, req.URL.Query().Encode(), body))
			},
		},
		{
			name:   "method tampering",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				req.Method = http.MethodGet
			},
		},
		{
			name:   "query tampering",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				req.URL.RawQuery = req.URL.RawQuery + "&injected=1"
			},
		},
		{
			name:   "expired timestamp",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				expired := strconv.FormatInt(now.Add(-301*time.Second).Unix(), 10)
				signTestRequest(t, req, testDataAuthSecret, "A", "SVC", expired, body)
			},
		},
		{
			name:   "future timestamp outside window",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				future := strconv.FormatInt(now.Add(301*time.Second).Unix(), 10)
				signTestRequest(t, req, testDataAuthSecret, "A", "SVC", future, body)
			},
		},
		{
			name:   "cross-system signature replay",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				signTestRequest(t, req, testDataAuthSecret, "B", "SVC", validTimestamp, body)
			},
		},
		{
			name:   "request body tampering",
			secret: testDataAuthSecret,
			mutate: func(req *http.Request) {
				signTestRequest(t, req, testDataAuthSecret, "A", "SVC", validTimestamp, []byte(`{"hello":"tampered"}`))
				req.Body = io.NopCloser(strings.NewReader(`{"hello":"world"}`))
			},
		},
		{
			name:   "required without configured secret fails closed",
			secret: "",
			mutate: func(req *http.Request) {
				req.Header.Set(inboundTimestampHeader, validTimestamp)
				req.Header.Set(inboundSignatureHeader, "sha256="+strings.Repeat("0", 64))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			audit := &testAuditRepo{}
			handler := newDataAuthTestHandler(upstream.URL, audit,
				DataAuthConfig{Secret: tc.secret, Required: true, Now: func() time.Time { return now }})
			req := requestFor(upstream.URL)
			signTestRequest(t, req, testDataAuthSecret, "A", "SVC", validTimestamp, body)
			tc.mutate(req)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			rejectedWith401(t, rec)
			logs := audit.snapshot()
			if len(logs) != 1 || logs[0].ESBStatus != "REJECTED" ||
				!strings.Contains(logs[0].ErrorMsg, "inbound authentication failed") {
				t.Fatalf("expected REJECTED audit with reason, got %+v", logs)
			}
		})
	}
	metrics := httptest.NewRecorder()
	if err := WritePrometheus(metrics); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(metrics.Body.String(), `esb_reject_total{code="ESB_40101"}`) {
		t.Fatalf("ESB_40101 not counted in esb_reject_total: %s", metrics.Body.String())
	}
}

func TestInboundAuthDisabledBypassesCheck(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := newDataAuthTestHandler(upstream.URL, audit, DataAuthConfig{})
	req := requestFor(upstream.URL)
	if req.Header.Get(inboundSignatureHeader) != "" {
		t.Fatal("test request unexpectedly carried a signature")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("disabled inbound auth changed behavior: %d %s", rec.Code, rec.Body.String())
	}
	if len(audit.snapshot()) != 1 || audit.snapshot()[0].ESBStatus != "OK" {
		t.Fatal("expected one OK audit log")
	}
}

func TestInboundSignatureBindsMethodPathAndCanonicalQuery(t *testing.T) {
	now := time.Now()
	timestamp := strconv.FormatInt(now.Unix(), 10)
	body := []byte(`{"hello":"world"}`)
	cfg := DataAuthConfig{Secret: testDataAuthSecret, Required: true, Now: func() time.Time { return now }}
	sign := func(method, path, query string) http.Header {
		header := make(http.Header)
		header.Set(inboundTimestampHeader, timestamp)
		header.Set(inboundSignatureHeader, signInboundRequest(testDataAuthSecret,
			method, "req-1", "A", "SVC", timestamp, path, query, body))
		return header
	}

	matching := sign("POST", "/Esb/Service/A", "x=1&x=2")
	if err := authenticateInbound(matching, "POST", "req-1", "A", "SVC",
		"/Esb/Service/A", "x=1&x=2", body, cfg); err != nil {
		t.Fatalf("matching request rejected: %v", err)
	}
	for _, tc := range []struct {
		name            string
		method, path, q string
	}{
		{"method", "GET", "/Esb/Service/A", "x=1&x=2"},
		{"path", "POST", "/Esb/Service/A/other", "x=1&x=2"},
		{"query", "POST", "/Esb/Service/A", "x=1&x=2&injected=1"},
	} {
		if err := authenticateInbound(matching, tc.method, "req-1", "A", "SVC",
			tc.path, tc.q, body, cfg); err == nil {
			t.Errorf("%s tampering accepted", tc.name)
		}
	}

}

func TestInboundAuthKeyDerivationAndEnv(t *testing.T) {
	keyA := deriveDataAuthKey(testDataAuthSecret, "A")
	keyB := deriveDataAuthKey(testDataAuthSecret, "B")
	if string(keyA) == string(keyB) || len(keyA) != sha256.Size {
		t.Fatal("per-system keys must differ and be SHA-256 sized")
	}

	t.Setenv("ESB_DATA_AUTH_SECRET", "  env-secret  ")
	t.Setenv("ESB_DATA_AUTH_REQUIRED", "true")
	cfg := DataAuthConfigFromEnv().withDefaults()
	if cfg.Secret != "env-secret" || !cfg.Required || cfg.ClockSkew != 300*time.Second {
		t.Fatalf("unexpected env config: %+v", cfg)
	}

	t.Setenv("ESB_DATA_AUTH_REQUIRED", "false")
	if DataAuthConfigFromEnv().Required {
		t.Fatal("required should default to false")
	}
}

func TestDataAuthConfigFromEnvInfersRequiredFromSecret(t *testing.T) {
	cases := []struct {
		name          string
		secret        string
		requiredEnv   string
		requiredIsSet bool
		wantRequired  bool
	}{
		{"secret without required flag requires auth", "s3cret", "", false, true},
		{"secret with empty required flag requires auth", "s3cret", "", true, true},
		{"explicit true requires auth", "s3cret", "true", true, true},
		{"explicit false disables even with secret", "s3cret", "false", true, false},
		{"no secret and unset flag stays disabled", "", "", false, false},
		{"no secret and empty flag stays disabled", "", "", true, false},
		{"no secret and explicit true fails closed", "", "true", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ESB_DATA_AUTH_SECRET", tc.secret)
			if tc.requiredIsSet {
				t.Setenv("ESB_DATA_AUTH_REQUIRED", tc.requiredEnv)
			} else {
				previous, had := os.LookupEnv("ESB_DATA_AUTH_REQUIRED")
				if err := os.Unsetenv("ESB_DATA_AUTH_REQUIRED"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if had {
						_ = os.Setenv("ESB_DATA_AUTH_REQUIRED", previous)
					} else {
						_ = os.Unsetenv("ESB_DATA_AUTH_REQUIRED")
					}
				})
			}
			if got := DataAuthConfigFromEnv().Required; got != tc.wantRequired {
				t.Fatalf("Required = %v, want %v (secret=%q required=%q set=%v)",
					got, tc.wantRequired, tc.secret, tc.requiredEnv, tc.requiredIsSet)
			}
		})
	}
}
