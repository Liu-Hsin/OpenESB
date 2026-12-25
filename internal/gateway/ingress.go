package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/openesb/forwardmq/internal/forwarder"
	"github.com/openesb/forwardmq/internal/observability"
	"github.com/openesb/forwardmq/internal/queue"
	"github.com/openesb/forwardmq/pkg/contract"
)

var gatewayLogger = observability.NewLogger()

func (i *Ingress) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages", i.handleMessages)
	mux.HandleFunc("/healthz", i.handleHealth)
	mux.HandleFunc("/readyz", i.handleReady)
	mux.HandleFunc("/v1/queues", i.handleQueues)
	mux.HandleFunc("/metrics", i.handleMetrics)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, contract.CodeInvalidParam, "not found", 0)
	})
	return mux
}

func (i *Ingress) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, contract.CodeInvalidParam, "method not allowed", 0)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (i *Ingress) handleReady(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, contract.CodeInvalidParam, "method not allowed", 0)
		return
	}
	if i.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
		return
	}
	ready, ok := i.store.(interface{ Ready() bool })
	if !ok || !ready.Ready() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (i *Ingress) handleQueues(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, contract.CodeInvalidParam, "method not allowed", 0)
		return
	}
	provider, ok := i.store.(interface{ Stats() []queue.PartitionStats })
	if !ok {
		writeError(w, http.StatusServiceUnavailable, contract.CodeInternal, "queue statistics unavailable", 0)
		return
	}
	stats := provider.Stats()
	if stats == nil {
		stats = []queue.PartitionStats{}
	}
	writeJSON(w, http.StatusOK, struct {
		Partitions []queue.PartitionStats `json:"partitions"`
	}{Partitions: stats})
}

func (i *Ingress) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, contract.CodeInvalidParam, "method not allowed", 0)
		return
	}
	var body bytes.Buffer
	if err := i.metrics.writePrometheus(&body, i.store); err != nil {
		if errors.Is(err, errQueueStatsUnavailable) {
			writeError(w, http.StatusServiceUnavailable, contract.CodeInternal, "queue statistics unavailable", 0)
			return
		}
		gatewayLogger.Warn("render metrics failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		writeError(w, http.StatusInternalServerError, contract.CodeInternal, "metrics unavailable", 0)
		return
	}
	if err := forwarder.WritePrometheus(&body); err != nil {
		gatewayLogger.Warn("render forwarder metrics failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		writeError(w, http.StatusInternalServerError, contract.CodeInternal, "metrics unavailable", 0)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if _, err := w.Write(body.Bytes()); err != nil {
		gatewayLogger.Warn("write metrics response failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		gatewayLogger.Warn("write JSON response failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
	}
}

func writeError(w http.ResponseWriter, status, code int, message string, retryAfter int) {
	response := errorResponse{Code: code, Message: message, RetryAfter: retryAfter}
	writeJSON(w, status, response)
}
