package admin

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/openesb/forwardmq/pkg/esb"
)

func (h *handler) handleLogs(w http.ResponseWriter, r *http.Request) {
	if h.auditRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "REPOSITORY_UNAVAILABLE", "audit repository unavailable")
		return
	}
	id, isCollection := parseResourceID(r.URL.Path, "/api/logs")
	if r.Method == http.MethodGet && isCollection {
		query := esb.LogQuery{
			StartTime:  parseInt64(r.URL.Query().Get("start_time")),
			EndTime:    parseInt64(r.URL.Query().Get("end_time")),
			SystemName: r.URL.Query().Get("system_name"),
			ServiceID:  r.URL.Query().Get("service_id"),
			RequestID:  r.URL.Query().Get("request_id"),
			ESBStatus:  r.URL.Query().Get("esb_status"),
			Page:       parseInt(r.URL.Query().Get("page"), 1),
			PageSize:   parseInt(r.URL.Query().Get("page_size"), 20),
		}
		items, total, err := h.auditRepo.Query(r.Context(), query)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "INTERNAL", "could not query logs")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
		return
	}
	if r.Method == http.MethodGet && !isCollection {
		log, err := h.auditRepo.GetByID(r.Context(), id)
		if err != nil {
			mapRepoError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, log)
		return
	}
	if r.Method == http.MethodPost && !isCollection && strings.HasSuffix(r.URL.Path, "/retry") {
		baseID, _ := parseResourceID(strings.TrimSuffix(r.URL.Path, "/retry"), "/api/logs")
		if baseID < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid log id")
			return
		}
		if h.retryer == nil {
			writeError(w, http.StatusServiceUnavailable, "RETRY_UNAVAILABLE", "retry executor unavailable")
			return
		}
		log, err := h.auditRepo.GetByID(r.Context(), baseID)
		if err != nil {
			mapRepoError(w, err)
			return
		}
		retried, err := h.retryer.Retry(r.Context(), log)
		if err != nil {
			writeError(w, http.StatusBadGateway, "RETRY_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, retried)
		return
	}
	writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
}

func parseInt64(value string) int64 {
	parsed, _ := strconv.ParseInt(value, 10, 64)
	return parsed
}

func parseInt(value string, fallback int) int {
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}
