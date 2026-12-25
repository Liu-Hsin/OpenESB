package gateway

import (
	"strconv"
	"testing"
	"time"
)

func TestAuthenticateValidAndExpiredSignature(t *testing.T) {
	now := time.Now()
	body := []byte(`{"target_url":"https://example.test"}`)
	timestamp := fmtInt64(now.UnixMilli())
	ingress := NewIngress(IngressConfig{APIKeys: map[string]string{"key": "secret"}}, nil)
	signature := sign("secret", timestamp, body)
	if !ingress.authenticate("key", timestamp, signature, body, now) {
		t.Fatal("valid signature was rejected")
	}
	if ingress.authenticate("key", timestamp, sign("wrong", timestamp, body), body, now) {
		t.Fatal("signature with wrong secret was accepted")
	}
	old := fmtInt64(now.Add(-authWindow - time.Millisecond).UnixMilli())
	if ingress.authenticate("key", old, sign("secret", old, body), body, now) {
		t.Fatal("expired signature was accepted")
	}
}

func fmtInt64(value int64) string {
	return strconv.FormatInt(value, 10)
}
