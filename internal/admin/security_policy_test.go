package admin

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/secretbox"
)

func strongKey(t *testing.T) string {
	t.Helper()
	key, err := secretbox.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func secureConfig(t *testing.T) SecurityConfig {
	t.Helper()
	return SecurityConfig{
		AdminPassword:  "V7!quartz-ridge-2026",
		AdminToken:     "k9XpL2qW8nR4vT6yZ1bC5dF0hJ7m",
		InternalToken:  "m3QwE7rT9yU2iO5pA8sD1fG4hJ6k",
		CredentialKey:  strongKey(t),
		StrictSSRF:     true,
		HasAccountRepo: true,
	}
}

func findingChecks(findings []SecurityFinding) map[string]int {
	result := make(map[string]int, len(findings))
	for _, finding := range findings {
		result[finding.Check]++
	}
	return result
}

func TestParseSecurityPolicy(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want SecurityPolicy
	}{
		{"", PolicyWarn},
		{"warn", PolicyWarn},
		{" WARN ", PolicyWarn},
		{"fail", PolicyFail},
		{"off", PolicyOff},
	} {
		got, err := ParseSecurityPolicy(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("ParseSecurityPolicy(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}
	if _, err := ParseSecurityPolicy("strict"); err == nil {
		t.Fatal("invalid policy accepted")
	}
}

func TestCheckSecurityCleanConfig(t *testing.T) {
	cfg := secureConfig(t)
	if findings := CheckSecurity(cfg); len(findings) != 0 {
		t.Fatalf("secure config produced findings: %+v", findings)
	}
	// A keyring with a strong primary and decrypt-only key is also clean.
	cfg.CredentialKeys = "k1:" + strongKey(t) + ",k0:" + strongKey(t)
	if findings := CheckSecurity(cfg); len(findings) != 0 {
		t.Fatalf("keyring config produced findings: %+v", findings)
	}
}

func TestCheckSecurityDetectsAllWeaknesses(t *testing.T) {
	zeroKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	repeated := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xAB}, 32))
	halfRepeat := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("0123456789abcdef"), 2))
	cfg := SecurityConfig{
		AdminPassword:  "admin123",
		AdminToken:     "local-verify-token",
		InternalToken:  "short",
		CredentialKey:  zeroKey,
		CredentialKeys: "k1:" + repeated + ",k0:" + halfRepeat,
		StrictSSRF:     false,
		HasAccountRepo: false,
	}
	checks := findingChecks(CheckSecurity(cfg))
	for _, check := range []string{
		"weak_admin_password", "weak_token", "weak_credential_key", "ssrf_relaxed",
	} {
		if checks[check] == 0 {
			t.Errorf("missing finding %q in %+v", check, checks)
		}
	}
	if checks["weak_token"] != 2 {
		t.Errorf("expected 2 weak token findings, got %d", checks["weak_token"])
	}
	if checks["weak_credential_key"] != 3 {
		t.Errorf("expected 3 weak key findings (legacy + 2 kids), got %d", checks["weak_credential_key"])
	}

	// Without a shared token and without accounts there is no way to sign
	// in; the old "open mode" no longer exists.
	cfg.AdminToken = ""
	if checks := findingChecks(CheckSecurity(cfg)); checks["no_admin_credentials"] == 0 {
		t.Errorf("missing administrator credentials were not detected: %+v", checks)
	}
	if checks := findingChecks(CheckSecurity(cfg)); checks["open_mode"] != 0 {
		t.Errorf("stale open_mode finding was reported: %+v", checks)
	}
	cfg.HasAccountRepo = true
	if checks := findingChecks(CheckSecurity(cfg)); checks["no_admin_credentials"] != 0 {
		t.Errorf("no_admin_credentials falsely reported with account repository: %+v", checks)
	}
}

func TestCheckSecurityShortAndExamplePasswords(t *testing.T) {
	cfg := secureConfig(t)
	for _, password := range []string{"1234567", "password123", "P@ssw0rd", "qwerty123456"} {
		cfg.AdminPassword = password
		if checks := findingChecks(CheckSecurity(cfg)); checks["weak_admin_password"] == 0 {
			t.Errorf("weak password %q was accepted", password)
		}
	}
	// An unset bootstrap password is treated as "not configured" rather than weak.
	cfg.AdminPassword = ""
	if checks := findingChecks(CheckSecurity(cfg)); checks["weak_admin_password"] != 0 {
		t.Errorf("unset admin password flagged as weak: %+v", checks)
	}
}

