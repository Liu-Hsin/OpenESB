package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthAndMetricsEndpoints(t *testing.T) {
	ingress := NewIngress(IngressConfig{}, &mockQueueStore{})
	handler := ingress.Handler()

	for _, path := range []string{"/healthz", "/readyz"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
			t.Errorf("%s status=%d content-type=%q", path, response.Code, response.Header().Get("Content-Type"))
		}
	}

	queues := httptest.NewRecorder()
	handler.ServeHTTP(queues, httptest.NewRequest(http.MethodGet, "/v1/queues", nil))
	for _, field := range []string{`"depth"`, `"committed_offset"`, `"dlq_count"`} {
		if queues.Code != http.StatusOK || !strings.Contains(queues.Body.String(), field) {
			t.Fatalf("queues response status=%d body=%s", queues.Code, queues.Body.String())
		}
	}

	metrics := httptest.NewRecorder()
	handler.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, metric := range []string{
		"fmq_enqueue_total", "fmq_queue_depth", "fmq_wal_fsync_duration_seconds",
		"fmq_forward_total", "fmq_forward_duration_seconds", "fmq_retry_total", "fmq_dlq_total",
	} {
		if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), metric) {
			t.Fatalf("metrics response status=%d body=%s", metrics.Code, metrics.Body.String())
		}
	}

	notFound := httptest.NewRecorder()
	handler.ServeHTTP(notFound, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if notFound.Code != http.StatusNotFound || !strings.Contains(notFound.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("404 response status=%d content-type=%q", notFound.Code, notFound.Header().Get("Content-Type"))
	}
}
