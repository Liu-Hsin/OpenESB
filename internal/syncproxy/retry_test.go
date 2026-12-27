package syncproxy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestRetryReplaysAndLinksNewAttempt(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("redacted secret should not be replayed: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Custom") != "keep" {
			t.Errorf("ordinary header was not replayed: %q", r.Header.Get("X-Custom"))
		}
		if r.Header.Get("X-ESB-Request-Id") == "original" {
			t.Error("retry should use a new request ID")
		}
		if r.URL.Query().Get("repeated") != "one" || r.URL.Query()["repeated"][1] != "two" {
			t.Errorf("query not restored: %s", r.URL.RawQuery)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"value":1}` {
			t.Errorf("replayed body=%q", body)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL,
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
		}, audit)
	old := &esb.CallLog{
		RequestID: "original", SystemCode: "A", ServiceID: "SVC", SrcPath: "/Esb/Service/A",
		TargetURL: upstream.URL, HTTPMethod: http.MethodPost,
		ReqHeaders: map[string]string{"X-Custom": "keep", "Content-Type": "application/json"},
		ReqParams:  map[string][]string{"repeated": {"one", "two"}},
		ReqBody:    `{"value":1}`, AttemptNo: 1,
	}
	retried, err := handler.Retry(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if retried.RequestID == "" || retried.RequestID == old.RequestID ||
		len(retried.RequestID) != 36 || retried.RequestID[14] != '7' {
		t.Fatalf("retry request ID is not UUIDv7: %q", retried.RequestID)
	}
	if retried.RetryOfRequestID != old.RequestID || retried.AttemptNo != 2 ||
		retried.ESBStatus != "OK" || retried.ID != 1 {
		t.Fatalf("unexpected retry record: %+v", retried)
	}
	logs := audit.snapshot()
	if len(logs) != 1 || logs[0].RetryOfRequestID != old.RequestID {
		t.Fatalf("retry was not audited: %+v", logs)
	}
	if strings.Contains(retried.RequestID, "original") {
		t.Fatal("retry ID reused old request ID")
	}
}

func TestRetryIgnoresSubmittedTargetURL(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	forgedHits := 0
	forged := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forgedHits++
		_, _ = io.WriteString(w, "forged")
	}))
	defer forged.Close()

	audit := &testAuditRepo{}
	handler := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		&testConfigRepo{
			system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
			service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL,
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
		}, audit)
	old := &esb.CallLog{
		RequestID: "original", SystemCode: "A", ServiceID: "SVC", SrcPath: "/Esb/Service/A",
		TargetURL: forged.URL, HTTPMethod: http.MethodPost,
		ReqHeaders: map[string]string{"Content-Type": "application/json"},
		ReqParams:  map[string][]string{},
		ReqBody:    `{"value":1}`, AttemptNo: 1,
	}
	retried, err := handler.Retry(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if forgedHits != 0 {
		t.Fatalf("retry sent %d request(s) to the submitted target_url", forgedHits)
	}
	if upstreamHits != 1 {
		t.Fatalf("configured target received %d request(s), want 1", upstreamHits)
	}
	if retried.TargetURL != upstream.URL {
		t.Fatalf("audited target_url = %q, want configured %q", retried.TargetURL, upstream.URL)
	}
}

func newRetryTestHandler(cfg HandlerConfig, upstreamURL string, audit *testAuditRepo) *Handler {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	if cfg.AuditMaskFields == nil {
		cfg.AuditMaskFields = parseAuditMaskFields(defaultAuditMaskFieldsCSV)
	}
	return NewHandler(cfg, &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Description: "A system", Enabled: true},
		service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstreamURL,
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
	}, audit)
}

func retryCandidate() *esb.CallLog {
	return &esb.CallLog{
		RequestID: "old-req", SystemCode: "A", ServiceID: "SVC", SrcPath: "/Esb/Service/A",
		HTTPMethod: http.MethodPost, ReqHeaders: map[string]string{"Content-Type": "application/json"},
		ReqParams: map[string][]string{}, ReqBody: `{"value":1}`, AttemptNo: 1,
	}
}

func TestRetryRefusesMaskedRecords(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	cases := []struct {
		name   string
		mutate func(*esb.CallLog)
	}{
		{"masked header", func(c *esb.CallLog) {
			c.ReqHeaders = map[string]string{"Authorization": "***", "Content-Type": "application/json"}
		}},
		{"masked query param", func(c *esb.CallLog) {
			c.ReqParams = map[string][]string{"token": {"***"}}
		}},
		{"masked json body field", func(c *esb.CallLog) {
			c.ReqBody = `{"password":"***"}`
		}},
		{"masked nested json body field", func(c *esb.CallLog) {
			c.ReqBody = `{"user":{"access_token":"***"},"items":[{"id_card":"***"}]}`
		}},
		{"masked base64 json body field", func(c *esb.CallLog) {
			raw := []byte(`{"api_key":"***"}`)
			c.ReqBody = "base64:" + base64Encode(raw)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			audit := &testAuditRepo{}
			handler := newRetryTestHandler(HandlerConfig{}, upstream.URL, audit)
			old := retryCandidate()
			tc.mutate(old)
			call, err := handler.Retry(context.Background(), old)
			if !errors.Is(err, ErrMaskedRecordRetryRefused) {
				t.Fatalf("err=%v, want ErrMaskedRecordRetryRefused", err)
			}
			if call != nil {
				t.Fatalf("refused retry returned call: %+v", call)
			}
			if upstreamHits != 0 {
				t.Fatalf("upstream received %d request(s) for a masked record", upstreamHits)
			}
			if logs := audit.snapshot(); len(logs) != 0 {
				t.Fatalf("masked retry was audited: %+v", logs)
			}
		})
	}

	t.Run("unmatched literal stars are allowed", func(t *testing.T) {
		audit := &testAuditRepo{}
		handler := newRetryTestHandler(HandlerConfig{}, upstream.URL, audit)
		old := retryCandidate()
		old.ReqBody = `{"note":"***"}`
		if _, err := handler.Retry(context.Background(), old); err != nil {
			t.Fatalf("unexpected refusal for unmatched field: %v", err)
		}
		if upstreamHits != 1 {
			t.Fatalf("upstream hits=%d, want 1", upstreamHits)
		}
	})
}

func TestRetryMasksAuditBodiesAndParams(t *testing.T) {
	var gotBody, gotToken string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		gotToken = r.URL.Query().Get("token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token":"resp-secret","ok":true}`)
	}))
	defer upstream.Close()

	audit := &testAuditRepo{}
	handler := newRetryTestHandler(HandlerConfig{}, upstream.URL, audit)
	old := retryCandidate()
	old.ReqParams = map[string][]string{"token": {"query-secret"}, "page": {"2"}}
	old.ReqBody = `{"password":"body-secret","note":"hi"}`
	retried, err := handler.Retry(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, "body-secret") || gotToken != "query-secret" {
		t.Fatalf("upstream did not receive original request: body=%q token=%q", gotBody, gotToken)
	}
	var gotReq map[string]any
	if err := json.Unmarshal([]byte(retried.ReqBody), &gotReq); err != nil {
		t.Fatalf("retried audit req body=%q: %v", retried.ReqBody, err)
	}
	if gotReq["password"] != "***" || gotReq["note"] != "hi" {
		t.Fatalf("retried audit req body not masked: %v", gotReq)
	}
	var gotResp map[string]any
	if err := json.Unmarshal([]byte(retried.RespBody), &gotResp); err != nil {
		t.Fatalf("retried audit resp body=%q: %v", retried.RespBody, err)
	}
	if gotResp["token"] != "***" || gotResp["ok"] != true {
		t.Fatalf("retried audit resp body not masked: %v", gotResp)
	}
	if values := retried.ReqParams["token"]; len(values) != 1 || values[0] != "***" {
		t.Fatalf("retried audit params not masked: %v", retried.ReqParams)
	}
	if values := retried.ReqParams["page"]; len(values) != 1 || values[0] != "2" {
		t.Fatalf("non-sensitive param changed: %v", retried.ReqParams)
	}
	logs := audit.snapshot()
	if len(logs) != 1 || logs[0].ReqBody != retried.ReqBody || logs[0].RespBody != retried.RespBody {
		t.Fatalf("stored audit record not masked: %+v", logs)
	}
	if strings.Contains(logs[0].RespBody, "resp-secret") || strings.Contains(logs[0].ReqBody, "body-secret") {
		t.Fatalf("secret leaked into audit record: %+v", logs[0])
	}
}

