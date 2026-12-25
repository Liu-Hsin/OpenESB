package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCombinedMetricsKeepsLegacyAndAddsESBFamilies(t *testing.T) {
	legacy := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte("# TYPE fmq_queue_depth gauge\nfmq_queue_depth 0\n"))
	})
	response := httptest.NewRecorder()
	combinedMetricsHandler(legacy).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), "fmq_queue_depth 0") ||
		!strings.Contains(response.Body.String(), "# TYPE esb_forward_total counter") ||
		!strings.Contains(response.Body.String(), "# TYPE esb_retry_total counter") {
		t.Fatalf("combined metrics response = %d %s", response.Code, response.Body.String())
	}
}

func TestCombinedMetricsPreservesLegacyFailure(t *testing.T) {
	legacy := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "legacy metrics unavailable", http.StatusServiceUnavailable)
	})
	response := httptest.NewRecorder()
	combinedMetricsHandler(legacy).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusServiceUnavailable ||
		!strings.Contains(response.Body.String(), "legacy metrics unavailable") ||
		strings.Contains(response.Body.String(), "esb_forward_total") {
		t.Fatalf("legacy error response = %d %s", response.Code, response.Body.String())
	}
}
