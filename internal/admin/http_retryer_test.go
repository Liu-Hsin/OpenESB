package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestHTTPRetryerSendsTokenAndDecodesResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/retry" || r.Header.Get("X-Internal-Token") != "secret" {
			t.Errorf("unexpected retry request: path=%s token=%q", r.URL.Path, r.Header.Get("X-Internal-Token"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var old esb.CallLog
		if err := json.NewDecoder(r.Body).Decode(&old); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(esb.CallLog{
			RequestID: "retry-1", SystemName: old.SystemName, ServiceID: old.ServiceID,
			RetryOfRequestID: old.RequestID, AttemptNo: old.AttemptNo + 1, ESBStatus: "OK",
		})
	}))
	defer server.Close()

	retryer := NewHTTPRetryer(server.URL, "secret")
	created, err := retryer.Retry(context.Background(), &esb.CallLog{
		RequestID: "orig-1", SystemName: "A", ServiceID: "SVC", AttemptNo: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.RequestID != "retry-1" || created.RetryOfRequestID != "orig-1" || created.AttemptNo != 2 {
		t.Fatalf("unexpected retry result: %+v", created)
	}
}

func TestHTTPRetryerRejectsProxyError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`proxy unavailable`))
	}))
	defer server.Close()
	if _, err := NewHTTPRetryer(server.URL, "").Retry(context.Background(), &esb.CallLog{}); err == nil {
		t.Fatal("expected error on non-200 response")
	}
}