func base64Encode(raw []byte) string {
	return base64.StdEncoding.EncodeToString(raw)
}

func TestRetryRateLimited(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	audit := &testAuditRepo{}
	handler := newRetryTestHandler(HandlerConfig{GlobalQPS: 1}, upstream.URL, audit)
	if _, err := handler.Retry(context.Background(), retryCandidate()); err != nil {
		t.Fatalf("first retry should pass: %v", err)
	}
	_, err := handler.Retry(context.Background(), retryCandidate())
	if err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("second retry err=%v, want rate limit error", err)
	}
	if upstreamHits != 1 {
		t.Fatalf("upstream hits=%d, want 1", upstreamHits)
	}
}

func TestRetryCircuitBreaker(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()
	cfg := HandlerConfig{
		CircuitEnabled:    true,
		CircuitWindow:     10 * time.Second,
		CircuitErrorRate:  0.5,
		CircuitMinSamples: 1,
		CircuitCooldown:   time.Minute,
		CircuitProbes:     1,
	}
	audit := &testAuditRepo{}
	handler := newRetryTestHandler(cfg, upstream.URL, audit)
	if _, err := handler.Retry(context.Background(), retryCandidate()); err == nil {
		t.Fatal("first retry against 500 should fail")
	}
	_, err := handler.Retry(context.Background(), retryCandidate())
	if err == nil || !strings.Contains(err.Error(), "circuit open") {
		t.Fatalf("second retry err=%v, want circuit open", err)
	}
	if upstreamHits != 1 {
		t.Fatalf("upstream hits=%d, want 1", upstreamHits)
	}
}

