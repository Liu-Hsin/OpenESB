package syncproxy

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"strings"
)

const (
	auditMaskFieldsEnv        = "ESB_AUDIT_MASK_FIELDS"
	defaultAuditMaskFieldsCSV = "password,token,secret,api_key,card_no,id_card,mobile,phone"
	auditMaskValue            = "***"
)

// auditMaskFieldsFromEnv parses the comma-separated field names configured by
// ESB_AUDIT_MASK_FIELDS. An explicitly empty value disables field masking.
func auditMaskFieldsFromEnv() []string {
	raw, ok := os.LookupEnv(auditMaskFieldsEnv)
	if !ok {
		raw = defaultAuditMaskFieldsCSV
	}
	return parseAuditMaskFields(raw)
}

func parseAuditMaskFields(raw string) []string {
	fields := make([]string, 0)
	for _, item := range strings.Split(raw, ",") {
		if name := strings.ToLower(strings.TrimSpace(item)); name != "" {
			fields = append(fields, name)
		}
	}
	return fields
}

func isJSONContentType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if ct == "" {
		return true
	}
	return strings.Contains(ct, "json")
}

// maskAuditBody recursively masks sensitive JSON fields with "***".
// Non-JSON payloads, malformed JSON, and JSON without sensitive fields are
// returned unchanged so existing audit records keep their exact bytes.
func maskAuditBody(body []byte, fields []string, contentType string) []byte {
	if len(body) == 0 || len(fields) == 0 || !isJSONContentType(contentType) {
		return body
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return body
	}
	// Fast pre-filter: a sensitive key can only match without JSON unescaping
	// when its lowercase field substring appears somewhere in the lowercased
	// body. Payloads containing backslash escapes (such as "password")
	// must bypass the pre-filter and go through full JSON decoding, otherwise
	// escaped sensitive keys would evade masking. field substrings are already
	// lowercase via parseAuditMaskFields; ToLower keeps direct callers safe.
	lowerBody := strings.ToLower(string(body))
	if strings.IndexByte(lowerBody, '\\') < 0 {
		hasCandidate := false
		for _, field := range fields {
			if field != "" && strings.Contains(lowerBody, strings.ToLower(field)) {
				hasCandidate = true
				break
			}
		}
		if !hasCandidate {
			return body
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return body
	}
	// Ensure the payload is a single JSON value with no trailing garbage.
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return body
	}
	masked, changed := maskJSONValue(parsed, fields)
	if !changed {
		return body
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(masked); err != nil {
		return body
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// maskAuditParams copies URL query values for audit storage and replaces the
// values of every parameter whose name matches a configured mask field with
// "***". The input values are never modified.
func maskAuditParams(values url.Values, fields []string) url.Values {
	out := make(url.Values, len(values))
	for key, list := range values {
		if matchesAuditMaskField(key, fields) {
			out[key] = []string{auditMaskValue}
			continue
		}
		out[key] = append([]string(nil), list...)
	}
	return out
}

func maskJSONValue(value any, fields []string) (any, bool) {
	switch typed := value.(type) {
	case map[string]any:
		changed := false
		for key, child := range typed {
			if matchesAuditMaskField(key, fields) {
				if typed[key] != auditMaskValue {
					typed[key] = auditMaskValue
					changed = true
				}
				continue
			}
			maskedChild, childChanged := maskJSONValue(child, fields)
			if childChanged {
				typed[key] = maskedChild
				changed = true
			}
		}
		return typed, changed
	case []any:
		changed := false
		for index, child := range typed {
			maskedChild, childChanged := maskJSONValue(child, fields)
			if childChanged {
				typed[index] = maskedChild
				changed = true
			}
		}
		return typed, changed
	default:
		return value, false
	}
}

// matchesAuditMaskField matches case-insensitively against field names and
// common composite names (e.g. "token" also masks "access_token").
func matchesAuditMaskField(key string, fields []string) bool {
	lowerKey := strings.ToLower(key)
	for _, field := range fields {
		if field != "" && strings.Contains(lowerKey, field) {
			return true
		}
	}
	return false
}
