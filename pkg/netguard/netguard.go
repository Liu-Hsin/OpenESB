// Package netguard holds the SSRF host and IP checks shared by the data
// plane and the admin API so both accept exactly the same upstream targets.
package netguard

import (
	"fmt"
	"net"
	"strings"
)

var (
	blockedIPv4 = mustParseCIDRs(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
		"192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
		"224.0.0.0/4", "240.0.0.0/4",
	)
	blockedIPv6 = mustParseCIDRs(
		"::/128", "::1/128", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48",
		"100::/64", "2001::/23", "2001:db8::/32", "2002::/16",
		"fc00::/7", "fe80::/10", "ff00::/8",
	)
)

func mustParseCIDRs(raw ...string) []*net.IPNet {
	nets := make([]*net.IPNet, 0, len(raw))
	for _, cidr := range raw {
		_, subnet, err := net.ParseCIDR(cidr)
		if err != nil {
			panic(fmt.Sprintf("netguard: invalid CIDR %q: %v", cidr, err))
		}
		nets = append(nets, subnet)
	}
	return nets
}

// IsPublicIP reports whether ip is a globally routable unicast address. It
// rejects private, loopback, link-local, CGNAT, documentation, benchmark,
// multicast and reserved ranges for both IPv4 and IPv6.
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		for _, subnet := range blockedIPv4 {
			if subnet.Contains(v4) {
				return false
			}
		}
		return true
	}
	for _, subnet := range blockedIPv6 {
		if subnet.Contains(ip) {
			return false
		}
	}
	return ip.IsGlobalUnicast()
}

// IsBlockedHostname reports host names that are never valid upstream targets
// regardless of private-target permission: loopback, mDNS/local and cloud
// metadata hostnames.
func IsBlockedHostname(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || host == "metadata" ||
		strings.HasSuffix(host, ".metadata") || host == "metadata.google.internal"
}

// ValidateHost applies the strict SSRF host policy used before forwarding to
// an upstream: blocked hostnames are always refused, and literal IP addresses
// must be public unless allowPrivateTarget grants RFC 1918 / IPv6 ULA targets.
func ValidateHost(host string, allowPrivateTarget bool) error {
	normalized := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if IsBlockedHostname(normalized) {
		return fmt.Errorf("SSRF blocked: target host %q is not allowed", normalized)
	}
	if ip := net.ParseIP(normalized); ip != nil {
		if !IsPublicIP(ip) && !(allowPrivateTarget && ip.IsPrivate()) {
			return fmt.Errorf("SSRF blocked: target IP %s is not public", normalized)
		}
	}
	return nil
}
