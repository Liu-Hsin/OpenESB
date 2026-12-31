package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/openesb/forwardmq/internal/syncproxy"
	"github.com/openesb/forwardmq/pkg/esb"
)

// isInvalidConn reports whether err is a driver-level stale pooled
// connection ("invalid connection"): the OS or MySQL reaped the loopback
// connection while it sat idle and database/sql does not retry
// driver.ErrInvalidConn on behalf of the caller. Such reads are idempotent,
// so the handler retries once before surfacing the failure.
func isInvalidConn(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gomysql.ErrInvalidConn) {
		return true
	}
	return strings.Contains(err.Error(), "invalid connection")
}

var (
	// dsnUserInfoPattern matches user:password@tcp(...) style driver DSNs,
	// including passwords that themselves contain '@'.
	dsnUserInfoPattern = regexp.MustCompile(`(?i)[A-Za-z0-9_.\-]+:[^\s;]*@(?:tcp|unix)\([^)]*\)(?:/[^\s;]*)?`)
	// dsnPasswordPattern matches credentials embedded in a DSN or URL.
	dsnPasswordPattern = regexp.MustCompile(`([A-Za-z0-9_.\-]+):([^:@/\s]+)@`)
	// dsnKeyValuePattern matches password=... in key=value DSNs.
	dsnKeyValuePattern = regexp.MustCompile(`(?i)\b(password|passwd)\s*=\s*('[^']*'|"[^"]*"|[^\s;&,]+)`)
	// sqlStatementPattern locates embedded SQL echoed by database drivers.
	sqlStatementPattern = regexp.MustCompile(`(?i)\b(SELECT|INSERT|UPDATE|DELETE|REPLACE|CREATE|ALTER|DROP|TRUNCATE)\s+`)
)

// redactAuditQueryError keeps the diagnostic value of a query error while
// stripping DSN credentials and SQL fragments before the error reaches the
// server log.
func redactAuditQueryError(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if loc := sqlStatementPattern.FindStringIndex(text); loc != nil {
		text = text[:loc[0]] + "[sql redacted]"
	}
	text = dsnUserInfoPattern.ReplaceAllString(text, "[dsn redacted]")
	text = dsnKeyValuePattern.ReplaceAllString(text, "${1}=***")
	text = dsnPasswordPattern.ReplaceAllString(text, "${1}:***@")
	const maxLen = 512
	if runes := []rune(text); len(runes) > maxLen {
		text = string(runes[:maxLen]) + "...[truncated]"
	}
	return text
}

// viewerAllowedLogFields is the explicit allow-list of audit fields exposed to
// the read-only viewer role. Everything else (bodies, headers, query params,
// target_url, src_path, error_msg, ...) is withheld.
var viewerAllowedLogFields = []string{
	"id", "request_id", "system_code", "service_id", "http_method",
	"resp_status", "esb_status", "duration_ms", "attempt_no",
	"created_at", "retry_of_request_id",
}

// viewerOnlyLogs reports whether the caller is a named account with the
// viewer role. operator/admin accounts and X-Admin-Token super admins keep
// full log access.
func (h *handler) viewerOnlyLogs(r *http.Request) bool {
	caller, err := h.authenticate(r)
	return err == nil && caller != nil && !caller.staticToken && caller.role() == esb.RoleViewer
}

func viewerLogPayload(call esb.CallLog) map[string]any {
	raw, err := json.Marshal(call)
	if err != nil {
		return map[string]any{}
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return map[string]any{}
	}
	payload := make(map[string]any, len(viewerAllowedLogFields))
	for _, field := range viewerAllowedLogFields {
		if value, ok := decoded[field]; ok {
			payload[field] = value
		}
	}
	return payload
}

