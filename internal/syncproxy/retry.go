package syncproxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

// ErrMaskedRecordRetryRefused is returned when a historical audit record
// carries audit-masked "***" placeholders (in headers, query parameters or a
// masked JSON body field) and therefore cannot be replayed safely: forwarding the placeholder
// would corrupt upstream data, and the original value is not recoverable from
// the audit record.
var ErrMaskedRecordRetryRefused = errors.New("record contains masked fields and cannot be retried")

// maxRetryAttempts caps how many times a single call may be retried.
const maxRetryAttempts = 5

func (h *Handler) Retry(ctx context.Context, old *esb.CallLog) (*esb.CallLog, error) {
	if old == nil {
		return nil, errors.New("call log is required")
	}
	recordRetry()
	if h.cfgRepo == nil || h.auditRepo == nil {
		return nil, errors.New("configuration and audit repositories are required")
	}
	if old.AttemptNo >= maxRetryAttempts {
		return nil, fmt.Errorf("retry attempt limit reached: attempt_no %d (max %d)", old.AttemptNo, maxRetryAttempts)
	}
	if h.recordContainsMaskedData(old) {
		return nil, fmt.Errorf("%w (request %s)", ErrMaskedRecordRetryRefused, old.RequestID)
	}
	system, err := h.cfgRepo.GetSystemByCode(ctx, old.SystemCode)
	if err != nil || system == nil || !system.Enabled {
		return nil, fmt.Errorf("retry system unavailable: %w", errOrNotFound(err))
	}
	service, err := h.cfgRepo.GetService(ctx, system.ID, old.ServiceID)
	if err != nil || service == nil || !service.Enabled {
		return nil, fmt.Errorf("retry service unavailable: %w", errOrNotFound(err))
	}
	// Manual retries share the main path's resilience controls so a holder of
	// logs:retry cannot bypass rate limits or hammer an unhealthy upstream.
	resilienceKey := system.SystemCode + "/" + old.ServiceID
	if allowed, _ := h.limiter.allow(resilienceKey, time.Now()); !allowed {
		return nil, errors.New("retry rate limit exceeded")
	}
	if !h.breakers.allow(resilienceKey) {
		return nil, errors.New("upstream circuit open")
	}
	requestID, err := newRequestID()
	if err != nil {
		return nil, fmt.Errorf("generate retry request id: %w", err)
	}
	// The replay destination always comes from the service configuration; a
	// target_url carried in the submitted CallLog is ignored so a forged
	// payload cannot turn the internal retry endpoint into an open proxy.
	target := service.TargetURL
	call := &esb.CallLog{
		RequestID: requestID, SystemCode: system.SystemCode, ServiceID: old.ServiceID,
		SrcPath: old.SrcPath, TargetURL: target, HTTPMethod: strings.ToUpper(old.HTTPMethod),
		ReqHeaders: cloneHeaders(old.ReqHeaders), ReqParams: maskRetryParams(old.ReqParams, h.cfg.AuditMaskFields),
		RetryOfRequestID: old.RequestID, AttemptNo: old.AttemptNo + 1,
		ESBStatus: "UPSTREAM_ERROR", CreatedAt: time.Now().UnixMilli(),
	}
	if call.HTTPMethod == "" {
		call.HTTPMethod = strings.ToUpper(service.HTTPMethod)
	}
	requestContentType := retryHeaderValue(old.ReqHeaders, "Content-Type")
	requestBody, err := decodeBody(old.ReqBody)
	if err != nil {
		call.ErrorMsg = "decode historical request body: " + err.Error()
		h.insertAudit(ctx, call)
		return call, err
	}
	call.ReqBody = encodeBody(maskAuditBody(requestBody, h.cfg.AuditMaskFields, requestContentType))
	if int64(len(requestBody)) > h.cfg.MaxBodyBytes {
		call.ErrorMsg = "historical request body exceeds configured limit"
		h.insertAudit(ctx, call)
		return call, errors.New(call.ErrorMsg)
	}
	if err := validateTarget(target, h.cfg.StrictSSRF, service.AllowPrivateTarget); err != nil {
		call.ErrorMsg = err.Error()
		h.insertAudit(ctx, call)
		return call, err
	}
	query := make(url.Values, len(old.ReqParams))
	for name, values := range old.ReqParams {
		query[name] = append([]string(nil), values...)
	}
	inboundURL, err := url.Parse(old.SrcPath)
	if err != nil {
		inboundURL = &url.URL{}
	}
	inboundURL.RawQuery = query.Encode()
	headers := make(http.Header, len(old.ReqHeaders)+3)
	for name, value := range old.ReqHeaders {
		if value == "***" {
			continue
		}
		headers.Set(name, value)
	}
	headers.Set("X-ESB-Request-Id", call.RequestID)
	headers.Set("X-ESB-System-Name", system.SystemCode)
	headers.Set("X-ESB-Service-Id", old.ServiceID)
	inbound := &http.Request{URL: inboundURL, Header: headers}
	ruleJSON := service.TransformRuleJSON
	forwardBody := requestBody
	breakerOutcome := false
	breakerRecord := false
	defer func() {
		if breakerRecord {
			h.breakers.record(resilienceKey, breakerOutcome)
		}
	}()
	started := time.Now()
	retryCtx, cancel := context.WithTimeout(ctx, serviceTimeout(service.TimeoutMS, h.cfg.MaxTimeoutMS))
	defer cancel()
	breakerRecord = true
	response, err := h.forward(retryCtx, target, call.HTTPMethod, inbound, query.Encode(), forwardBody,
		system.SystemCode, old.ServiceID, call.RequestID, service.AllowPrivateTarget, *service)
	if err == nil && response != nil {
		breakerOutcome = response.StatusCode < 500
	}
	call.DurationMS = time.Since(started).Milliseconds()
	if err != nil {
		call.ErrorMsg = err.Error()
		call.ESBStatus = "UPSTREAM_ERROR"
		if isTimeout(err) {
			call.ESBStatus = "TIMEOUT"
		}
		if response != nil {
			call.RespStatus = response.StatusCode
			call.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
			body, _, readErr := readLimited(response.Body, h.cfg.MaxBodyBytes)
			_ = response.Body.Close()
			call.RespBody = encodeBody(maskAuditBody(body, h.cfg.AuditMaskFields, response.Header.Get("Content-Type")))
			if readErr != nil {
				call.ErrorMsg += "; read response body: " + readErr.Error()
			}
		}
		h.insertAudit(ctx, call)
		recordForward(system.SystemCode, old.ServiceID, call.ESBStatus, time.Since(started).Seconds())
		return call, err
	}
	defer response.Body.Close()
	responseBody, truncated, err := readLimited(response.Body, h.cfg.MaxBodyBytes)
	if err != nil {
		call.RespStatus = response.StatusCode
		call.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
		call.RespBody = encodeBody(maskAuditBody(responseBody, h.cfg.AuditMaskFields, response.Header.Get("Content-Type")))
		call.ErrorMsg = "read upstream response: " + err.Error()
		h.insertAudit(ctx, call)
		return call, err
	}
	if strings.TrimSpace(ruleJSON) != "" && !truncated {
		rawResponseBody := responseBody
		responseBody, err = transformJSON(rawResponseBody, response.Header.Get("Content-Type"), ruleJSON, false)
		if err != nil {
			call.RespStatus = response.StatusCode
			call.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
			call.RespBody = encodeBody(maskAuditBody(rawResponseBody, h.cfg.AuditMaskFields, response.Header.Get("Content-Type")))
			call.ErrorMsg = "transform response: " + err.Error()
			h.insertAudit(ctx, call)
			return call, err
		}
	}
	call.RespStatus = response.StatusCode
	call.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
	call.RespBody = encodeBody(maskAuditBody(responseBody, h.cfg.AuditMaskFields, response.Header.Get("Content-Type")))
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		call.ESBStatus = "OK"
	} else {
		call.ESBStatus = "UPSTREAM_ERROR"
		call.ErrorMsg = fmt.Sprintf("upstream returned HTTP %d", response.StatusCode)
	}
	if truncated {
		call.ErrorMsg = strings.TrimSpace(call.ErrorMsg + "; response body truncated at configured limit")
	}
	auditErr := h.insertAudit(ctx, call)
	recordForward(system.SystemCode, old.ServiceID, call.ESBStatus, time.Since(started).Seconds())
	if auditErr != nil {
		return call, fmt.Errorf("write retry audit: %w", auditErr)
	}
	if call.ESBStatus != "OK" {
		return call, errors.New(call.ErrorMsg)
	}
	return call, nil
}

