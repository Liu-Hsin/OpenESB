package admin

import (
	"container/list"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// LoginMaxFailuresEnv overrides the number of failed attempts allowed per
	// (client IP, username) pair within a window.
	LoginMaxFailuresEnv = "ESB_LOGIN_MAX_FAILURES"
	// LoginWindowSecEnv overrides the length of the failure window in seconds.
	LoginWindowSecEnv = "ESB_LOGIN_WINDOW_SEC"
	// TrustedProxiesEnv lists comma separated CIDRs of proxies whose
	// X-Forwarded-For header may be consulted for the real client IP.
	TrustedProxiesEnv = "ESB_TRUSTED_PROXIES"

	defaultLoginMaxFailures = 5
	defaultLoginWindowSec   = 60
	loginLimiterCapacity    = 4096
)

type loginLimiterConfig struct {
	MaxFailures    int
	Window         time.Duration
	TrustedProxies []*net.IPNet
}

func defaultLoginLimiterConfig() loginLimiterConfig {
	return loginLimiterConfig{
		MaxFailures: defaultLoginMaxFailures,
		Window:      defaultLoginWindowSec * time.Second,
	}
}

// loginAttempt tracks consecutive failures for one (client IP, username) key.
type loginAttempt struct {
	key       string
	failures  int
	expiresAt time.Time
}

// loginLimiter bounds failed login attempts per (client IP, username). It is
// safe for concurrent use and keeps at most loginLimiterCapacity entries in an
// LRU list, discarding expired entries lazily on each operation.
type loginLimiter struct {
	mu          sync.Mutex
	maxFailures int
	window      time.Duration
	trusted     []*net.IPNet
	entries     map[string]*list.Element
	order       *list.List
}

func newLoginLimiter(cfg loginLimiterConfig) *loginLimiter {
	if cfg.MaxFailures < 1 {
		cfg.MaxFailures = defaultLoginMaxFailures
	}
	if cfg.Window <= 0 {
		cfg.Window = defaultLoginWindowSec * time.Second
	}
	return &loginLimiter{
		maxFailures: cfg.MaxFailures,
		window:      cfg.Window,
		trusted:     cfg.TrustedProxies,
		entries:     make(map[string]*list.Element),
		order:       list.New(),
	}
}

// loginLimiterFromEnv builds a limiter from the environment. Invalid values
// fall back to the documented defaults so a typo never disables protection.
func loginLimiterFromEnv() *loginLimiter {
	cfg := defaultLoginLimiterConfig()
	if raw := strings.TrimSpace(os.Getenv(LoginMaxFailuresEnv)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			cfg.MaxFailures = n
		} else {
			slog.Warn("invalid login limiter max failures; using default", "value", raw, "default", defaultLoginMaxFailures)
		}
	}
	if raw := strings.TrimSpace(os.Getenv(LoginWindowSecEnv)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			cfg.Window = time.Duration(n) * time.Second
		} else {
			slog.Warn("invalid login limiter window; using default", "value", raw, "default", defaultLoginWindowSec)
		}
	}
	if proxies, err := parseTrustedProxies(os.Getenv(TrustedProxiesEnv)); err != nil {
		slog.Warn("invalid trusted proxy CIDR ignored", "error", err)
	} else {
		cfg.TrustedProxies = proxies
	}
	return newLoginLimiter(cfg)
}

// parseTrustedProxies parses a comma separated list of CIDRs or plain IPs.
// Plain IPs are treated as single-host CIDRs. Invalid entries return an error.
func parseTrustedProxies(raw string) ([]*net.IPNet, error) {
	var result []*net.IPNet
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			_, cidr, err := net.ParseCIDR(item)
			if err != nil {
				return nil, err
			}
			result = append(result, cidr)
			continue
		}
		ip := net.ParseIP(item)
		if ip == nil {
			return nil, &net.ParseError{Type: "IP address", Text: item}
		}
		bits := 128
		if ip.To4() != nil {
			bits = 32
			ip = ip.To4()
		}
		result = append(result, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return result, nil
}

func (l *loginLimiter) isTrusted(ip net.IP) bool {
	for _, cidr := range l.trusted {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		return host
	}
	return strings.TrimSpace(remoteAddr)
}

// clientIP resolves the real client address. X-Forwarded-For is consulted only
// when the direct peer is a trusted proxy; in that case the rightmost
// non-trusted address is used, preventing forged leftmost entries from
// bypassing the limiter.
func (l *loginLimiter) clientIP(r *http.Request) string {
	peer := remoteHost(r.RemoteAddr)
	parsed := net.ParseIP(peer)
	if parsed == nil || !l.isTrusted(parsed) {
		return peer
	}
	var candidates []string
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				candidates = append(candidates, trimmed)
			}
		}
	}
	for i := len(candidates) - 1; i >= 0; i-- {
		candidateIP := net.ParseIP(candidates[i])
		if candidateIP == nil {
			// A malformed XFF entry means the header cannot be trusted.
			return parsed.String()
		}
		if !l.isTrusted(candidateIP) {
			return candidateIP.String()
		}
	}
	return parsed.String()
}

func loginKey(clientIP, username string) string {
	return clientIP + "|" + username
}

// blocked reports whether the key has reached the failure threshold and how
// many seconds remain until the window expires.
func (l *loginLimiter) blocked(clientIP, username string) (bool, int) {
	if l == nil {
		return false, 0
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	entry, ok := l.entries[loginKey(clientIP, username)]
	if !ok {
		return false, 0
	}
	attempt := entry.Value.(*loginAttempt)
	if attempt.failures < l.maxFailures {
		return false, 0
	}
	remaining := int(attempt.expiresAt.Sub(now).Seconds())
	if remaining < 1 {
		remaining = 1
	}
	l.order.MoveToFront(entry)
	return true, remaining
}

// recordFailure increments the failure count for one key, starting a fresh
// window on the first failure.
func (l *loginLimiter) recordFailure(clientIP, username string) {
	if l == nil {
		return
	}
	now := time.Now()
	key := loginKey(clientIP, username)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	if entry, ok := l.entries[key]; ok {
		attempt := entry.Value.(*loginAttempt)
		attempt.failures++
		l.order.MoveToFront(entry)
		return
	}
	for l.order.Len() >= loginLimiterCapacity {
		back := l.order.Back()
		if back == nil {
			break
		}
		l.remove(back)
	}
	attempt := &loginAttempt{key: key, failures: 1, expiresAt: now.Add(l.window)}
	l.entries[key] = l.order.PushFront(attempt)
}

// recordSuccess clears the failure count for a successful sign-in.
func (l *loginLimiter) recordSuccess(clientIP, username string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(time.Now())
	if entry, ok := l.entries[loginKey(clientIP, username)]; ok {
		l.remove(entry)
	}
}

func (l *loginLimiter) remove(entry *list.Element) {
	attempt := entry.Value.(*loginAttempt)
	l.order.Remove(entry)
	delete(l.entries, attempt.key)
}

func (l *loginLimiter) prune(now time.Time) {
	for elem := l.order.Back(); elem != nil; {
		prev := elem.Prev()
		attempt := elem.Value.(*loginAttempt)
		if !now.Before(attempt.expiresAt) {
			l.remove(elem)
		}
		elem = prev
	}
}
