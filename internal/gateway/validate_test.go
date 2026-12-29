package gateway

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestValidateTargetRejectsPrivateAndLocalAddresses(t *testing.T) {
	for _, target := range []string{
		"http://localhost/cb",
		"https://service.local/hook",
		"http://10.1.2.3/",
		"http://172.20.1.1/",
		"http://192.168.1.2/",
		"http://127.0.0.1/",
		"http://169.254.169.254/latest",
		"http://100.64.0.1/",
		"http://100.100.100.200/",
		"http://[::1]/",
	} {
		if _, err := validateTarget(target); err == nil {
			t.Errorf("validateTarget(%q) accepted a local address", target)
		}
	}
	if _, err := validateTarget("https://api.example.test/v1"); err != nil {
		t.Fatalf("valid public target rejected: %v", err)
	}
}

func TestValidateRequestLimitsAndHeaders(t *testing.T) {
	base := messageRequest{TargetURL: "https://api.example.test", Method: "post", Body: base64.StdEncoding.EncodeToString([]byte("ok"))}
	if msg, err := validateRequest(base); err != nil || msg.Method != "POST" {
		t.Fatalf("valid request message=%v err=%v", msg, err)
	}
	base.Method = "TRACE"
	if _, err := validateRequest(base); err == nil {
		t.Fatal("unsupported method was accepted")
	}
	base.Method = "POST"
	base.Headers = map[string]string{"Host": "internal"}
	if _, err := validateRequest(base); err == nil {
		t.Fatal("Host header was accepted")
	}
	base.Headers = map[string]string{"X-Bad": strings.Repeat("x", 1)}
	base.Body = base64.StdEncoding.EncodeToString(make([]byte, maxMessageBody+1))
	if _, err := validateRequest(base); err == nil {
		t.Fatal("oversized decoded body was accepted")
	}
}
