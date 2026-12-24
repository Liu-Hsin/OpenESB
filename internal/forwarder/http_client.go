package forwarder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

type deliveryResult struct {
	success   bool
	retryable bool
	code      string
	status    int
	err       error
}

type httpForwarder struct {
	hosts *hostPool
	cfg   ForwarderConfig
}

func (h *httpForwarder) deliver(ctx context.Context, msg *contract.Message) deliveryResult {
	start := time.Now()
	target, err := parseTarget(msg.TargetURL)
	if err != nil {
		result := deliveryResult{code: "4xx", err: err}
		recordForward("invalid", result.code, time.Since(start).Seconds())
		return result
	}
	requestCtx, cancel := context.WithTimeout(ctx, h.cfg.TotalTimeout)
	defer cancel()
	lease, err := h.hosts.acquire(requestCtx, msg.TargetURL)
	if err != nil {
		if errors.Is(err, ErrCircuitOpen) {
			result := deliveryResult{retryable: true, code: "circuit_open", err: err}
			recordForward(strings.ToLower(target.Host), result.code, time.Since(start).Seconds())
			return result
		}
		if isTimeout(err) {
			result := deliveryResult{retryable: true, code: "timeout", err: err}
			recordForward(strings.ToLower(target.Host), result.code, time.Since(start).Seconds())
			return result
		}
		result := deliveryResult{retryable: true, code: "timeout", err: err}
		recordForward(strings.ToLower(target.Host), result.code, time.Since(start).Seconds())
		return result
	}
	result := h.doRequest(requestCtx, lease.client.client, target, msg)
	lease.release(result.success)
	recordForward(strings.ToLower(target.Host), result.code, time.Since(start).Seconds())
	return result
}

func (h *httpForwarder) doRequest(
	ctx context.Context,
	client *http.Client,
	target *url.URL,
	msg *contract.Message,
) deliveryResult {
	request, err := http.NewRequestWithContext(ctx, msg.Method, target.String(), bytes.NewReader(msg.Body))
	if err != nil {
		return deliveryResult{retryable: false, code: "4xx", err: fmt.Errorf("create outbound request: %w", err)}
	}
	for name, value := range msg.Headers {
		if allowedHeader(name) {
			request.Header.Set(name, value)
		}
	}
	traceID := msg.Headers["X-Trace-Id"]
	request.Header.Set("X-Trace-Id", traceID)
	request.Header.Set("X-Message-Id", msg.ID)
	request.Header.Set("X-Attempt", attemptLabel(msg.Attempt))

	response, err := client.Do(request)
	if err != nil {
		if isTimeout(err) {
			return deliveryResult{retryable: true, code: "timeout", err: err}
		}
		return deliveryResult{retryable: true, code: "5xx", err: err}
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(response.Body, h.cfg.MaxResponseBytes+1))
	if readErr != nil {
		return deliveryResult{
			retryable: true, code: statusCode(response.StatusCode),
			status: response.StatusCode, err: fmt.Errorf("read downstream response: %w", readErr),
		}
	}
	if int64(len(body)) > h.cfg.MaxResponseBytes {
		return deliveryResult{
			retryable: true, code: statusCode(response.StatusCode),
			status: response.StatusCode, err: errors.New("downstream response exceeded configured limit"),
		}
	}
	code := statusCode(response.StatusCode)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return deliveryResult{success: true, code: code, status: response.StatusCode}
	}
	if response.StatusCode == http.StatusRequestTimeout ||
		response.StatusCode == http.StatusTooManyRequests ||
		response.StatusCode >= 500 {
		return deliveryResult{
			retryable: true, code: code, status: response.StatusCode,
			err: fmt.Errorf("downstream returned HTTP %d", response.StatusCode),
		}
	}
	if response.StatusCode >= 400 && response.StatusCode < 500 {
		return deliveryResult{
			retryable: false, code: code, status: response.StatusCode,
			err: fmt.Errorf("downstream returned HTTP %d", response.StatusCode),
		}
	}
	return deliveryResult{
		retryable: true, code: code, status: response.StatusCode,
		err: fmt.Errorf("downstream returned unexpected HTTP %d", response.StatusCode),
	}
}

func allowedHeader(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "host", "connection", "content-length", "transfer-encoding",
		"proxy-authorization", "x-api-key", "x-signature", "x-timestamp",
		"x-trace-id", "x-message-id", "x-attempt":
		return false
	}
	switch lower {
	case "accept", "accept-language", "authorization", "cache-control",
		"content-type", "if-match", "if-none-match", "user-agent":
		return true
	}
	return strings.HasPrefix(lower, "x-")
}

func statusCode(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500 && status < 600:
		return "5xx"
	default:
		return "4xx"
	}
}

func isTimeout(err error) bool {
	var netErr interface{ Timeout() bool }
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
}
