package syncproxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

type transportPool struct {
	mu      sync.RWMutex
	clients map[string]*http.Client
	cfg     HandlerConfig
}

func newTransportPool(cfg HandlerConfig) *transportPool {
	return &transportPool{clients: make(map[string]*http.Client), cfg: cfg}
}

func (p *transportPool) client(target *url.URL, allowPrivateTarget bool) *http.Client {
	key := strings.ToLower(target.Scheme + "://" + target.Host)
	if allowPrivateTarget {
		key += "|allow-private"
	}
	p.mu.RLock()
	client := p.clients[key]
	p.mu.RUnlock()
	if client != nil {
		return client
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if client = p.clients[key]; client != nil {
		return client
	}
	dialer := &net.Dialer{Timeout: p.cfg.ConnectTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          2048,
		MaxIdleConnsPerHost:   512,
		MaxConnsPerHost:       1024,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: p.cfg.ResponseHeaderTimeout,
		TLSHandshakeTimeout:   5 * time.Second,
	}
	if p.cfg.StrictSSRF {
		transport.Proxy = nil
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if err := validatePublicHost(host, allowPrivateTarget); err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve target host: %w", err)
			}
			if len(ips) == 0 {
				return nil, errors.New("SSRF blocked: target has no resolved addresses")
			}
			for _, addr := range ips {
				if !isPublicIP(addr.IP) && !(allowPrivateTarget && addr.IP.IsPrivate()) {
					return nil, fmt.Errorf("SSRF blocked: target resolved to non-public IP %s", addr.IP)
				}
			}
			var lastErr error
			for _, addr := range ips {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(addr.IP.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		}
	} else {
		transport.DialContext = dialer.DialContext
	}
	client = &http.Client{
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	p.clients[key] = client
	return client
}

func (h *Handler) forward(
	ctx context.Context,
	target, method string,
	inbound *http.Request,
	inboundQuery string,
	body []byte,
	systemCode, serviceID, requestID string,
	allowPrivateTarget bool,
	service esb.Service,
) (*http.Response, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("parse target URL: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	outboundURL := *u
	mergedQuery, err := mergeQuery(u.RawQuery, inboundQuery)
	if err != nil {
		return nil, fmt.Errorf("merge query: %w", err)
	}
	outboundURL.RawQuery = mergedQuery
	req, err := http.NewRequestWithContext(ctx, method, outboundURL.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create upstream request: %w", err)
	}
	blocked := connectionHeaderNames(inbound.Header)
	for name, values := range inbound.Header {
		if blocked[http.CanonicalHeaderKey(name)] || !allowedOutboundHeader(name, h.cfg.PassThroughHeaders, service.PassThroughHeaders) {
			continue
		}
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	req.Header.Set("X-ESB-Request-Id", requestID)
	req.Header.Set("X-ESB-System-Name", systemCode)
	req.Header.Set("X-ESB-Service-Id", serviceID)
	req.Header.Del("Service-Id")
	InjectTraceHeaders(ctx, req.Header)
	if err := applyDownstreamAuth(req, service); err != nil {
		return nil, err
	}
	return h.clients.client(u, allowPrivateTarget).Do(req)
}

// blockedDefaultOutboundHeaders are credential-bearing headers that are not
// forwarded when neither the process-wide nor the per-service allow list is
// configured. They are only passed through when explicitly named in one of
// the configured allow lists.
var blockedDefaultOutboundHeaders = map[string]bool{
	"authorization":       true,
	"cookie":              true,
	"x-api-key":           true,
	"x-auth-token":        true,
	"x-csrf-token":        true,
	"proxy-authorization": true,
}

// allowedOutboundHeader decides whether an inbound header may travel
// upstream.
//
// The process-wide allow list narrows the set of headers the bus forwards at
// all. A service may narrow it further by naming the headers it wants
// passed through, but it can never widen it beyond what the deployment
// allows: when both allow lists are configured a header must appear in
// their intersection to be forwarded. Hop-by-hop headers and the X-ESB-*
// namespace are always refused because they belong to the bus itself.
//
// When neither allow list is configured non-sensitive headers pass through,
// but credential headers (Authorization, Cookie, X-Api-Key, X-Auth-Token,
// X-CSRF-Token, Proxy-Authorization) are withheld unless they are explicitly
// named in the process-wide or per-service allow list.
func allowedOutboundHeader(name string, allowlist, serviceAllowlist []string) bool {
	lower := strings.ToLower(name)
	if lower == "host" || lower == "content-length" || lower == "connection" ||
		lower == "proxy-connection" || lower == "proxy-authorization" ||
		lower == "proxy-authenticate" || lower == "keep-alive" || lower == "transfer-encoding" ||
		lower == "upgrade" || lower == "te" || lower == "trailer" || lower == "baggage" ||
		strings.HasPrefix(lower, "x-esb-") {
		return false
	}
	if len(serviceAllowlist) > 0 {
		if len(allowlist) > 0 {
			// The service list may only narrow the process-wide list:
			// forward the header only when both lists name it.
			return headerNameAllowed(name, serviceAllowlist) && headerNameAllowed(name, allowlist)
		}
		return headerNameAllowed(name, serviceAllowlist)
	}
	if len(allowlist) == 0 {
		return !blockedDefaultOutboundHeaders[lower]
	}
	return headerNameAllowed(name, allowlist)
}

// headerNameAllowed reports whether a header name appears in an allow list.
func headerNameAllowed(name string, allowlist []string) bool {
	for _, permitted := range allowlist {
		if strings.EqualFold(strings.TrimSpace(permitted), name) {
			return true
		}
	}
	return false
}

// applyDownstreamAuth attaches the credentials the bus uses to authenticate
// itself against the upstream system.
//
// The credentials configured for the service always win over anything the
// caller sent, so a caller cannot forge the downstream identity.
func applyDownstreamAuth(req *http.Request, service esb.Service) error {
	switch strings.ToLower(strings.TrimSpace(service.AuthType)) {
	case "", "none":
		return nil
	case "bearer":
		token, err := openCredential(service.AuthCredential)
		if err != nil {
			return err
		}
		if token == "" {
			return errors.New("downstream bearer credential is not configured")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	case "basic":
		secret, err := openCredential(service.AuthCredential)
		if err != nil {
			return err
		}
		if secret == "" {
			return errors.New("downstream basic credential is not configured")
		}
		pair := service.AuthUsername + ":" + secret
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(pair)))
	case "api_key", "custom_header":
		secret, err := openCredential(service.AuthCredential)
		if err != nil {
			return err
		}
		if secret == "" {
			return errors.New("downstream credential is not configured")
		}
		name := strings.TrimSpace(service.AuthHeaderName)
		if name == "" {
			return errors.New("downstream credential header name is not configured")
		}
		req.Header.Set(name, secret)
	default:
		return fmt.Errorf("unsupported downstream auth type %q", service.AuthType)
	}
	return nil
}

// mergeQuery combines the target URL's fixed query parameters with the
// inbound request's query. Target parameters always win on key collisions so
// callers cannot override fixed downstream parameters such as tokens,
// versions or pagination. A malformed query string on either side is reported
// as an error instead of being silently dropped: silently clearing the query
// would let a request signed with parameters reach the upstream without any
// of them, which lenient upstreams may answer with unrestricted defaults.
func mergeQuery(targetQuery, requestQuery string) (string, error) {
	if targetQuery == "" && requestQuery == "" {
		return "", nil
	}
	target, err := url.ParseQuery(targetQuery)
	if err != nil {
		return "", fmt.Errorf("parse target query: %w", err)
	}
	inbound, err := url.ParseQuery(requestQuery)
	if err != nil {
		return "", fmt.Errorf("parse inbound query: %w", err)
	}
	for key, values := range inbound {
		if _, exists := target[key]; exists {
			continue
		}
		target[key] = values
	}
	return target.Encode(), nil
}

func copyResponse(w http.ResponseWriter, source http.Header, status int, body []byte, requestID string) {
	blocked := connectionHeaderNames(source)
	for name, values := range source {
		if blocked[http.CanonicalHeaderKey(name)] || isHopByHop(name) ||
			strings.EqualFold(name, "Content-Length") {
			continue
		}
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	w.Header().Set("X-ESB-Request-Id", requestID)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func connectionHeaderNames(header http.Header) map[string]bool {
	blocked := make(map[string]bool)
	for _, value := range header.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			name = http.CanonicalHeaderKey(strings.TrimSpace(name))
			if name != "" {
				blocked[name] = true
			}
		}
	}
	return blocked
}

func isHopByHop(name string) bool {
	switch strings.ToLower(name) {
	case "connection", "proxy-connection", "keep-alive", "proxy-authenticate",
		"proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr interface{ Timeout() bool }
	return errors.As(err, &netErr) && netErr.Timeout()
}
