package forwarder

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openesb/forwardmq/internal/retry"
)

var ErrCircuitOpen = errors.New("target circuit is open")

type hostClient struct {
	transport *http.Transport
	client    *http.Client
	semaphore chan struct{}
	limiter   *tokenBucket
	breaker   *retry.CircuitBreaker
	lastUsed  atomic.Int64
}

type hostPool struct {
	mu      sync.RWMutex
	clients map[string]*hostClient
	cfg     ForwarderConfig
}

type tokenBucket struct {
	mu       sync.Mutex
	rate     float64
	capacity float64
	tokens   float64
	last     time.Time
}

type hostLease struct {
	client *hostClient
}

func newHostPool(cfg ForwarderConfig) *hostPool {
	return &hostPool{
		clients: make(map[string]*hostClient),
		cfg:     cfg,
	}
}

func (p *hostPool) get(target string) (*hostClient, error) {
	u, err := parseTarget(target)
	if err != nil {
		return nil, err
	}
	if p.cfg.StrictSSRF {
		if err := validatePublicTarget(u); err != nil {
			return nil, err
		}
	}
	key := strings.ToLower(u.Host)
	p.mu.RLock()
	client := p.clients[key]
	if client != nil {
		client.lastUsed.Store(time.Now().UnixNano())
		p.mu.RUnlock()
		return client, nil
	}
	p.mu.RUnlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	if client = p.clients[key]; client != nil {
		client.lastUsed.Store(time.Now().UnixNano())
		return client, nil
	}
	dialer := &net.Dialer{Timeout: p.cfg.ConnectTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		MaxIdleConnsPerHost:   p.cfg.HostConcurrency,
		MaxConnsPerHost:       p.cfg.HostConcurrency,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: p.cfg.ResponseHeaderTimeout,
	}
	if p.cfg.StrictSSRF {
		transport.Proxy = nil
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if ip := net.ParseIP(host); ip != nil {
				if !isPublicIP(ip) {
					return nil, fmt.Errorf("SSRF blocked: private target %s", host)
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, resolved := range ips {
				if !isPublicIP(resolved.IP) {
					continue
				}
				conn, dialErr := dialer.DialContext(ctx, network,
					net.JoinHostPort(resolved.IP.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("SSRF blocked: target %s resolved only to private addresses", host)
		}
	} else {
		transport.Proxy = http.ProxyFromEnvironment
	}
	client = &hostClient{
		transport: transport,
		semaphore: make(chan struct{}, p.cfg.HostConcurrency),
		limiter:   newTokenBucket(p.cfg.HostQPS),
		breaker: retry.NewCircuitBreaker(retry.CircuitConfig{
			Window: p.cfg.CircuitWindow, ErrorRate: p.cfg.CircuitErrorRate,
			MinSamples: p.cfg.CircuitMinSamples, Cooldown: p.cfg.CircuitCooldown,
			Probes: 3,
		}),
	}
	client.client = &http.Client{
		Transport: transport,
		Timeout:   p.cfg.TotalTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	client.lastUsed.Store(time.Now().UnixNano())
	p.clients[key] = client
	return client, nil
}

func (p *hostPool) acquire(ctx context.Context, target string) (*hostLease, error) {
	client, err := p.get(target)
	if err != nil {
		return nil, err
	}
	if !client.breaker.Allow() {
		return nil, ErrCircuitOpen
	}
	if err := client.limiter.wait(ctx); err != nil {
		client.breaker.Record(false)
		return nil, err
	}
	select {
	case client.semaphore <- struct{}{}:
		client.lastUsed.Store(time.Now().UnixNano())
		return &hostLease{client: client}, nil
	case <-ctx.Done():
		client.breaker.Record(false)
		return nil, ctx.Err()
	}
}

func (l *hostLease) release(success bool) {
	if l == nil || l.client == nil {
		return
	}
	l.client.breaker.Record(success)
	<-l.client.semaphore
	l.client.lastUsed.Store(time.Now().UnixNano())
}

func (p *hostPool) cleanIdle(now time.Time, idle time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for host, client := range p.clients {
		lastUsed := time.Unix(0, client.lastUsed.Load())
		if len(client.semaphore) == 0 && now.Sub(lastUsed) >= idle {
			client.transport.CloseIdleConnections()
			delete(p.clients, host)
		}
	}
}

func (p *hostPool) runCleaner(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			p.cleanIdle(now, 10*time.Minute)
		}
	}
}

func (p *hostPool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for host, client := range p.clients {
		client.transport.CloseIdleConnections()
		delete(p.clients, host)
	}
}

func (b *tokenBucket) wait(ctx context.Context) error {
	for {
		b.mu.Lock()
		now := time.Now()
		elapsed := now.Sub(b.last).Seconds()
		b.tokens += elapsed * b.rate
		if b.tokens > b.capacity {
			b.tokens = b.capacity
		}
		b.last = now
		if b.tokens >= 1 {
			b.tokens--
			b.mu.Unlock()
			return nil
		}
		wait := time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
		b.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func newTokenBucket(rate int) *tokenBucket {
	if rate < 1 {
		rate = 1
	}
	value := float64(rate)
	return &tokenBucket{rate: value, capacity: value, tokens: value, last: time.Now()}
}

func parseTarget(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse target URL: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("target URL must be an http(s) URL with a host and no user information")
	}
	return u, nil
}

func validatePublicTarget(u *url.URL) error {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") ||
		host == "metadata" || host == "metadata.google.internal" {
		return fmt.Errorf("SSRF blocked: target host %s is not allowed", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return fmt.Errorf("SSRF blocked: target IP %s is not public", host)
		}
		return nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("resolve target host %s: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("SSRF blocked: target host %s has no resolved addresses", host)
	}
	for _, ip := range ips {
		if isPublicIP(ip) {
			return nil
		}
	}
	return fmt.Errorf("SSRF blocked: target host %s resolved only to private addresses", host)
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	ipv4 := ip.To4()
	if ipv4 != nil {
		return !ipv4.IsPrivate() && !ipv4.IsLoopback() && !ipv4.IsLinkLocalUnicast() &&
			!ipv4.IsUnspecified() && !ipv4.IsMulticast()
	}
	return !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() && !ip.IsUnspecified() && !ip.IsMulticast()
}
