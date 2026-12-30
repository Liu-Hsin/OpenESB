package admin

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

// handleAdminAudit serves GET /api/admin-audit for callers holding
// esb.PermissionAccountRead (checked in handleAPI). It returns newest records
// first with pagination metadata aligned with /api/logs.
func (h *handler) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	repo, ok := h.cfgRepo.(esb.AdminAuditQueryRepo)
	if !ok || repo == nil {
		writeError(w, http.StatusServiceUnavailable, "REPOSITORY_UNAVAILABLE", "admin audit query repository unavailable")
		return
	}
	query := r.URL.Query()
	startTime, err := parseAuditTimeParam(query.Get("start_time"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid start_time")
		return
	}
	endTime, err := parseAuditTimeParam(query.Get("end_time"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid end_time")
		return
	}
	page, err := parseOptionalInt(query.Get("page"), 1)
	if err != nil || page < 1 {
		writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid page")
		return
	}
	pageSize, err := parseOptionalInt(query.Get("page_size"), 20)
	if err != nil || pageSize < 1 || pageSize > 100 {
		writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid page_size")
		return
	}
	filter := esb.AdminAuditQuery{
		Actor:      query.Get("actor"),
		Action:     query.Get("action"),
		TargetType: query.Get("target_type"),
		StartTime:  startTime,
		EndTime:    endTime,
		Keyword:    query.Get("keyword"),
		Page:       page,
		PageSize:   pageSize,
	}
	items, total, err := repo.QueryAdminAudit(r.Context(), filter)
	if err != nil {
		slog.Default().Error("admin audit query failed",
			"error", redactAuditQueryError(err),
			"error_type", fmt.Sprintf("%T", err),
			"page", page, "page_size", pageSize)
		writeError(w, http.StatusInternalServerError, "AUDIT_QUERY_FAILED", "admin audit query failed")
		return
	}
	if items == nil {
		items = make([]esb.AdminAuditEntry, 0)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": total, "page": page, "page_size": pageSize,
	})
}

// parseAuditTimeParam accepts Unix milliseconds (same convention as logs_api.go)
// or an RFC3339 timestamp string.
func parseAuditTimeParam(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	if ms, err := strconv.ParseInt(value, 10, 64); err == nil {
		return ms, nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return 0, fmt.Errorf("invalid time %q", value)
	}
	return parsed.UnixMilli(), nil
}