func TestCheckSecurityInvalidAndExampleKeys(t *testing.T) {
	cfg := secureConfig(t)
	for _, key := range []string{
		"change-me",
		"not-base64!!",
		base64.StdEncoding.EncodeToString([]byte("too-short")),
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
	} {
		cfg.CredentialKey = key
		if checks := findingChecks(CheckSecurity(cfg)); checks["weak_credential_key"] == 0 {
			t.Errorf("weak key %q was accepted", key)
		}
	}
	cfg.CredentialKey = ""
	cfg.CredentialKeys = "k1:missing-colon"
	if checks := findingChecks(CheckSecurity(cfg)); checks["weak_credential_key"] == 0 {
		t.Error("malformed keyring entry was accepted")
	}
}

func TestEnforceSecurityPolicyGrading(t *testing.T) {
	cfg := secureConfig(t)
	cfg.AdminPassword = "weak"
	cfg.StrictSSRF = false

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	if err := EnforceSecurityPolicy(logger, PolicyWarn, cfg); err != nil {
		t.Fatalf("warn mode returned error: %v", err)
	}
	if !strings.Contains(buf.String(), `"security policy finding"`) ||
		!strings.Contains(buf.String(), `"check":"weak_admin_password"`) {
		t.Fatalf("warn mode did not emit JSON WARN logs: %s", buf.String())
	}

	buf.Reset()
	if err := EnforceSecurityPolicy(logger, PolicyFail, cfg); err == nil {
		t.Fatal("fail mode accepted findings")
	}
	if !strings.Contains(buf.String(), `"level":"fail"`) {
		t.Fatalf("fail mode did not log violation: %s", buf.String())
	}

	buf.Reset()
	if err := EnforceSecurityPolicy(logger, PolicyOff, cfg); err != nil || buf.Len() != 0 {
		t.Fatalf("off mode was not silent: err=%v logs=%s", err, buf.String())
	}

	if err := EnforceSecurityPolicy(logger, PolicyFail, secureConfig(t)); err != nil {
		t.Fatalf("fail mode rejected a secure config: %v", err)
	}
}

func TestApplySecurityPolicyFromEnv(t *testing.T) {
	cfg := secureConfig(t)
	cfg.AdminPassword = "weak"

	t.Setenv(SecurityPolicyEnv, "warn")
	if err := ApplySecurityPolicy(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), cfg); err != nil {
		t.Fatalf("warn env returned error: %v", err)
	}
	t.Setenv(SecurityPolicyEnv, "fail")
	if err := ApplySecurityPolicy(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), cfg); err == nil {
		t.Fatal("fail env accepted weak config")
	}
	if err := ApplySecurityPolicy(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), secureConfig(t)); err != nil {
		t.Fatalf("fail env rejected secure config: %v", err)
	}
	t.Setenv(SecurityPolicyEnv, "off")
	if err := ApplySecurityPolicy(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), cfg); err != nil {
		t.Fatalf("off env returned error: %v", err)
	}
	t.Setenv(SecurityPolicyEnv, "bogus")
	if err := ApplySecurityPolicy(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), cfg); err == nil {
		t.Fatal("invalid policy env accepted")
	}
}

func TestValidatePasswordStrength(t *testing.T) {
	for _, secret := range []string{
		"V7!quartz-ridge-2026",
		"ab12CD34ef56",
		strings.Repeat("密", 12),
		strings.Repeat("x", 1024),
	} {
		if err := ValidatePasswordStrength(secret); err != nil {
			t.Errorf("strong password %q rejected: %v", secret, err)
		}
	}
	weak := []string{
		"",
		"short",
		"12345678901",
		"password123",
		"P@ssw0rd",
		"qwerty123456",
		"  password123  ",
		strings.Repeat("x", 1025),
	}
	for _, secret := range weak {
		if err := ValidatePasswordStrength(secret); err == nil {
			t.Errorf("weak password %q was accepted", secret)
		}
	}
}

func TestCheckSecurityFlagsOverlongAdminPassword(t *testing.T) {
	cfg := secureConfig(t)
	cfg.AdminPassword = strings.Repeat("x", 1025)
	if checks := findingChecks(CheckSecurity(cfg)); checks["weak_admin_password"] == 0 {
		t.Errorf("overlong admin password was not flagged: %+v", checks)
	}
}
