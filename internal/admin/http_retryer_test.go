package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/internal/syncproxy"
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
			RequestID: "retry-1", SystemCode: old.SystemCode, ServiceID: old.ServiceID,
			RetryOfRequestID: old.RequestID, AttemptNo: old.AttemptNo + 1, ESBStatus: "OK",
		})
	}))
	defer server.Close()

	retryer := NewHTTPRetryer(server.URL, "secret")
	created, err := retryer.Retry(context.Background(), &esb.CallLog{
		RequestID: "orig-1", SystemCode: "A", ServiceID: "SVC", AttemptNo: 1,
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

func TestHTTPRetryerErrorOmitsResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`proxy unavailable at http://internal-host:9000`))
	}))
	defer server.Close()
	_, err := NewHTTPRetryer(server.URL, "").Retry(context.Background(), &esb.CallLog{})
	if err == nil {
		t.Fatal("expected error on non-200 response")
	}
	if err.Error() != "proxy retry returned HTTP 502" {
		t.Fatalf("err=%q, want status-only message", err.Error())
	}
	if strings.Contains(err.Error(), "internal-host") || strings.Contains(err.Error(), "proxy unavailable") {
		t.Fatalf("error leaked response body: %q", err.Error())
	}
}

func TestHTTPRetryerMapsMaskedRefusal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"RETRY_NOT_ALLOWED","message":"secret body detail","request_id":"old-1"}`))
	}))
	defer server.Close()
	_, err := NewHTTPRetryer(server.URL, "").Retry(context.Background(), &esb.CallLog{})
	if !errors.Is(err, syncproxy.ErrMaskedRecordRetryRefused) {
		t.Fatalf("err=%v, want ErrMaskedRecordRetryRefused", err)
	}
	if strings.Contains(err.Error(), "secret body detail") {
		t.Fatalf("error leaked response body: %q", err.Error())
	}
}

func TestHTTPRetryerDoesNotFollowRedirects(t *testing.T) {
	targetHits := 0
	var targetToken string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		targetToken = r.Header.Get("X-Internal-Token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer target.Close()

	redirectHits := 0
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHits++
		http.Redirect(w, r, target.URL+"/internal/retry", http.StatusFound)
	}))
	defer redirector.Close()

	retryer := NewHTTPRetryer(redirector.URL, "secret")
	_, err := retryer.Retry(context.Background(), &esb.CallLog{RequestID: "orig-1"})
	if err == nil {
		t.Fatal("expected redirect response to surface as an error")
	}
	if !strings.Contains(err.Error(), "302") {
		t.Fatalf("err=%v, want 302 status", err)
	}
	if redirectHits != 1 {
		t.Fatalf("redirector hits=%d, want 1", redirectHits)
	}
	if targetHits != 0 || targetToken != "" {
		t.Fatalf("redirect was followed: hits=%d token=%q", targetHits, targetToken)
	}
}
