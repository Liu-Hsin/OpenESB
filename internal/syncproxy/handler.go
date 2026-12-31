package syncproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/esb"
)

// maxSrcPathRunes matches the esb_call_log.src_path VARCHAR(512) column so an
// oversized request URI can never poison a batched audit insert.
const maxSrcPathRunes = 512

type Handler struct {
	cfg       HandlerConfig
	cfgRepo   esb.ConfigRepo
	auditRepo esb.AuditRepo
	clients   *transportPool
	limiter   *rateLimiter
	breakers  *serviceBreakers
}

func NewHandler(cfg HandlerConfig, cfgRepo esb.ConfigRepo, auditRepo esb.AuditRepo) *Handler {
	cfg = cfg.withDefaults()
	return &Handler{
		cfg: cfg, cfgRepo: cfgRepo, auditRepo: auditRepo,
		clients:  newTransportPool(cfg),
		limiter:  newRateLimiter(cfg.GlobalQPS, cfg.TenantQPS, cfg.RateLimitTenants),
		breakers: newServiceBreakers(cfg),
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	requestID := strings.TrimSpace(r.Header.Get("X-ESB-Request-Id"))
	systemName := strings.TrimSpace(r.Header.Get("X-ESB-System-Name"))
	serviceID := serviceIDFromHeader(r.Header)
	pathCode, pathErr := systemCodeFromPath(r.URL.Path)
	traceSystem := pathCode
	if traceSystem == "" {
		traceSystem = systemName
	}
	ctx, span := StartServiceSpan(ExtractTraceContext(r.Context(), r.Header), traceSystem, requestID, serviceID)
	defer span.End()
	r = r.WithContext(ctx)
	finishSpan := func(outcome string, status int) { SetSpanResult(span, outcome, status) }
	method := strings.ToUpper(r.Method)
	var requestBody []byte
	var readErr error
	if r.Body != nil {
		requestBody, readErr = io.ReadAll(io.LimitReader(r.Body, h.cfg.MaxBodyBytes+1))
		_ = r.Body.Close()
	}
	// Parse the inbound query explicitly instead of relying on URL.Query():
	// URL.Query() silently discards url.ParseQuery errors, so a request whose
	// query only partially parses (for example "id=123&x=%zz") would be signed
	// over the surviving parameters while the forwarding chain still sees the
	// full RawQuery. Parsing here lets the signature, the audit record and the
	// upstream request share one query representation.
	parsedQuery, queryErr := url.ParseQuery(r.URL.RawQuery)
	base := esb.CallLog{
		RequestID: requestID, SystemCode: systemName, ServiceID: serviceID,
		SrcPath: truncateRunes(r.URL.RequestURI(), maxSrcPathRunes), HTTPMethod: method,
		ReqHeaders: auditHeaders(r.Header, h.cfg.SensitiveHeaders),
		ReqParams:  maskAuditParams(parsedQuery, h.cfg.AuditMaskFields),
		ReqBody:    encodeBody(maskAuditBody(requestBody, h.cfg.AuditMaskFields, headerValue(r.Header, "Content-Type"))),
		ESBStatus:  "REJECTED", AttemptNo: 1, CreatedAt: time.Now().UnixMilli(),
	}
	reject := func(status int, code, message string) {
		finishSpan("REJECTED", status)
		h.reject(w, r, &base, status, code, message)
	}
	if readErr != nil {
		base.ErrorMsg = truncateErrorMsg("read request body: " + readErr.Error())
		reject(http.StatusBadRequest, "ESB_40001", "could not read request body")
		return
	}
	if int64(len(requestBody)) > h.cfg.MaxBodyBytes {
		base.ErrorMsg = truncateErrorMsg("request body exceeds configured limit")
		reject(http.StatusRequestEntityTooLarge, "ESB_40001", base.ErrorMsg)
		return
	}
	if queryErr != nil {
		base.ErrorMsg = truncateErrorMsg("invalid query string: " + queryErr.Error())
		reject(http.StatusBadRequest, "ESB_40001", "invalid query string")
		return
	}
	if !supportedMethod(method) {
		base.ErrorMsg = truncateErrorMsg("unsupported HTTP method")
		reject(http.StatusMethodNotAllowed, "ESB_40001", base.ErrorMsg)
		return
	}
	if err := rejectAbbreviatedHeaders(r.Header); err != nil {
		base.ErrorMsg = truncateErrorMsg(err.Error())
		reject(http.StatusBadRequest, "ESB_40001", err.Error())
		return
	}
	if err := validateRequiredHeaders(r.Header); err != nil {
		base.ErrorMsg = truncateErrorMsg(err.Error())
		reject(http.StatusBadRequest, "ESB_40001", err.Error())
		return
	}
	if pathErr != nil {
		base.ErrorMsg = truncateErrorMsg(pathErr.Error())
		reject(http.StatusNotFound, "ESB_40401", "unknown service system")
		return
	}
	if h.cfgRepo == nil {
		base.ErrorMsg = truncateErrorMsg("configuration repository unavailable")
		reject(http.StatusInternalServerError, "ESB_50001", base.ErrorMsg)
		return
	}
	system, err := h.cfgRepo.GetSystemByCode(r.Context(), pathCode)
	if errors.Is(err, esb.ErrNotFound) || (err == nil && (system == nil || !system.Enabled)) {
		base.ErrorMsg = truncateErrorMsg("system not found or disabled")
		reject(http.StatusNotFound, "ESB_40401", base.ErrorMsg)
		return
	}
	if err != nil {
		base.ErrorMsg = truncateErrorMsg("load system: " + err.Error())
		reject(http.StatusInternalServerError, "ESB_50001", "configuration lookup failed")
		return
	}
	var byCode *esb.System
	if systemName == pathCode {
		// Header matches path: the lookup above already resolved this exact
		// system code and verified it is enabled. Avoid a second repo round trip.
		byCode = system
	} else {
		byCode, err = h.cfgRepo.GetSystemByCode(r.Context(), systemName)
	}
	if errors.Is(err, esb.ErrNotFound) || (err == nil && (byCode == nil || byCode.ID != system.ID)) {
		base.ErrorMsg = truncateErrorMsg("system header does not match path system")
		reject(http.StatusForbidden, "ESB_40301", base.ErrorMsg)
		return
	}
	if err != nil {
		base.ErrorMsg = truncateErrorMsg("load system by code: " + err.Error())
		reject(http.StatusInternalServerError, "ESB_50001", "configuration lookup failed")
		return
	}
	if err := authenticateInbound(r.Header, method, requestID, system.SystemCode, serviceID,
		r.URL.Path, parsedQuery.Encode(), requestBody, *h.cfg.DataAuth); err != nil {
		base.ErrorMsg = truncateErrorMsg("inbound authentication failed: " + err.Error())
		reject(http.StatusUnauthorized, "ESB_40101", "inbound authentication failed")
		return
	}
	service, err := h.cfgRepo.GetService(r.Context(), system.ID, serviceID)
	if errors.Is(err, esb.ErrNotFound) || (err == nil && (service == nil || !service.Enabled)) {
		base.ErrorMsg = truncateErrorMsg("service not found or disabled")
		reject(http.StatusNotFound, "ESB_40401", base.ErrorMsg)
		return
	}
	if err != nil {
		base.ErrorMsg = truncateErrorMsg("load service: " + err.Error())
		reject(http.StatusInternalServerError, "ESB_50001", "configuration lookup failed")
		return
	}
	base.TargetURL = service.TargetURL
	claimCtx := context.WithoutCancel(r.Context())
	releaseClaim := func() {}
	completeClaim := func(status string) {}
	if claimer, ok := h.auditRepo.(esb.RequestClaimer); ok {
		claim, err := claimer.ClaimRequest(r.Context(), system.SystemCode, requestID)
		if err != nil {
			base.ErrorMsg = truncateErrorMsg("claim request id: " + err.Error())
			reject(http.StatusInternalServerError, "ESB_50001", "request validation unavailable")
			return
		}
		if !claim {
			base.ErrorMsg = truncateErrorMsg("request id has already completed successfully")
			reject(http.StatusConflict, "ESB_40901", base.ErrorMsg)
			return
		}
		completed := false
		releaseClaim = func() {
			if completed {
				return
			}
			ctx, cancel := context.WithTimeout(claimCtx, 2*time.Second)
			defer cancel()
			_ = claimer.ReleaseRequest(ctx, system.SystemCode, requestID)
		}
		completeClaim = func(status string) {
			completed = true
			ctx, cancel := context.WithTimeout(claimCtx, 2*time.Second)
			defer cancel()
			_ = claimer.CompleteRequest(ctx, system.SystemCode, requestID, status)
		}
		defer releaseClaim()
	} else if exists, err := h.requestAlreadySucceeded(r.Context(), system.SystemCode, requestID); err != nil {
		base.ErrorMsg = truncateErrorMsg("check request id: " + err.Error())
		reject(http.StatusInternalServerError, "ESB_50001", "request validation unavailable")
		return
	} else if exists {
		base.ErrorMsg = truncateErrorMsg("request id has already completed successfully")
		reject(http.StatusConflict, "ESB_40901", base.ErrorMsg)
		return
	}
	if err := validateTarget(service.TargetURL, h.cfg.StrictSSRF, service.AllowPrivateTarget); err != nil {
		base.ErrorMsg = truncateErrorMsg(err.Error())
		reject(http.StatusNotFound, "ESB_40401", "service target is invalid")
		return
	}
	if configured := strings.TrimSpace(service.HTTPMethod); configured != "" &&
		!supportedMethod(strings.ToUpper(configured)) {
		base.ErrorMsg = truncateErrorMsg("configured service method is unsupported")
		reject(http.StatusNotFound, "ESB_40401", "service method is invalid")
		return
	}
	breakerKey := tenantKey(system.SystemCode, serviceID)
	if allowed, wait := h.limiter.allow(breakerKey, time.Now()); !allowed {
		base.ErrorMsg = truncateErrorMsg("rate limit exceeded")
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfterSeconds(wait), 10))
		reject(http.StatusTooManyRequests, "ESB_42901", base.ErrorMsg)
		return
	}
	if !h.breakers.allow(breakerKey) {
		base.ErrorMsg = truncateErrorMsg("upstream circuit open")
		reject(http.StatusServiceUnavailable, "ESB_50301", base.ErrorMsg)
		return
	}
	outboundBody := requestBody
	requestTransformed := false
	if strings.TrimSpace(service.TransformRuleJSON) != "" {
		outboundBody, err = transformJSON(requestBody, headerValue(r.Header, "Content-Type"), service.TransformRuleJSON, true)
		if err != nil {
			base.ErrorMsg = truncateErrorMsg("transform request: " + err.Error())
			reject(http.StatusInternalServerError, "ESB_50001", "request transformation failed")
			return
		}
		requestTransformed = true
	}
	base.HTTPMethod = method
	if configured := strings.ToUpper(strings.TrimSpace(service.HTTPMethod)); configured != "" {
		base.HTTPMethod = configured
	}
	if requestTransformed {
		// Only re-mask request body when transformation replaced it; otherwise
		// base.ReqBody computed before routing is byte-for-byte identical.
		base.ReqBody = encodeBody(maskAuditBody(outboundBody, h.cfg.AuditMaskFields, headerValue(r.Header, "Content-Type")))
	}
	breakerOutcome := false
	breakerRecord := false
	defer func() {
		if breakerRecord {
			h.breakers.record(breakerKey, breakerOutcome)
		}
	}()
	breakerRecord = true
	callCtx, cancel := context.WithTimeout(r.Context(), serviceTimeout(service.TimeoutMS, h.cfg.MaxTimeoutMS))
	defer cancel()
	response, forwardErr := h.forward(callCtx, service.TargetURL, base.HTTPMethod, r, parsedQuery.Encode(), outboundBody,
		system.SystemCode, serviceID, requestID, service.AllowPrivateTarget, *service)
	base.DurationMS = time.Since(started).Milliseconds()
	if forwardErr != nil {
		base.ESBStatus = "UPSTREAM_ERROR"
		if isTimeout(forwardErr) {
			base.ESBStatus = "TIMEOUT"
		}
		base.ErrorMsg = truncateErrorMsg(forwardErr.Error())
		if response != nil {
			base.RespStatus = response.StatusCode
			base.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
			responseBody, truncated, bodyErr := readLimited(response.Body, h.cfg.MaxBodyBytes)
			_ = response.Body.Close()
			base.RespBody = encodeBody(maskAuditBody(responseBody, h.cfg.AuditMaskFields, headerValue(response.Header, "Content-Type")))
			if truncated {
				base.ErrorMsg += "; response body truncated at configured limit"
			}
			if bodyErr != nil {
				base.ErrorMsg = truncateErrorMsg(base.ErrorMsg + "; read response body: " + bodyErr.Error())
			}
		}
		h.insertAudit(r.Context(), &base)
		logFields := h.logFields(r.Context(), &base)
		h.cfg.Logger.Error("upstream request failed", append(logFields, "error", forwardErr)...)
		recordForward(system.SystemCode, serviceID, base.ESBStatus, time.Since(started).Seconds())
		finishSpan("UPSTREAM_ERROR", http.StatusBadGateway)
		writeErrorResponse(w, http.StatusBadGateway, "ESB_50201", "upstream request failed", requestID)
		return
	}
	defer response.Body.Close()
	responseBody, truncated, bodyErr := readLimited(response.Body, h.cfg.MaxBodyBytes)
	if bodyErr != nil {
		base.RespStatus = response.StatusCode
		base.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
		base.RespBody = encodeBody(maskAuditBody(responseBody, h.cfg.AuditMaskFields, headerValue(response.Header, "Content-Type")))
		if truncated {
			base.ErrorMsg = truncateErrorMsg("upstream response exceeded configured body limit")
		}
		base.ESBStatus = "UPSTREAM_ERROR"
		if base.ErrorMsg != "" {
			base.ErrorMsg += "; "
		}
		base.ErrorMsg = truncateErrorMsg(base.ErrorMsg + "read upstream response: " + bodyErr.Error())
		h.insertAudit(r.Context(), &base)
		h.cfg.Logger.Error("upstream response read failed", append(h.logFields(r.Context(), &base), "error", bodyErr)...)
		recordForward(system.SystemCode, serviceID, base.ESBStatus, time.Since(started).Seconds())
		finishSpan("UPSTREAM_ERROR", http.StatusBadGateway)
		writeErrorResponse(w, http.StatusBadGateway, "ESB_50201", "upstream response could not be read", requestID)
		return
	}
	if strings.TrimSpace(service.TransformRuleJSON) != "" {
		rawResponseBody := responseBody
		if !truncated {
			responseBody, err = transformJSON(rawResponseBody, headerValue(response.Header, "Content-Type"), service.TransformRuleJSON, false)
		}
		if err != nil {
			base.ESBStatus = "UPSTREAM_ERROR"
			base.RespStatus = response.StatusCode
			base.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
			base.RespBody = encodeBody(maskAuditBody(rawResponseBody, h.cfg.AuditMaskFields, headerValue(response.Header, "Content-Type")))
			breakerRecord = false
			base.ErrorMsg = truncateErrorMsg("transform response: " + err.Error())
			h.insertAudit(r.Context(), &base)
			h.cfg.Logger.Error("response transformation failed", append(h.logFields(r.Context(), &base), "error", err)...)
			recordForward(system.SystemCode, serviceID, base.ESBStatus, time.Since(started).Seconds())
			finishSpan("TRANSFORM_ERROR", http.StatusInternalServerError)
			writeErrorResponse(w, http.StatusInternalServerError, "ESB_50001", "response transformation failed", requestID)
			return
		}
	}
	base.RespStatus = response.StatusCode
	base.RespHeaders = auditHeaders(response.Header, h.cfg.SensitiveHeaders)
	base.RespBody = encodeBody(maskAuditBody(responseBody, h.cfg.AuditMaskFields, headerValue(response.Header, "Content-Type")))
	if truncated {
		// Never return a truncated payload with the upstream's original status:
		// callers would treat incomplete data as a complete success.
		base.ESBStatus = "UPSTREAM_ERROR"
		base.ErrorMsg = truncateErrorMsg("upstream response exceeded configured body limit")
		base.DurationMS = time.Since(started).Milliseconds()
		h.insertAudit(r.Context(), &base)
		recordForward(system.SystemCode, serviceID, base.ESBStatus, time.Since(started).Seconds())
		finishSpan("UPSTREAM_ERROR", http.StatusBadGateway)
		writeErrorResponse(w, http.StatusBadGateway, "ESB_50201", "upstream response exceeded configured body limit", requestID)
		return
	}
	breakerOutcome = response.StatusCode < 500
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		base.ESBStatus = "OK"
	} else {
		base.ESBStatus = "UPSTREAM_ERROR"
		base.ErrorMsg = truncateErrorMsg(fmt.Sprintf("upstream returned HTTP %d", response.StatusCode))
	}
	base.DurationMS = time.Since(started).Milliseconds()
	h.insertAudit(r.Context(), &base)
	if base.ESBStatus == "OK" {
		completeClaim("OK")
	}
	recordForward(system.SystemCode, serviceID, base.ESBStatus, time.Since(started).Seconds())
	finishSpan(base.ESBStatus, response.StatusCode)
	copyResponse(w, response.Header, response.StatusCode, responseBody, requestID)
}

