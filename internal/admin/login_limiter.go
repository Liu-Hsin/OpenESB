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
	// defaultUsernameMaxFailures caps failures for one username across every
	// client IP within the window. It is the second line of defense against
	// distributed password spraying when attackers rotate source addresses.
	defaultUsernameMaxFailures = 20
	// defaultPerIPMaxFailures caps failures from one client IP across every
	// username within the window.
	defaultPerIPMaxFailures = 50
	// trustedProxiesDisabled is the ESB_TRUSTED_PROXIES value that explicitly
	// disables X-Forwarded-For handling (trust no proxy at all).
	trustedProxiesDisabled = "none"
)

type loginLimiterConfig struct {
	MaxFailures    int
	Window         time.Duration
	TrustedProxies []*net.IPNet
	// UsernameMaxFailures caps failures for one username across all IPs.
	// Values below 1 fall back to defaultUsernameMaxFailures.
	UsernameMaxFailures int
	// PerIPMaxFailures caps failures for one client IP across all usernames.
	// Values below 1 fall back to defaultPerIPMaxFailures.
	PerIPMaxFailures int
}

func defaultLoginLimiterConfig() loginLimiterConfig {
	return loginLimiterConfig{
		MaxFailures:         defaultLoginMaxFailures,
		Window:              defaultLoginWindowSec * time.Second,
		UsernameMaxFailures: defaultUsernameMaxFailures,
		PerIPMaxFailures:    defaultPerIPMaxFailures,
	}
}

// loginAttempt tracks consecutive failures for one limiter key. Each key
// carries its own threshold: the (client IP, username) pair uses maxFailures,
// while the cross-IP username and cross-username IP aggregates use the
// second-line thresholds.
type loginAttempt struct {
	key       string
	failures  int
	threshold int
	expiresAt time.Time
}

// loginLimiter bounds failed login attempts per (client IP, username). It is
// safe for concurrent use and keeps at most loginLimiterCapacity entries in an
// LRU list, discarding expired entries lazily on each operation.
type loginLimiter struct {
	mu                  sync.Mutex
	maxFailures         int
	usernameMaxFailures int
	ipMaxFailures       int
	window              time.Duration
	trusted             []*net.IPNet
	entries             map[string]*list.Element
	order               *list.List
}

func newLoginLimiter(cfg loginLimiterConfig) *loginLimiter {
	if cfg.MaxFailures < 1 {
		cfg.MaxFailures = defaultLoginMaxFailures
	}
	if cfg.Window <= 0 {
		cfg.Window = defaultLoginWindowSec * time.Second
	}
	if cfg.UsernameMaxFailures < 1 {
		cfg.UsernameMaxFailures = defaultUsernameMaxFailures
	}
	if cfg.PerIPMaxFailures < 1 {
		cfg.PerIPMaxFailures = defaultPerIPMaxFailures
	}
	return &loginLimiter{
		maxFailures:         cfg.MaxFailures,
		usernameMaxFailures: cfg.UsernameMaxFailures,
		ipMaxFailures:       cfg.PerIPMaxFailures,
		window:              cfg.Window,
		trusted:             cfg.TrustedProxies,
		entries:             make(map[string]*list.Element),
		order:               list.New(),
	}
}

// loopbackTrustedProxies returns the default trusted proxy list. esb-web
// reverse-proxies the management console over loopback and sets
// X-Forwarded-For; trusting loopback by default keeps the real client IP in
// the limiter key without any extra configuration. Peers from any other
// address never get their X-Forwarded-For header consulted.
func loopbackTrustedProxies() []*net.IPNet {
	proxies, _ := parseTrustedProxies("127.0.0.1/32, ::1/128")
	return proxies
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
	// ESB_TRUSTED_PROXIES semantics:
	//   - unset/empty: trust loopback only (127.0.0.1/32 and ::1/128), so an
	//     esb-web reverse proxy on the same host has its X-Forwarded-For
	//     honored while direct remote clients cannot spoof it;
	//   - "none": never trust X-Forwarded-For;
	//   - anything else: parse as comma separated CIDRs / plain IPs. Invalid
	//     values fall back to the loopback default so a typo never disables
	//     proxy awareness entirely.
	rawProxies := strings.TrimSpace(os.Getenv(TrustedProxiesEnv))
	switch {
	case rawProxies == "":
		cfg.TrustedProxies = loopbackTrustedProxies()
	case strings.EqualFold(rawProxies, trustedProxiesDisabled):
		cfg.TrustedProxies = nil
	default:
		proxies, err := parseTrustedProxies(rawProxies)
		if err != nil {
			slog.Warn("invalid trusted proxy CIDR ignored; using loopback default", "error", err)
			cfg.TrustedProxies = loopbackTrustedProxies()
		} else {
			cfg.TrustedProxies = proxies
		}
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

// loginKey identifies the primary (client IP, username) bucket.
func loginKey(clientIP, username string) string {
	return "pair|" + clientIP + "|" + username
}

// usernameKey identifies the cross-IP aggregate bucket for one username.
func usernameKey(username string) string {
	return "user|" + username
}

// ipKey identifies the cross-username aggregate bucket for one client IP.
func ipKey(clientIP string) string {
	return "ip|" + clientIP
}

// blocked reports whether any applicable key has reached its failure
// threshold and how many seconds remain until the window expires.
func (l *loginLimiter) blocked(clientIP, username string) (bool, int) {
	if l == nil {
		return false, 0
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	keys := make([]string, 0, 3)
	keys = append(keys, loginKey(clientIP, username))
	if username != "" {
		keys = append(keys, usernameKey(username))
	}
	if clientIP != "" {
		keys = append(keys, ipKey(clientIP))
	}
	remaining := 0
	for _, key := range keys {
		entry, ok := l.entries[key]
		if !ok {
			continue
		}
		attempt := entry.Value.(*loginAttempt)
		if attempt.failures < attempt.threshold {
			continue
		}
		seconds := int(attempt.expiresAt.Sub(now).Seconds())
		if seconds < 1 {
			seconds = 1
		}
		if seconds > remaining {
			remaining = seconds
		}
		l.order.MoveToFront(entry)
	}
	if remaining > 0 {
		return true, remaining
	}
	return false, 0
}

// recordFailure increments the failure counts of the (client IP, username)
// pair and of the two second-line aggregates (per username across all IPs and
// per IP across all usernames). Each key starts a fresh window on its first
// failure.
func (l *loginLimiter) recordFailure(clientIP, username string) {
	if l == nil {
		return
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	l.bump(loginKey(clientIP, username), l.maxFailures, now)
	if username != "" {
		l.bump(usernameKey(username), l.usernameMaxFailures, now)
	}
	if clientIP != "" {
		l.bump(ipKey(clientIP), l.ipMaxFailures, now)
	}
}

func (l *loginLimiter) bump(key string, threshold int, now time.Time) {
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
	attempt := &loginAttempt{key: key, failures: 1, threshold: threshold, expiresAt: now.Add(l.window)}
	l.entries[key] = l.order.PushFront(attempt)
}

// recordSuccess clears the failure count for a successful sign-in. The
// per-username aggregate is cleared as well because the legitimate owner
// proved control of the credentials; the per-IP aggregate is deliberately
// kept so one valid account cannot be used to reset an IP's failure budget.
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
	if username != "" {
		if entry, ok := l.entries[usernameKey(username)]; ok {
			l.remove(entry)
		}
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
