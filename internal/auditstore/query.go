package auditstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

const callLogSelect = `SELECT id, request_id, system_name, service_id, src_path, target_url,
	http_method, req_headers_json, req_params_json, req_body, resp_headers_json, resp_body,
	resp_status, esb_status, duration_ms, error_msg, retry_of_request_id, attempt_no,
	CAST(TIMESTAMPDIFF(SECOND, '1970-01-01 00:00:00', created_at) * 1000 + MICROSECOND(created_at) DIV 1000 AS SIGNED) FROM esb_call_log`

func (s *MySQLStore) GetByID(ctx context.Context, id int64) (*esb.CallLog, error) {
	call, err := scanCallLog(s.db.QueryRowContext(ctx, callLogSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, esb.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get call log %d: %w", id, err)
	}
	return call, nil
}

func (s *MySQLStore) ExistsSuccessfulRequest(ctx context.Context, systemCode, requestID string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM esb_call_log WHERE system_name = ? AND request_id = ? AND esb_status = 'OK'
	)`, systemCode, requestID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check successful request: %w", err)
	}
	return exists != 0, nil
}

func (s *MySQLStore) Query(ctx context.Context, query esb.LogQuery) ([]esb.CallLog, int64, error) {
	if query.Page < 1 {
		query.Page = 1
	}
	if query.PageSize < 1 {
		query.PageSize = 20
	}
	if query.PageSize > 100 {
		query.PageSize = 100
	}
	if query.Page-1 > math.MaxInt/query.PageSize {
		return nil, 0, errors.New("page offset overflows")
	}
	where, args := buildLogWhere(query)
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM esb_call_log"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count call logs: %w", err)
	}
	queryArgs := append(append([]any(nil), args...), query.PageSize, (query.Page-1)*query.PageSize)
	rows, err := s.db.QueryContext(ctx, callLogSelect+where+" ORDER BY id DESC LIMIT ? OFFSET ?", queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query call logs: %w", err)
	}
	defer rows.Close()
	items := make([]esb.CallLog, 0)
	for rows.Next() {
		call, err := scanCallLog(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan call log: %w", err)
		}
		items = append(items, *call)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate call logs: %w", err)
	}
	return items, total, nil
}

func buildLogWhere(query esb.LogQuery) (string, []any) {
	conditions := make([]string, 0, 6)
	args := make([]any, 0, 6)
	if query.StartTime > 0 {
		conditions = append(conditions, "created_at >= ?")
		args = append(args, time.UnixMilli(query.StartTime).UTC())
	}
	if query.EndTime > 0 {
		conditions = append(conditions, "created_at <= ?")
		args = append(args, time.UnixMilli(query.EndTime).UTC())
	}
	if query.SystemCode != "" {
		conditions = append(conditions, "system_name = ?")
		args = append(args, query.SystemCode)
	}
	if query.ServiceID != "" {
		conditions = append(conditions, "service_id = ?")
		args = append(args, query.ServiceID)
	}
	if query.RequestID != "" {
		conditions = append(conditions, "request_id = ?")
		args = append(args, query.RequestID)
	}
	if query.ESBStatus != "" {
		conditions = append(conditions, "esb_status = ?")
		args = append(args, query.ESBStatus)
	}
	if len(conditions) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

type rowScanner interface {
	Scan(...any) error
}

func scanCallLog(row rowScanner) (*esb.CallLog, error) {
	var call esb.CallLog
	var reqHeaders, reqParams, respHeaders []byte
	var reqBody, respBody, errorMsg, retryOf sql.NullString
	var respStatus sql.NullInt64
	err := row.Scan(
		&call.ID, &call.RequestID, &call.SystemCode, &call.ServiceID, &call.SrcPath,
		&call.TargetURL, &call.HTTPMethod, &reqHeaders, &reqParams, &reqBody,
		&respHeaders, &respBody, &respStatus, &call.ESBStatus, &call.DurationMS,
		&errorMsg, &retryOf, &call.AttemptNo, &call.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(reqHeaders, &call.ReqHeaders); err != nil {
		return nil, fmt.Errorf("decode request headers JSON: %w", err)
	}
	if err := json.Unmarshal(reqParams, &call.ReqParams); err != nil {
		return nil, fmt.Errorf("decode request parameters JSON: %w", err)
	}
	if len(respHeaders) != 0 && string(respHeaders) != "null" {
		if err := json.Unmarshal(respHeaders, &call.RespHeaders); err != nil {
			return nil, fmt.Errorf("decode response headers JSON: %w", err)
		}
	}
	call.ReqBody, call.RespBody = reqBody.String, respBody.String
	call.ErrorMsg, call.RetryOfRequestID = errorMsg.String, retryOf.String
	if respStatus.Valid {
		call.RespStatus = int(respStatus.Int64)
	}
	return &call, nil
}