func (h *Handler) requestAlreadySucceeded(ctx context.Context, systemCode, requestID string) (bool, error) {
	if h.auditRepo == nil {
		return false, errors.New("audit repository unavailable")
	}
	return h.auditRepo.ExistsSuccessfulRequest(ctx, systemCode, requestID)
}

func (h *Handler) reject(w http.ResponseWriter, r *http.Request, call *esb.CallLog, status int, code, message string) {
	h.insertAudit(r.Context(), call)
	h.cfg.Logger.Warn("request rejected", append(h.logFields(r.Context(), call), "error", call.ErrorMsg)...)
	recordReject(code)
	writeErrorResponse(w, status, code, message, call.RequestID)
}

func (h *Handler) insertAudit(ctx context.Context, call *esb.CallLog) error {
	if h.auditRepo == nil {
		err := errors.New("audit repository unavailable")
		h.cfg.Logger.Error("audit write failed", append(h.logFields(ctx, call), "error", err)...)
		recordAuditError()
		return err
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if _, err := h.auditRepo.Insert(auditCtx, call); err != nil {
		h.cfg.Logger.Error("audit write failed", append(h.logFields(auditCtx, call), "error", err)...)
		recordAuditError()
		return err
	}
	return nil
}

func (h *Handler) logFields(ctx context.Context, call *esb.CallLog) []any {
	traceID := ""
	if h.cfg.TraceIDFromContext != nil && ctx != nil {
		traceID = h.cfg.TraceIDFromContext(ctx)
	}
	return []any{
		"request_id", call.RequestID,
		"trace_id", traceID,
		"system_code", call.SystemCode,
		"service_id", call.ServiceID,
	}
}

func writeErrorResponse(w http.ResponseWriter, status int, code, message, requestID string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-ESB-Request-Id", requestID)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code": code, "message": message, "request_id": requestID,
	})
}

