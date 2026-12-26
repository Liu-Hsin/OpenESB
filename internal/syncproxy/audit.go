package syncproxy

import (
	"encoding/base64"
	"net/http"
	"strings"
	"unicode/utf8"
)

func auditHeaders(header http.Header, sensitive []string) map[string]string {
	if sensitive == nil {
		sensitive = defaultSensitiveHeaders
	}
	result := make(map[string]string, len(header))
	for name, values := range header {
		value := strings.Join(values, ", ")
		for _, secret := range sensitive {
			if strings.EqualFold(name, secret) {
				value = "***"
				break
			}
		}
		result[name] = value
	}
	return result
}

func encodeBody(body []byte) string {
	if isText(body) {
		return string(body)
	}
	return "base64:" + base64.StdEncoding.EncodeToString(body)
}

func decodeBody(body string) ([]byte, error) {
	if strings.HasPrefix(body, "base64:") {
		return base64.StdEncoding.DecodeString(strings.TrimPrefix(body, "base64:"))
	}
	return []byte(body), nil
}

func isText(body []byte) bool {
	if !utf8.Valid(body) {
		return false
	}
	for _, value := range body {
		if value < 0x20 && value != '\n' && value != '\r' && value != '\t' {
			return false
		}
		if value == 0x7f {
			return false
		}
	}
	return true
}
