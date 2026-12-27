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
		// Keep the second-line aggregate caps out of the way so this test
		// isolates the LRU bound of the per-key entries.
		UsernameMaxFailures: 1 << 30,
		PerIPMaxFailures:    1 << 30,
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

func TestLoginLimiterFromEnvDefaultsToLoopbackTrustedProxies(t *testing.T) {
	clientIPFor := func(limiter *loginLimiter, remoteAddr, xff string) string {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		return limiter.clientIP(req)
	}

	// Unset/empty ESB_TRUSTED_PROXIES trusts loopback proxies only, so the
	// esb-web reverse proxy's X-Forwarded-For is honored out of the box.
	t.Setenv(TrustedProxiesEnv, "")
	limiter := loginLimiterFromEnv()
	for _, tc := range []struct {
		name       string
		remoteAddr string
		xff        string
		want       string
	}{
		{"ipv4 loopback proxy", "127.0.0.1:9000", "203.0.113.7", "203.0.113.7"},
		{"ipv6 loopback proxy", "[::1]:9000", "203.0.113.8", "203.0.113.8"},
		{"remote peer cannot spoof xff", "198.51.100.4:9000", "203.0.113.9", "198.51.100.4"},
	} {
		if got := clientIPFor(limiter, tc.remoteAddr, tc.xff); got != tc.want {
			t.Errorf("%s: clientIP = %q, want %q", tc.name, got, tc.want)
		}
	}

	// "none" explicitly disables proxy trust, including loopback.
	t.Setenv(TrustedProxiesEnv, "none")
	limiter = loginLimiterFromEnv()
	if got := clientIPFor(limiter, "127.0.0.1:9000", "203.0.113.7"); got != "127.0.0.1" {
		t.Errorf("disabled trust: clientIP = %q, want 127.0.0.1", got)
	}

	// An explicit proxy list replaces the loopback default.
	t.Setenv(TrustedProxiesEnv, "10.0.0.0/8")
	limiter = loginLimiterFromEnv()
	if got := clientIPFor(limiter, "127.0.0.1:9000", "203.0.113.7"); got != "127.0.0.1" {
		t.Errorf("explicit list still trusted loopback: clientIP = %q", got)
	}
	if got := clientIPFor(limiter, "10.0.0.5:9000", "203.0.113.10"); got != "203.0.113.10" {
		t.Errorf("explicit list did not trust 10.0.0.0/8: clientIP = %q", got)
	}

	// Invalid env values fall back to the loopback default instead of
	// silently trusting nothing.
	t.Setenv(TrustedProxiesEnv, "not-a-cidr")
	limiter = loginLimiterFromEnv()
	if got := clientIPFor(limiter, "127.0.0.1:9000", "203.0.113.7"); got != "203.0.113.7" {
		t.Errorf("invalid env fallback: clientIP = %q, want 203.0.113.7", got)
	}
}

func TestLoginLimiterDefaultLoopbackTrustIsolatesReverseProxyClients(t *testing.T) {
	t.Setenv(LoginMaxFailuresEnv, "2")
	t.Setenv(LoginWindowSecEnv, "60")
	t.Setenv(TrustedProxiesEnv, "")

	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "correct-secret", esb.RoleAdmin, true)
	handler := accountHandler(repo)

	// One browser client behind the loopback esb-web proxy exhausts its bucket.
	for i := 0; i < 2; i++ {
		rec := loginAttemptRequest(handler, "127.0.0.1:9000", "alice", "wrong", "203.0.113.1")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status=%d", i, rec.Code)
		}
	}
	assertTooManyAttempts(t, loginAttemptRequest(handler, "127.0.0.1:9000", "alice", "correct-secret", "203.0.113.1"))

	// A different browser behind the same loopback proxy keeps its own
	// (client IP, username) bucket and can still sign in.
	rec := loginAttemptRequest(handler, "127.0.0.1:9000", "alice", "correct-secret", "203.0.113.2")
	if rec.Code != http.StatusOK {
		t.Fatalf("second reverse-proxied client was blocked: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLoginLimiterGlobalUsernameCapBlocksDistributedSpray(t *testing.T) {
	limiter := newLoginLimiter(loginLimiterConfig{MaxFailures: 5, Window: time.Minute})

	// 4 IPs * 5 failures each = 20 failures for the same username.
	for i := 0; i < 4; i++ {
		ip := fmt.Sprintf("192.0.2.%d", i+1)
		for j := 0; j < 5; j++ {
			limiter.recordFailure(ip, "alice")
		}
	}

	// A brand-new IP is blocked by the cross-IP username budget even though
	// its own (IP, username) counter is zero.
	blocked, retryAfter := limiter.blocked("198.51.100.200", "alice")
	if !blocked {
		t.Fatal("distributed username spraying was not blocked")
	}
	if retryAfter < 1 || retryAfter > defaultLoginWindowSec {
		t.Fatalf("Retry-After = %d, want 1..%d", retryAfter, defaultLoginWindowSec)
	}
	if blocked, _ := limiter.blocked("198.51.100.200", "bob"); blocked {
		t.Fatal("global username cap leaked to another username")
	}

	// A successful sign-in by the legitimate owner clears the username budget.
	limiter.recordSuccess("198.51.100.201", "alice")
	if blocked, _ := limiter.blocked("198.51.100.200", "alice"); blocked {
		t.Fatal("successful sign-in did not clear the username budget")
	}
}

func TestLoginLimiterPerIPCapBlocksUsernameRotation(t *testing.T) {
	limiter := newLoginLimiter(loginLimiterConfig{
		MaxFailures:         5,
		Window:              time.Minute,
		UsernameMaxFailures: 100,
	})

	// 50 failures from one IP spread over 50 distinct usernames.
	for i := 0; i < defaultPerIPMaxFailures; i++ {
		limiter.recordFailure("192.0.2.50", fmt.Sprintf("user-%d", i))
	}
	blocked, retryAfter := limiter.blocked("192.0.2.50", "fresh-user")
	if !blocked {
		t.Fatal("per-IP failure cap was not enforced for a fresh username")
	}
	if retryAfter < 1 || retryAfter > defaultLoginWindowSec {
		t.Fatalf("Retry-After = %d, want 1..%d", retryAfter, defaultLoginWindowSec)
	}
	if blocked, _ := limiter.blocked("192.0.2.51", "fresh-user"); blocked {
		t.Fatal("per-IP cap leaked to another IP")
	}
	limiter.mu.Lock()
	count := limiter.order.Len()
	limiter.mu.Unlock()
	if count > loginLimiterCapacity {
		t.Fatalf("limiter entries = %d, exceeds capacity %d", count, loginLimiterCapacity)
	}
}
