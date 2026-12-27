package syncproxy

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/openesb/forwardmq/pkg/esb"
)

// NewInternalRetryHandler exposes the retry executor to the admin service over
// an internal HTTP channel with a shared secret.
func NewInternalRetryHandler(proxy *Handler, token string) http.Handler {
	return &internalRetryHandler{proxy: proxy, token: token}
}

type internalRetryHandler struct {
	proxy *Handler
	token string
}

func (h *internalRetryHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	// Fail closed: an unset token disables the endpoint instead of leaving it
	// open. The route is also not registered in that case (see esb-proxy main),
	// and this guard keeps the handler safe when constructed directly.
	if h.token == "" {
		writeErrorResponse(w, http.StatusServiceUnavailable, "ESB_50302", "internal retry endpoint is disabled", "")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Token")), []byte(h.token)) != 1 {
		writeErrorResponse(w, http.StatusUnauthorized, "ESB_40101", "internal token mismatch", "")
		return
	}
	var old esb.CallLog
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := decoder.Decode(&old); err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "ESB_40001", "invalid call log payload", "")
		return
	}
	if h.proxy == nil {
		writeErrorResponse(w, http.StatusServiceUnavailable, "ESB_50302", "internal retry endpoint is disabled", "")
		return
	}
	created, err := h.proxy.Retry(r.Context(), &old)
	if err != nil {
		if errors.Is(err, ErrMaskedRecordRetryRefused) {
			writeErrorResponse(w, http.StatusConflict, "RETRY_NOT_ALLOWED", "record contains masked fields and cannot be retried", old.RequestID)
			return
		}
		// Internal failure details stay in the server log; the caller only
		// receives a generic message plus the request ID.
		if h.proxy.cfg.Logger != nil {
			h.proxy.cfg.Logger.Error("internal retry failed",
				"request_id", old.RequestID, "system_code", old.SystemCode,
				"service_id", old.ServiceID, "error", err)
		}
		writeErrorResponse(w, http.StatusBadGateway, "ESB_50201", "retry failed", old.RequestID)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(created)
}