// maxMaskScanDepth bounds the recursion depth when scanning JSON values for
// the audit mask placeholder so hostile or deeply nested payloads cannot
// exhaust the goroutine stack.
const maxMaskScanDepth = 32

// recordContainsMaskedData reports whether a historical CallLog still carries
// audit-masked "***" placeholders that make a faithful replay impossible.
// The check is deliberately independent of the currently configured
// AuditMaskFields: a record masked under an older configuration (or one whose
// mask fields an administrator has since removed) must still be refused,
// because the literal "***" placeholder can never be replayed safely.
func (h *Handler) recordContainsMaskedData(old *esb.CallLog) bool {
	for _, value := range old.ReqHeaders {
		if value == auditMaskValue {
			return true
		}
	}
	for _, values := range old.ReqParams {
		for _, value := range values {
			if value == auditMaskValue {
				return true
			}
		}
	}
	body, err := decodeBody(old.ReqBody)
	if err != nil || len(body) == 0 {
		return false
	}
	// Primary check: any JSON string value that is exactly "***" is treated as
	// a mask placeholder, regardless of the current mask configuration.
	if jsonContainsMaskedValue(body) {
		return true
	}
	// Supplementary check under the current configuration.
	return jsonContainsMaskedField(body, h.cfg.AuditMaskFields)
}

