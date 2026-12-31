package syncproxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func requiredHeaders(values map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/Esb/Service/A", nil)
	for name, value := range values {
		r.Header.Set(name, value)
	}
	return r
}

func TestValidateRequiredHeadersAcceptsPlainValues(t *testing.T) {
	r := requiredHeaders(map[string]string{
		"X-ESB-System-Name": "system-a",
		"X-ESB-Service-Id":  "svc-1",
		"X-ESB-Request-Id":  "req-1",
	})
	if err := validateRequiredHeaders(r.Header); err != nil {
		t.Fatalf("plain ASCII headers must pass: %v", err)
	}
}

func TestValidateRequiredHeadersRejectsInvalidUTF8(t *testing.T) {
	r := requiredHeaders(map[string]string{
		"X-ESB-System-Name": "bad\xff\xffvalue",
		"X-ESB-Service-Id":  "svc-1",
		"X-ESB-Request-Id":  "req-1",
	})
	err := validateRequiredHeaders(r.Header)
	if err == nil {
		t.Fatal("raw invalid UTF-8 bytes must be rejected")
	}
	if want := "header X-ESB-System-Name is not valid UTF-8"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
}

func TestValidateRequiredHeadersRejectsControlCharacters(t *testing.T) {
	for name, value := range map[string]string{
		"X-ESB-System-Name": "sys\ttab",
		"X-ESB-Service-Id":  "svc\x01one",
		"X-ESB-Request-Id":  "req\x7f-del",
	} {
		r := requiredHeaders(map[string]string{
			"X-ESB-System-Name": "system-a",
			"X-ESB-Service-Id":  "svc-1",
			"X-ESB-Request-Id":  "req-1",
		})
		r.Header.Set(name, value)
		err := validateRequiredHeaders(r.Header)
		if err == nil {
			t.Fatalf("header %s with control character %q must be rejected", name, value)
		}
		if want := "header " + name + " contains control characters"; err.Error() != want {
			t.Fatalf("err = %q, want %q", err.Error(), want)
		}
	}
}

func TestValidateRequiredHeadersRejectsC1RangeRunes(t *testing.T) {
	r := requiredHeaders(map[string]string{
		"X-ESB-System-Name": "sys\u0085nextline",
		"X-ESB-Service-Id":  "svc-1",
		"X-ESB-Request-Id":  "req-1",
	})
	err := validateRequiredHeaders(r.Header)
	if err == nil || err.Error() != "header X-ESB-System-Name contains control characters" {
		t.Fatalf("C1 rune must be rejected, got %v", err)
	}
}

func TestValidateRequiredHeadersRejectsFourByteRunes(t *testing.T) {
	// Emoji are valid UTF-8 but need four bytes, exceeding the utf8mb3
	// charset of the audit tables; they must be rejected with 400 instead of
	// failing the audit insert with MySQL error 1366.
	r := requiredHeaders(map[string]string{
		"X-ESB-System-Name": "sys😀name",
		"X-ESB-Service-Id":  "svc-1",
		"X-ESB-Request-Id":  "req-1",
	})
	err := validateRequiredHeaders(r.Header)
	if err == nil || err.Error() != "header X-ESB-System-Name contains four-byte UTF-8 characters" {
		t.Fatalf("emoji must be rejected, got %v", err)
	}
}

func TestValidateRequiredHeadersStillEnforcesLengthLimit(t *testing.T) {
	r := requiredHeaders(map[string]string{
		"X-ESB-System-Name": strings.Repeat("a", 129),
		"X-ESB-Service-Id":  "svc-1",
		"X-ESB-Request-Id":  "req-1",
	})
	if err := validateRequiredHeaders(r.Header); err == nil ||
		err.Error() != "header X-ESB-System-Name exceeds 128 characters" {
		t.Fatalf("129-char header must still be rejected, got %v", err)
	}
}
