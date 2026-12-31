package syncproxy

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/netguard"
)

func validateRequiredHeaders(header mapHeader) error {
	for name, value := range map[string]string{
		"X-ESB-System-Name": strings.TrimSpace(headerValue(header, "X-ESB-System-Name")),
		"X-ESB-Service-Id":  strings.TrimSpace(headerValue(header, "X-ESB-Service-Id")),
		"X-ESB-Request-Id":  strings.TrimSpace(headerValue(header, "X-ESB-Request-Id")),
	} {
		if value == "" {
			return fmt.Errorf("required header %s is missing", name)
		}
		if len(value) > 128 {
			return fmt.Errorf("header %s exceeds 128 characters", name)
		}
		if !utf8.ValidString(value) {
			return fmt.Errorf("header %s is not valid UTF-8", name)
		}
		if hasControlCharacter(value) {
			return fmt.Errorf("header %s contains control characters", name)
		}
		if hasFourByteRune(value) {
			return fmt.Errorf("header %s contains four-byte UTF-8 characters", name)
		}
	}
	return nil
}

// hasControlCharacter reports whether value contains a C0 or C1 control rune
// or DEL. Such bytes — including tab — cannot be stored in a utf8mb3 column
// without corrupting audit rows, so callers reject them outright.
func hasControlCharacter(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
	}
	return false
}

// hasFourByteRune reports whether value contains a rune outside the BMP.
// Four-byte UTF-8 sequences (emoji and other astral runes) exceed the utf8mb3
// charset of the audit tables and would fail the audit insert with MySQL
// error 1366, so requests carrying them are rejected up front.
func hasFourByteRune(value string) bool {
	for _, r := range value {
		if r > 0xFFFF {
			return true
		}
	}
	return false
}

// rejectAbbreviatedHeaders reports the use of a header spelling the bus
// does not accept.
//
// The contract names three headers exactly: X-ESB-System-Name,
// X-ESB-Request-Id and X-ESB-Service-Id. Shorter or legacy spellings are
// refused with an explicit message so that a caller is told which header to
// use instead of being left with a confusing "missing" complaint.
func rejectAbbreviatedHeaders(header mapHeader) error {
	abbreviations := []struct {
		used   string
		expect string
	}{
		{"X-Request-Id", "X-ESB-Request-Id"},
		{"Request-Id", "X-ESB-Request-Id"},
		{"X-System-Name", "X-ESB-System-Name"},
		{"System-Name", "X-ESB-System-Name"},
		{"X-Service-Id", "X-ESB-Service-Id"},
		{"Service-Id", "X-ESB-Service-Id"},
	}
	for _, abbreviation := range abbreviations {
		if strings.TrimSpace(headerValue(header, abbreviation.used)) != "" {
			return fmt.Errorf("header %s is not supported; use %s instead",
				abbreviation.used, abbreviation.expect)
		}
	}
	return nil
}

type mapHeader interface {
	Get(string) string
}

func headerValue(header mapHeader, name string) string {
	return header.Get(name)
}

func serviceIDFromHeader(header mapHeader) string {
	return strings.TrimSpace(headerValue(header, "X-ESB-Service-Id"))
}

func systemCodeFromPath(path string) (string, error) {
	const prefix = "/Esb/Service/"
	if !strings.HasPrefix(path, prefix) {
		return "", errors.New("invalid forwarding path")
	}
	code := strings.TrimPrefix(path, prefix)
	if code == "" || len(code) > 128 || strings.Contains(code, "/") || code == "." || code == ".." {
		return "", errors.New("invalid system code")
	}
	return code, nil
}

func supportedMethod(method string) bool {
	switch method {
	case "GET", "POST", "PUT", "DELETE", "PATCH":
		return true
	default:
		return false
	}
}

// baselineHostPolicy is the always-on SSRF host policy applied by
// validateTarget. It is a package variable solely so the test suite can point
// forwarding requests at httptest loopback upstreams; production code never
// replaces it.
var baselineHostPolicy = validatePublicHost

// validateTarget enforces the baseline SSRF host policy on every call: the
// hostname blacklist (loopback, .local, cloud metadata) and the public-IP
// requirement for literal IPs (relaxed only by allowPrivateTarget for RFC
// 1918 / IPv6 ULA) always apply. The strict flag no longer gates this check —
// it only controls whether the dial layer (transportPool.DialContext) performs
// the deeper DNS-resolution and per-IP validation, so ESB_STRICT_SSRF=false
// still cannot admit loopback or metadata targets.
func validateTarget(raw string, strict, allowPrivateTarget bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("parse target URL: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" {
		return errors.New("target URL must be an http(s) URL with a host and no user information")
	}
	if err := baselineHostPolicy(u.Hostname(), allowPrivateTarget); err != nil {
		return err
	}
	return nil
}

// validatePublicHost delegates to the shared netguard policy so the admin API
// and the data plane accept exactly the same upstream targets.
func validatePublicHost(host string, allowPrivateTarget bool) error {
	return netguard.ValidateHost(host, allowPrivateTarget)
}

func isPublicIP(ip net.IP) bool {
	return netguard.IsPublicIP(ip)
}
