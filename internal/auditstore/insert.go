package auditstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/esb"
)

// maxErrorMsgColumnRunes bounds the error_msg value written to the
// esb_call_log.error_msg TEXT column. A longer value fails the insert with
// MySQL error 1406 in strict SQL mode, which would drop the audit row (and,
// for the async writer, the whole batch). Every error_msg write goes through
// clampErrorMsg as a last line of defense regardless of upstream handling.
const maxErrorMsgColumnRunes = 512

// clampErrorMsg cuts an audit error message to maxErrorMsgColumnRunes runes
// and appends a visible marker when truncation happened.
func clampErrorMsg(value string) string {
	if utf8.RuneCountInString(value) <= maxErrorMsgColumnRunes {
		return value
	}
	cut := 0
	count := 0
	for index := range value {
		if count == maxErrorMsgColumnRunes {
			cut = index
			break
		}
		count++
	}
	return value[:cut] + "...[truncated]"
}

func (s *MySQLStore) Insert(ctx context.Context, call *esb.CallLog) (int64, error) {
	if call == nil {
		return 0, fmt.Errorf("call log is required")
	}
	reqHeaders, err := json.Marshal(nonNilHeaders(call.ReqHeaders))
	if err != nil {
		return 0, fmt.Errorf("marshal request headers: %w", err)
	}
	reqParams, err := json.Marshal(nonNilParams(call.ReqParams))
	if err != nil {
		return 0, fmt.Errorf("marshal request parameters: %w", err)
	}
	var respHeaders any
	if call.RespHeaders != nil {
		encoded, err := json.Marshal(call.RespHeaders)
		if err != nil {
			return 0, fmt.Errorf("marshal response headers: %w", err)
		}
		respHeaders = string(encoded)
	}
	createdAt := time.Now().UTC()
	if call.CreatedAt > 0 {
		createdAt = time.UnixMilli(call.CreatedAt).UTC()
	}
	var respStatus, retryOf any
	if call.RespStatus != 0 {
		respStatus = call.RespStatus
	}
	if call.RetryOfRequestID != "" {
		retryOf = call.RetryOfRequestID
	}
	attempt := call.AttemptNo
	if attempt < 1 {
		attempt = 1
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO esb_call_log
		(request_id, system_name, service_id, src_path, target_url, http_method,
		 req_headers_json, req_params_json, req_body, resp_headers_json, resp_body,
		 resp_status, esb_status, duration_ms, error_msg, retry_of_request_id,
		 attempt_no, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		call.RequestID, call.SystemCode, call.ServiceID, call.SrcPath, call.TargetURL,
		call.HTTPMethod, string(reqHeaders), string(reqParams), call.ReqBody,
		respHeaders, call.RespBody, respStatus, call.ESBStatus, call.DurationMS,
		nullableString(clampErrorMsg(call.ErrorMsg)), retryOf, attempt, createdAt)
	if err != nil {
		return 0, fmt.Errorf("insert call log: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read call log ID: %w", err)
	}
	call.ID = id
	call.CreatedAt = createdAt.UnixMilli()
	call.AttemptNo = attempt
	return id, nil
}

func nonNilHeaders(value map[string]string) map[string]string {
	if value == nil {
		return map[string]string{}
	}
	return value
}

func nonNilParams(value map[string][]string) map[string][]string {
	if value == nil {
		return map[string][]string{}
	}
	return value
}

func nullableString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}
