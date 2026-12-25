package ssrf

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

type Allowlist map[string]struct{}

func ParseAllowlist(value string) (Allowlist, error) {
	allowed := make(Allowlist)
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		host, portText, err := net.SplitHostPort(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid SSRF allowlist entry %q: expected private IP:port", entry)
		}
		ip := net.ParseIP(host)
		port, err := strconv.Atoi(portText)
		if ip == nil || !ip.IsPrivate() || err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid SSRF allowlist entry %q: expected private IP and port 1-65535", entry)
		}
		allowed[net.JoinHostPort(ip.String(), strconv.Itoa(port))] = struct{}{}
	}
	return allowed, nil
}

func AllowsPrivateURL(raw string, allowlist Allowlist) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return false
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		default:
			return false
		}
	}
	return AllowsPrivateAddress(u.Hostname(), port, allowlist)
}

func AllowsPrivateAddress(host, port string, allowlist Allowlist) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsPrivate() {
		return false
	}
	parsedPort, err := strconv.Atoi(port)
	if err != nil || parsedPort < 1 || parsedPort > 65535 {
		return false
	}
	_, ok := allowlist[net.JoinHostPort(ip.String(), strconv.Itoa(parsedPort))]
	return ok
}
