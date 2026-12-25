package syncproxy

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestRetryReplaysAndLinksNewAttempt(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("redacted secret should not be replayed: %q", r.Header.Get("Authorization"))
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
			system: esb.System{ID: 11, SystemCode: "A", SystemName: "A-SYSTEM", Enabled: true},
			service: esb.Service{ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL,
				HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true},
		}, audit)
	old := &esb.CallLog{
		RequestID: "original", SystemName: "A-SYSTEM", ServiceID: "SVC", SrcPath: "/Esb/Service/A",
		TargetURL: upstream.URL, HTTPMethod: http.MethodPost,
		ReqHeaders: map[string]string{"Authorization": "***", "Content-Type": "application/json"},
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
