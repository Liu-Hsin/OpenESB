package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openesb/forwardmq/internal/syncproxy"
	"github.com/openesb/forwardmq/pkg/esb"
)

// HTTPRetryer delegates manual retries to esb-proxy over the internal channel.
type HTTPRetryer struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

func NewHTTPRetryer(baseURL, token string) *HTTPRetryer {
	return &HTTPRetryer{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		Client: &http.Client{
			Timeout: 30 * time.Second,
			// Never follow redirects: X-Internal-Token must not be forwarded
			// to whatever host a redirect points at.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (r *HTTPRetryer) Retry(ctx context.Context, log *esb.CallLog) (*esb.CallLog, error) {
	if r.BaseURL == "" {
		return nil, fmt.Errorf("proxy base URL is required")
	}
	payload, err := json.Marshal(log)
	if err != nil {
		return nil, fmt.Errorf("encode retry request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.BaseURL+"/internal/retry", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build retry request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if r.Token != "" {
		req.Header.Set("X-Internal-Token", r.Token)
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call proxy retry: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		// Only expose the HTTP status; the proxy response body may contain
		// internal details and is never echoed to callers.
		if resp.StatusCode == http.StatusConflict && retryErrorCode(body) == "RETRY_NOT_ALLOWED" {
			return nil, fmt.Errorf("proxy retry returned HTTP %d: %w", resp.StatusCode, syncproxy.ErrMaskedRecordRetryRefused)
		}
		return nil, fmt.Errorf("proxy retry returned HTTP %d", resp.StatusCode)
	}
	var created esb.CallLog
	if err := json.Unmarshal(body, &created); err != nil {
		return nil, fmt.Errorf("decode retry response: %w", err)
	}
	return &created, nil
}

// retryErrorCode extracts only the machine-readable error code from a proxy
// error response; the rest of the body is ignored.
func retryErrorCode(body []byte) string {
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	return payload.Code
}
