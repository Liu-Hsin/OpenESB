package gateway

import (
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/contract"
)

const maxMessageBody = 1 << 20

var errInvalidTarget = errors.New("target URL is not allowed")

func validateTarget(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errInvalidTarget
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") ||
		host == "metadata" || host == "metadata.google.internal" {
		return nil, errInvalidTarget
	}
	if ip := net.ParseIP(host); ip != nil {
		ipv4 := ip.To4()
		if (ipv4 != nil && (ipv4.IsPrivate() || ipv4.IsLoopback() || ipv4.IsLinkLocalUnicast() ||
			ipv4.IsUnspecified() || ipv4.IsMulticast())) ||
			(ipv4 == nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
				ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast())) {
			return nil, errInvalidTarget
		}
	}
	return u, nil
}

func decodeMessageBody(encoded string) ([]byte, error) {
	body, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(body) > maxMessageBody {
		return nil, contract.ErrInvalidParam
	}
	return body, nil
}

func validateMethod(method string) (string, error) {
	method = strings.ToUpper(method)
	switch method {
	case "GET", "POST", "PUT", "DELETE", "PATCH":
		return method, nil
	default:
		return "", contract.ErrInvalidParam
	}
}

func validateHeaders(headers map[string]string) error {
	if len(headers) > 32 {
		return contract.ErrInvalidParam
	}
	seen := make(map[string]struct{}, len(headers))
	for name, value := range headers {
		if !validHeaderName(name) || !utf8.ValidString(value) || strings.ContainsAny(value, "\r\n\x00") {
			return contract.ErrInvalidParam
		}
		lowerName := strings.ToLower(name)
		if _, ok := seen[lowerName]; ok {
			return contract.ErrInvalidParam
		}
		seen[lowerName] = struct{}{}
		switch lowerName {
		case "host", "content-length", "connection", "x-api-key", "x-signature",
			"proxy-connection", "keep-alive", "transfer-encoding", "upgrade", "trailer":
			return contract.ErrInvalidParam
		}
	}
	return nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func validateRequest(input messageRequest) (*contract.Message, error) {
	if len(input.IdempotencyKey) > 256 {
		return nil, contract.ErrInvalidParam
	}
	if _, err := validateTarget(input.TargetURL); err != nil {
		return nil, contract.ErrInvalidParam
	}
	method, err := validateMethod(input.Method)
	if err != nil {
		return nil, err
	}
	if err := validateHeaders(input.Headers); err != nil {
		return nil, err
	}
	body, err := decodeMessageBody(input.Body)
	if err != nil {
		return nil, err
	}
	maxAttempts := input.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 5
	}
	if maxAttempts < 1 || maxAttempts > 20 {
		return nil, contract.ErrInvalidParam
	}
	headers := make(map[string]string, len(input.Headers)+1)
	for key, value := range input.Headers {
		headers[key] = value
	}
	return &contract.Message{
		IdempotencyKey: input.IdempotencyKey,
		TargetURL:      input.TargetURL,
		Method:         method,
		Headers:        headers,
		Body:           body,
		MaxAttempts:    maxAttempts,
	}, nil
}
