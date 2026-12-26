package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

func loginAttemptRequest(handler http.Handler, remoteAddr, username, secret, xff string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, username, secret)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(body))
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertTooManyAttempts(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s, want 429", rec.Code, rec.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["code"] != "TOO_MANY_ATTEMPTS" {
		t.Fatalf("code=%q, want TOO_MANY_ATTEMPTS", payload["code"])
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header")
	}
	if seconds, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || seconds < 1 || seconds > defaultLoginWindowSec {
		t.Fatalf("invalid Retry-After: %q", rec.Header().Get("Retry-After"))
	}
}

func TestLoginLimiterThresholdAndIsolation(t *testing.T) {
	t.Setenv(LoginMaxFailuresEnv, "5")
	t.Setenv(LoginWindowSecEnv, "60")
	t.Setenv(TrustedProxiesEnv, "")

	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "correct-secret", esb.RoleAdmin, true)
	handler := accountHandler(repo)

	for i := 1; i <= 5; i++ {
		rec := loginAttemptRequest(handler, "192.0.2.10:4000", "alice", "wrong", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d body=%s, want 401", i, rec.Code, rec.Body.String())
		}
	}
	assertTooManyAttempts(t, loginAttemptRequest(handler, "192.0.2.10:4000", "alice", "correct-secret", ""))

	// Different username and different IP are not affected.
	if rec := loginAttemptRequest(handler, "192.0.2.10:4000", "bob", "wrong", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("other username blocked: %d", rec.Code)
	}
	if rec := loginAttemptRequest(handler, "192.0.2.11:4000", "alice", "correct-secret", ""); rec.Code != http.StatusOK {
		t.Fatalf("other IP blocked: %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLoginLimiterSuccessClearsFailures(t *testing.T) {
	t.Setenv(LoginMaxFailuresEnv, "3")
	t.Setenv(LoginWindowSecEnv, "60")
	t.Setenv(TrustedProxiesEnv, "")

	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "correct-secret", esb.RoleAdmin, true)
	handler := accountHandler(repo)

	for i := 0; i < 2; i++ {
		if rec := loginAttemptRequest(handler, "192.0.2.20:4000", "alice", "wrong", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status=%d", i, rec.Code)
		}
	}
	if rec := loginAttemptRequest(handler, "192.0.2.20:4000", "alice", "correct-secret", ""); rec.Code != http.StatusOK {
		t.Fatalf("sign-in after failures = %d body=%s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 3; i++ {
		if rec := loginAttemptRequest(handler, "192.0.2.20:4000", "alice", "wrong", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("post-reset failure %d status=%d, counter was not cleared", i, rec.Code)
		}
	}
	assertTooManyAttempts(t, loginAttemptRequest(handler, "192.0.2.20:4000", "alice", "wrong", ""))
}

func TestLoginLimiterWindowExpires(t *testing.T) {
	t.Setenv(LoginMaxFailuresEnv, "2")
	t.Setenv(LoginWindowSecEnv, "1")
	t.Setenv(TrustedProxiesEnv, "")

	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "correct-secret", esb.RoleAdmin, true)
	handler := accountHandler(repo)

	for i := 0; i < 2; i++ {
		loginAttemptRequest(handler, "192.0.2.30:4000", "alice", "wrong", "")
	}
	assertTooManyAttempts(t, loginAttemptRequest(handler, "192.0.2.30:4000", "alice", "wrong", ""))
	time.Sleep(1100 * time.Millisecond)
	if rec := loginAttemptRequest(handler, "192.0.2.30:4000", "alice", "correct-secret", ""); rec.Code != http.StatusOK {
		t.Fatalf("window did not expire: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLoginLimiterTrustedProxyAndSpoofedForwardedFor(t *testing.T) {
	proxies, err := parseTrustedProxies("10.0.0.0/8, 192.168.1.5")
	if err != nil {
		t.Fatal(err)
	}
	limiter := newLoginLimiter(loginLimiterConfig{MaxFailures: 2, Window: time.Minute, TrustedProxies: proxies})

	tests := []struct {
		name       string
		remoteAddr string
		xff        string
		want       string
	}{
		{"trusted proxy picks rightmost non-trusted", "10.1.2.3:5555", "198.51.100.7, 203.0.113.9, 10.0.0.1", "203.0.113.9"},
		{"trusted plain IP proxy", "192.168.1.5:5555", "203.0.113.10, 192.168.1.5", "203.0.113.10"},
		{"untrusted peer ignores forged XFF", "198.51.100.7:5555", "203.0.113.11", "198.51.100.7"},
		{"all trusted XFF falls back to peer", "10.1.2.3:5555", "10.9.9.9, 192.168.1.5", "10.1.2.3"},
		{"malformed rightmost XFF falls back to peer", "10.1.2.3:5555", "203.0.113.12, not-an-ip", "10.1.2.3"},
		{"no proxy configured ignores XFF", "10.1.2.3:5555", "203.0.113.12", "10.1.2.3"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			active := limiter
			if tc.name == "no proxy configured ignores XFF" {
				active = newLoginLimiter(defaultLoginLimiterConfig())
			}
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := active.clientIP(req); got != tc.want {
				t.Fatalf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoginLimiterForgedForwardedForCannotBypassLimit(t *testing.T) {
	t.Setenv(LoginMaxFailuresEnv, "2")
	t.Setenv(LoginWindowSecEnv, "60")
	t.Setenv(TrustedProxiesEnv, "10.0.0.0/8")

	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "correct-secret", esb.RoleAdmin, true)
	handler := accountHandler(repo)

	// The real client is 203.0.113.50 behind trusted proxy 10.0.0.1.
	for i := 0; i < 2; i++ {
		rec := loginAttemptRequest(handler, "10.0.0.1:9000", "alice", "wrong",
			fmt.Sprintf("198.51.100.%d, 203.0.113.50, 10.0.0.1", i+1))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d", i, rec.Code)
		}
	}
	// Rotating a spoofed leftmost IP must not reset the real client's counter.
	assertTooManyAttempts(t, loginAttemptRequest(handler, "10.0.0.1:9000", "alice", "correct-secret",
		"198.51.100.99, 203.0.113.50, 10.0.0.1"))
}

func TestLoginLimiterLRUBoundAndExpiryCleanup(t *testing.T) {
	limiter := newLoginLimiter(loginLimiterConfig{
		MaxFailures: 5,
		Window:      20 * time.Millisecond,
	})
	for i := 0; i < loginLimiterCapacity+50; i++ {
		limiter.recordFailure("192.0.2.1", fmt.Sprintf("user-%d", i))
	}
	limiter.mu.Lock()
	count := limiter.order.Len()
	limiter.mu.Unlock()
	if count > loginLimiterCapacity {
		t.Fatalf("LRU size = %d, exceeds %d", count, loginLimiterCapacity)
	}
	if blocked, _ := limiter.blocked("192.0.2.1", "user-0"); blocked {
		t.Fatal("oldest entry was not evicted by LRU")
	}
	time.Sleep(30 * time.Millisecond)
	limiter.mu.Lock()
	limiter.prune(time.Now())
	remaining := limiter.order.Len()
	limiter.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expired entries were not cleaned up: %d remaining", remaining)
	}
}

func TestParseTrustedProxiesRejectsInvalidCIDR(t *testing.T) {
	if _, err := parseTrustedProxies("10.0.0.0/8, not-a-cidr"); err == nil {
		t.Fatal("invalid CIDR was accepted")
	}
	proxies, err := parseTrustedProxies("10.0.0.0/8, , 192.0.2.1")
	if err != nil || len(proxies) != 2 {
		t.Fatalf("parseTrustedProxies = %v, %v", proxies, err)
	}
}
