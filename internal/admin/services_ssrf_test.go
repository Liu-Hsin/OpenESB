package admin

import "testing"

func TestValidServiceSSRFMatchesProxyPolicy(t *testing.T) {
	h := &handler{cfg: AdminConfig{StrictSSRF: true}.withDefaults()}
	target := func(url string, allowPrivate bool) bool {
		service := referenceValidService()
		service.TargetURL = url
		service.AllowPrivateTarget = allowPrivate
		return h.validService(service)
	}

	alwaysBlocked := []string{
		"http://100.64.0.1/hook",
		"http://100.127.255.254/hook",
		"http://192.0.0.1/hook",
		"http://198.18.0.1/hook",
		"http://198.19.255.254/hook",
		"http://[64:ff9b::1]/hook",
		"http://[2001:db8::1]/hook",
		"http://[::ffff:127.0.0.1]/hook",
		"http://[::ffff:169.254.169.254]/hook",
		"http://localhost/hook",
		"http://metadata.google.internal/hook",
	}
	for _, url := range alwaysBlocked {
		if target(url, false) || target(url, true) {
			t.Errorf("target %s accepted, want rejected regardless of AllowPrivateTarget", url)
		}
	}

	blockedWithoutPermission := []string{
		"http://10.20.30.40:8000/hook",
		"http://[fd00::1]:8000/hook",
		"http://[::ffff:10.0.0.1]:8000/hook",
	}
	for _, url := range blockedWithoutPermission {
		if target(url, false) {
			t.Errorf("target %s accepted without AllowPrivateTarget", url)
		}
		if !target(url, true) {
			t.Errorf("target %s rejected with AllowPrivateTarget", url)
		}
	}

	for _, url := range []string{"https://api.example.com/v1", "http://8.8.8.8/hook"} {
		if !target(url, false) {
			t.Errorf("public target %s rejected", url)
		}
	}

	// Baseline host policy always applies, even with ESB_STRICT_SSRF=false:
	// the admin API can no longer save loopback/metadata targets that a
	// non-strict proxy would still refuse at validateTarget.
	h.cfg.StrictSSRF = false
	for _, url := range []string{"http://127.0.0.1/hook", "http://metadata/hook", "http://localhost/hook", "http://metadata.google.internal/hook"} {
		if target(url, false) {
			t.Errorf("non-strict admin accepted baseline-blocked target %s", url)
		}
		if target(url, true) {
			t.Errorf("non-strict admin accepted baseline-blocked target %s even with AllowPrivateTarget", url)
		}
	}
	if !target("http://192.168.1.10/hook", true) {
		t.Error("non-strict admin rejected RFC1918 target that AllowPrivateTarget permits")
	}
	if target("http://10.20.30.40/hook", false) {
		t.Error("non-strict admin accepted private target without AllowPrivateTarget")
	}
}
