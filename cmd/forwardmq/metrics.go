package main

import (
	"bytes"
	"log/slog"
	"net/http"
	"time"

	"github.com/openesb/forwardmq/internal/syncproxy"
)

func combinedMetricsHandler(legacy http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		legacyResponse := &bufferedResponseWriter{header: make(http.Header)}
		legacy.ServeHTTP(legacyResponse, r)
		status := legacyResponse.status
		if status == 0 {
			status = http.StatusOK
		}
		if status != http.StatusOK {
			copyHeaders(w.Header(), legacyResponse.header)
			w.WriteHeader(status)
			if _, err := w.Write(legacyResponse.body.Bytes()); err != nil {
				slog.Warn("write legacy metrics response failed", "ts", time.Now().UnixMilli(), "error", err)
			}
			return
		}

		var metrics bytes.Buffer
		if err := syncproxy.WritePrometheus(&metrics); err != nil {
			slog.Error("render ESB metrics failed", "ts", time.Now().UnixMilli(), "error", err)
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		copyHeaders(w.Header(), legacyResponse.header)
		w.WriteHeader(status)
		if _, err := w.Write(append(legacyResponse.body.Bytes(), metrics.Bytes()...)); err != nil {
			slog.Warn("write combined metrics response failed", "ts", time.Now().UnixMilli(), "error", err)
		}
	})
}

type bufferedResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *bufferedResponseWriter) Header() http.Header { return w.header }

func (w *bufferedResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *bufferedResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(body)
}

func copyHeaders(destination, source http.Header) {
	for name, values := range source {
		for _, value := range values {
			destination.Add(name, value)
		}
	}
}