func serviceTimeout(serviceMS, maxMS int) time.Duration {
	if maxMS <= 0 {
		maxMS = 30000
	}
	if serviceMS <= 0 {
		serviceMS = 10000
	}
	if serviceMS > maxMS {
		serviceMS = maxMS
	}
	return time.Duration(serviceMS) * time.Millisecond
}

func cloneValues(values url.Values) map[string][]string {
	out := make(map[string][]string, len(values))
	for key, value := range values {
		out[key] = append([]string(nil), value...)
	}
	return out
}

// truncateRunes returns s cut to at most max runes without splitting a
// multi-byte UTF-8 sequence.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	count := 0
	for index := range s {
		if count == max {
			return s[:index]
		}
		count++
	}
	return s
}

// maxErrorMsgRunes bounds audit error messages so an oversized value — for
// example a *url.Error carrying a very long URL — can never exceed the
// esb_call_log.error_msg TEXT column and drop the audit row with a 1406.
const maxErrorMsgRunes = 512

// truncateErrorMsg cuts an audit error message to maxErrorMsgRunes runes and
// appends a visible marker when truncation happened.
func truncateErrorMsg(s string) string {
	if utf8.RuneCountInString(s) <= maxErrorMsgRunes {
		return s
	}
	return truncateRunes(s, maxErrorMsgRunes) + "...[truncated]"
}

func readLimited(body io.Reader, limit int64) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if int64(len(data)) > limit {
		return data[:limit], true, err
	}
	return data, false, err
}
