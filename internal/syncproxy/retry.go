package syncproxy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

func (h *Handler) Retry(ctx context.Context, old *esb.CallLog) (*esb.CallLog, error) {
	if old == nil {
		return nil, errors.New("call log is required")
	}
	recordRetry()
	if h.cfgRepo == nil || h.auditRepo == nil {
		return nil, errors.New("configuration and audit repositories are required")
	}
	system, err := h.cfgRepo.GetSystemByCode(ctx, old.SystemCode)
	if err != nil || system == nil || !system.Enabled {
		return nil, fmt.Errorf("retry system unavailable: %w", errOrNotFound(err))
	}
	service, err := h.cfgRepo.GetService(ctx, system.ID, old.ServiceID)
	if err != nil || service == nil || !service.Enabled {
		return nil, fmt.Errorf("retry service unavailable: %w", errOrNotFound(err))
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
		ReqHeaders: cloneHeaders(old.ReqHeaders), ReqParams: cloneValues(old.ReqParams),
		RetryOfRequestID: old.RequestID, AttemptNo: old.AttemptNo + 1,
		ESBStatus: "UPSTREAM_ERROR", CreatedAt: time.Now().UnixMilli(),
	}
	if call.HTTPMethod == "" {
		call.HTTPMethod = strings.ToUpper(service.HTTPMethod)
	}
	requestBody, err := decodeBody(old.ReqBody)
	if err != nil {
		call.ErrorMsg = "decode historical request body: " + err.Error()
		h.insertAudit(ctx, call)
		return call, err
	}
	call.ReqBody = encodeBody(requestBody)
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
	started := time.Now()
	retryCtx, cancel := context.WithTimeout(ctx, serviceTimeout(service.TimeoutMS, h.cfg.MaxTimeoutMS))
	defer cancel()
	response, err := h.forward(retryCtx, target, call.HTTPMethod, inbound, forwardBody,
		system.SystemCode, old.ServiceID, call.RequestID, service.AllowPrivateTarget, *service)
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
			call.RespBody = encodeBody(body)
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
		call.RespBody = encodeBody(responseBody)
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
			call.RespBody = encodeBody(rawResponseBody)
			call.ErrorMsg = "transform response: " + err.Error()
			h.insertAudit(ctx, call)
			return call, err
		}
	}
	call.RespStatus = response.StatusCode
	call.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
	call.RespBody = encodeBody(responseBody)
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