// jsonContainsMaskedValue walks a JSON document looking for any string value
// that is exactly the audit mask placeholder "***". Unlike
// jsonContainsMaskedField it does not depend on the currently configured mask
// field names, so records masked under a previous configuration remain
// detectable after the configuration changes. Values merely containing "***"
// as a substring (e.g. "***abc") are not placeholders and are ignored.
func jsonContainsMaskedValue(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return false
	}
	return jsonValueHasMaskedValue(parsed, 0)
}

func jsonValueHasMaskedValue(value any, depth int) bool {
	if depth >= maxMaskScanDepth {
		return false
	}
	switch typed := value.(type) {
	case string:
		return typed == auditMaskValue
	case map[string]any:
		for _, child := range typed {
			if jsonValueHasMaskedValue(child, depth+1) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if jsonValueHasMaskedValue(child, depth+1) {
				return true
			}
		}
	}
	return false
}

// jsonContainsMaskedField walks a JSON document looking for a field whose name
// matches the configured audit mask fields and whose value is "***".
func jsonContainsMaskedField(body []byte, fields []string) bool {
	if len(fields) == 0 {
		return false
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return false
	}
	return jsonValueHasMaskedField(parsed, fields)
}

func jsonValueHasMaskedField(value any, fields []string) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if matchesAuditMaskField(key, fields) {
				if text, ok := child.(string); ok && text == auditMaskValue {
					return true
				}
			}
			if jsonValueHasMaskedField(child, fields) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if jsonValueHasMaskedField(child, fields) {
				return true
			}
		}
	}
	return false
}

// maskRetryParams masks query parameter values whose names match the audit
// mask field list before they are stored in the retry audit record.
func maskRetryParams(values map[string][]string, fields []string) map[string][]string {
	masked := make(map[string][]string, len(values))
	for name, items := range values {
		if matchesAuditMaskField(name, fields) {
			masked[name] = []string{auditMaskValue}
			continue
		}
		masked[name] = append([]string(nil), items...)
	}
	return masked
}

func retryHeaderValue(headers map[string]string, name string) string {
	if value, ok := headers[name]; ok {
		return value
	}
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func errOrNotFound(err error) error {
	if err != nil {
		return err
	}
	return esb.ErrNotFound
}

func cloneHeaders(values map[string]string) map[string]string {
	result := make(map[string]string, len(values))
	for name, value := range values {
		result[name] = value
	}
	return result
}

func newRequestID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	timestamp := uint64(time.Now().UnixMilli())
	raw[0] = byte(timestamp >> 40)
	raw[1] = byte(timestamp >> 32)
	raw[2] = byte(timestamp >> 24)
	raw[3] = byte(timestamp >> 16)
	raw[4] = byte(timestamp >> 8)
	raw[5] = byte(timestamp)
	raw[6] = (raw[6] & 0x0f) | 0x70
	raw[8] = (raw[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16]), nil
}
