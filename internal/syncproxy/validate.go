package syncproxy

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/openesb/forwardmq/internal/ssrf"
)

func validateRequiredHeaders(header mapHeader) error {
	systemName := strings.TrimSpace(headerValue(header, "X-ESB-System-Name"))
	requestID := strings.TrimSpace(headerValue(header, "X-ESB-Request-Id"))
	serviceID := strings.TrimSpace(headerValue(header, "Service-Id"))
	alternate := strings.TrimSpace(headerValue(header, "X-ESB-Service-Id"))
	if serviceID != "" && alternate != "" && serviceID != alternate {
		return errors.New("Service-Id and X-ESB-Service-Id do not match")
	}
	if serviceID == "" {
		serviceID = alternate
	}
	for name, value := range map[string]string{
		"X-ESB-System-Name": systemName,
		"Service-Id":        serviceID,
		"X-ESB-Request-Id":  requestID,
	} {
		if value == "" {
			return fmt.Errorf("required header %s is missing", name)
		}
		if len(value) > 128 {
			return fmt.Errorf("header %s exceeds 128 characters", name)
		}
	}
	return nil
}

type mapHeader interface {
	Get(string) string
}

func headerValue(header mapHeader, name string) string {
	return header.Get(name)
}

func serviceIDFromHeader(header mapHeader) string {
	if value := strings.TrimSpace(headerValue(header, "Service-Id")); value != "" {
		return value
	}
	return strings.TrimSpace(headerValue(header, "X-ESB-Service-Id"))
}

func systemCodeFromPath(path string) (string, error) {
	const prefix = "/Esb/Service/"
	if !strings.HasPrefix(path, prefix) {
		return "", errors.New("invalid forwarding path")
	}
	code := strings.TrimPrefix(path, prefix)
	if code == "" || strings.Contains(code, "/") || code == "." || code == ".." {
		return "", errors.New("invalid system code")
	}
	return code, nil
}

func supportedMethod(method string) bool {
	switch method {
	case "GET", "POST", "PUT", "DELETE", "PATCH":
		return true
	default:
		return false
	}
}

func validateTarget(raw string, strict bool, allowlist ssrf.Allowlist) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("parse target URL: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" {
		return errors.New("target URL must be an http(s) URL with a host and no user information")
	}
	if strict {
		port := u.Port()
		if port == "" {
			if u.Scheme == "http" {
				port = "80"
			} else {
				port = "443"
			}
		}
		if err := validatePublicHost(u.Hostname(), port, allowlist); err != nil {
			return err
		}
	}
	return nil
}

func validatePublicHost(host, port string, allowlist ssrf.Allowlist) error {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || host == "metadata" ||
		strings.HasSuffix(host, ".metadata") || host == "metadata.google.internal" {
		return fmt.Errorf("SSRF blocked: target host %q is not allowed", host)
	}
	if ssrf.AllowsPrivateAddress(host, port, allowlist) {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return fmt.Errorf("SSRF blocked: target IP %s is not public", host)
		}
		return nil
	}
	return nil
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		blocked := []string{
			"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
			"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
			"192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
			"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
			"224.0.0.0/4", "240.0.0.0/4",
		}
		for _, cidr := range blocked {
			_, subnet, _ := net.ParseCIDR(cidr)
			if subnet.Contains(v4) {
				return false
			}
		}
		return true
	}
	blocked := []string{
		"::/128", "::1/128", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48",
		"100::/64", "2001::/23", "2001:db8::/32", "2002::/16",
		"fc00::/7", "fe80::/10", "ff00::/8",
	}
	for _, cidr := range blocked {
		_, subnet, _ := net.ParseCIDR(cidr)
		if subnet.Contains(ip) {
			return false
		}
	}
	return ip.IsGlobalUnicast()
}
