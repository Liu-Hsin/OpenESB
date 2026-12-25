package ssrf

import "testing"

func TestParseAllowlistRequiresPrivateIPAndPort(t *testing.T) {
	allowed, err := ParseAllowlist("10.32.6.17:8000, 192.168.1.4:443")
	if err != nil {
		t.Fatal(err)
	}
	if len(allowed) != 2 {
		t.Fatalf("allowlist has %d entries, want 2", len(allowed))
	}
	for _, invalid := range []string{
		"api.internal:8000",
		"8.8.8.8:443",
		"10.32.6.17",
		"10.32.6.17:0",
		"10.32.6.17:65536",
	} {
		if _, err := ParseAllowlist(invalid); err == nil {
			t.Errorf("ParseAllowlist(%q) succeeded, want error", invalid)
		}
	}
}

func TestAllowlistMatchesExactPrivateHostAndPort(t *testing.T) {
	allowed, err := ParseAllowlist("10.32.6.17:8000")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"http://10.32.6.17:8000/sap",
		"http://10.32.6.17:8000/other",
	} {
		if !AllowsPrivateURL(target, allowed) {
			t.Errorf("allowlisted URL %q was rejected", target)
		}
	}
	for _, target := range []string{
		"http://10.32.6.17:8001/sap",
		"http://10.32.6.18:8000/sap",
		"http://127.0.0.1:8000/sap",
		"https://8.8.8.8/sap",
	} {
		if AllowsPrivateURL(target, allowed) {
			t.Errorf("non-allowlisted URL %q was allowed", target)
		}
	}
}
