package syncproxy

import (
	"net"
	"os"
	"testing"
)

// TestMain relaxes exactly one rule of the baseline host policy for the whole
// package: literal loopback IPs (httptest upstreams are always 127.0.0.1 /
// ::1). Everything else — the hostname blacklist (.local, localhost, cloud
// metadata), private ranges without allowPrivateTarget, and the public-IP
// rule — keeps running for every forwarding test, so the tests still exercise
// the real policy. Tests that assert the untouched baseline policy restore it
// with restoreBaselineHostPolicy.
func TestMain(m *testing.M) {
	baselineHostPolicy = func(host string, allowPrivateTarget bool) error {
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		return validatePublicHost(host, allowPrivateTarget)
	}
	os.Exit(m.Run())
}

// restoreBaselineHostPolicy swaps in the production policy and registers a
// cleanup that puts the (possibly relaxed) test policy back. Call it from
// tests that assert the real baseline behavior, e.g. rejection of loopback or
// metadata targets by validateTarget itself.
func restoreBaselineHostPolicy(t *testing.T) {
	orig := baselineHostPolicy
	baselineHostPolicy = validatePublicHost
	t.Cleanup(func() { baselineHostPolicy = orig })
}