func (h *handler) handleLogs(w http.ResponseWriter, r *http.Request) {
	if h.auditRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "REPOSITORY_UNAVAILABLE", "audit repository unavailable")
		return
	}
	viewerOnly := h.viewerOnlyLogs(r)
	id, isCollection := parseResourceID(r.URL.Path, "/api/logs")
	if r.Method == http.MethodGet && isCollection {
		startTime, err := parseOptionalInt64(r.URL.Query().Get("start_time"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid start_time")
			return
		}
		endTime, err := parseOptionalInt64(r.URL.Query().Get("end_time"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid end_time")
			return
		}
		page, err := parseOptionalInt(r.URL.Query().Get("page"), 1)
		if err != nil || page < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid page")
			return
		}
		pageSize, err := parseOptionalInt(r.URL.Query().Get("page_size"), 20)
		if err != nil || pageSize < 1 || pageSize > 100 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid page_size")
			return
		}
		query := esb.LogQuery{
			StartTime:  startTime,
			EndTime:    endTime,
			SystemCode: r.URL.Query().Get("system_code"),
			ServiceID:  r.URL.Query().Get("service_id"),
			RequestID:  r.URL.Query().Get("request_id"),
			ESBStatus:  r.URL.Query().Get("esb_status"),
			Page:       page,
			PageSize:   pageSize,
		}
		items, total, err := h.auditRepo.Query(r.Context(), query)
		if isInvalidConn(err) {
			// Stale pooled connection: retrying on a fresh one is safe
			// because the read is idempotent.
			slog.Default().Warn("audit log query hit a stale pooled connection; retrying once")
			items, total, err = h.auditRepo.Query(r.Context(), query)
		}
		if err != nil {
			slog.Default().Error("audit log query failed",
				"error", redactAuditQueryError(err),
				"error_type", fmt.Sprintf("%T", err),
				"page", page, "page_size", pageSize)
			writeError(w, http.StatusInternalServerError, "AUDIT_QUERY_FAILED",
				"audit log query failed; check ESB_MYSQL_DSN and /healthz")
			return
		}
		if viewerOnly {
			payloads := make([]map[string]any, 0, len(items))
			for _, item := range items {
				payloads = append(payloads, viewerLogPayload(item))
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": payloads, "total": total})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
		return
	}
	if r.Method == http.MethodGet && !isCollection {
		if id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid log id")
			return
		}
		log, err := h.auditRepo.GetByID(r.Context(), id)
		if isInvalidConn(err) {
			slog.Default().Warn("audit log fetch hit a stale pooled connection; retrying once")
			log, err = h.auditRepo.GetByID(r.Context(), id)
		}
		if err != nil {
			mapRepoError(w, err)
			return
		}
		if viewerOnly && log != nil {
			writeJSON(w, http.StatusOK, viewerLogPayload(*log))
			return
		}
		writeJSON(w, http.StatusOK, log)
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/retry") {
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
		if log.ESBStatus == "OK" {
			writeError(w, http.StatusConflict, "RETRY_NOT_ALLOWED", "successful calls cannot be retried")
			return
		}
		retried, err := h.retryer.Retry(r.Context(), log)
		if err != nil {
			if errors.Is(err, syncproxy.ErrMaskedRecordRetryRefused) {
				writeError(w, http.StatusConflict, "RETRY_NOT_ALLOWED", "record contains masked fields and cannot be retried")
				return
			}
			requestID := log.RequestID
			if retried != nil && retried.RequestID != "" {
				requestID = retried.RequestID
			}
			slog.Default().Error("retry failed", "log_id", baseID, "request_id", requestID, "error", err)
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"code": "RETRY_FAILED", "message": "retry failed", "request_id": requestID,
			})
			return
		}
		h.auditAdmin(r, "log.retry", "call_log", strconv.FormatInt(baseID, 10),
			fmt.Sprintf("new_request_id=%s esb_status=%s", retried.RequestID, retried.ESBStatus))
		writeJSON(w, http.StatusCreated, retried)
		return
	}
	writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
}

func parseOptionalInt64(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	return strconv.ParseInt(value, 10, 64)
}

func parseOptionalInt(value string, fallback int) (int, error) {
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, err
	}
	return parsed, nil
}