func TestRetryCircuitCountsSub500AsSuccess(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()
	cfg := HandlerConfig{
		CircuitEnabled:    true,
		CircuitWindow:     10 * time.Second,
		CircuitErrorRate:  0.5,
		CircuitMinSamples: 1,
		CircuitCooldown:   time.Minute,
		CircuitProbes:     1,
	}
	handler := newRetryTestHandler(cfg, upstream.URL, &testAuditRepo{})
	for i := 0; i < 2; i++ {
		if _, err := handler.Retry(context.Background(), retryCandidate()); err == nil {
			t.Fatalf("attempt %d: 404 should surface as error", i)
		}
	}
	if upstreamHits != 2 {
		t.Fatalf("upstream hits=%d, want 2 (404 must not open breaker)", upstreamHits)
	}
}

func TestRetryAttemptCap(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	handler := newRetryTestHandler(HandlerConfig{}, upstream.URL, &testAuditRepo{})
	old := retryCandidate()
	old.AttemptNo = maxRetryAttempts
	_, err := handler.Retry(context.Background(), old)
	if err == nil || !strings.Contains(err.Error(), "attempt") {
		t.Fatalf("err=%v, want attempt limit error", err)
	}
	if upstreamHits != 0 {
		t.Fatalf("upstream hits=%d, want 0", upstreamHits)
	}
	old.AttemptNo = maxRetryAttempts - 1
	if _, err := handler.Retry(context.Background(), old); err != nil {
		t.Fatalf("attempt below cap should be allowed: %v", err)
	}
}
