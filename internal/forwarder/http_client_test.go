package forwarder

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

func newTestHTTPForwarder(cfg ForwarderConfig) *httpForwarder {
	cfg = cfg.withDefaults()
	return &httpForwarder{hosts: newHostPool(cfg), cfg: cfg}
}

func TestHTTPForwarderSuccessAndHeaderFiltering(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		if got := r.Header.Get("X-Trace-Id"); got != "trace-1" {
			t.Errorf("trace header = %q, want trace-1", got)
		}
		if got := r.Header.Get("X-Message-Id"); got != "message-1" {
			t.Errorf("message header = %q, want message-1", got)
		}
		if got := r.Header.Get("X-Attempt"); got != "1" {
			t.Errorf("attempt header = %q, want 1", got)
		}
		if got := r.Header.Get("X-API-Key"); got != "" {
			t.Errorf("gateway API key was forwarded: %q", got)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	forwarder := newTestHTTPForwarder(ForwarderConfig{HostQPS: 1000})
	result := forwarder.deliver(context.Background(), &contract.Message{
		ID: "message-1", TargetURL: server.URL, Method: http.MethodPost,
		Headers: map[string]string{
			"X-Trace-Id": "trace-1", "X-API-Key": "do-not-forward",
			"Content-Type": "application/json",
		},
		Body: []byte(`{"ok":true}`),
	})
	if !result.success || result.code != "2xx" {
		t.Fatalf("delivery result = %+v, want success", result)
	}
	forwarder.hosts.close()
}

func TestHTTPForwarderStatusClassification(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		retryable bool
		code      string
	}{
		{name: "server error", status: http.StatusInternalServerError, retryable: true, code: "5xx"},
		{name: "rate limited", status: http.StatusTooManyRequests, retryable: true, code: "4xx"},
		{name: "bad request", status: http.StatusBadRequest, retryable: false, code: "4xx"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
			}))
			defer server.Close()
			forwarder := newTestHTTPForwarder(ForwarderConfig{HostQPS: 1000})
			result := forwarder.deliver(context.Background(), &contract.Message{
				TargetURL: server.URL, Method: http.MethodPost,
			})
			if result.retryable != test.retryable || result.code != test.code {
				t.Fatalf("delivery result = %+v", result)
			}
			forwarder.hosts.close()
		})
	}
}

func TestHTTPForwarderTimesOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	forwarder := newTestHTTPForwarder(ForwarderConfig{
		HostQPS: 1000, TotalTimeout: 20 * time.Millisecond,
		ResponseHeaderTimeout: time.Second,
	})
	result := forwarder.deliver(context.Background(), &contract.Message{
		TargetURL: server.URL, Method: http.MethodPost,
	})
	if !result.retryable || result.code != "timeout" {
		t.Fatalf("delivery result = %+v, want timeout retry", result)
	}
	forwarder.hosts.close()
}

func TestHTTPForwarderLimitsResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "123456789")
	}))
	defer server.Close()
	forwarder := newTestHTTPForwarder(ForwarderConfig{
		HostQPS: 1000, MaxResponseBytes: 4,
	})
	result := forwarder.deliver(context.Background(), &contract.Message{
		TargetURL: server.URL, Method: http.MethodPost,
	})
	if !result.retryable || result.err == nil {
		t.Fatalf("delivery result = %+v, want oversized response failure", result)
	}
	forwarder.hosts.close()
}

func TestSlowTargetDoesNotBlockDifferentHost(t *testing.T) {
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(slowStarted)
		<-releaseSlow
		w.WriteHeader(http.StatusOK)
	}))
	defer slowServer.Close()
	fastServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer fastServer.Close()

	forwarder := newTestHTTPForwarder(ForwarderConfig{HostConcurrency: 1, HostQPS: 1000})
	slowDone := make(chan deliveryResult, 1)
	go func() {
		slowDone <- forwarder.deliver(context.Background(), &contract.Message{
			TargetURL: slowServer.URL, Method: http.MethodPost,
		})
	}()
	select {
	case <-slowStarted:
	case <-time.After(time.Second):
		t.Fatal("slow target request did not start")
	}
	fastDone := make(chan deliveryResult, 1)
	go func() {
		fastDone <- forwarder.deliver(context.Background(), &contract.Message{
			TargetURL: fastServer.URL, Method: http.MethodPost,
		})
	}()
	select {
	case result := <-fastDone:
		if !result.success {
			t.Fatalf("fast target result = %+v", result)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("slow target blocked a different host")
	}
	close(releaseSlow)
	<-slowDone
	forwarder.hosts.close()
}
