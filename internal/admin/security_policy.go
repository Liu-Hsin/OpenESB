package admin

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/secretbox"
)

const (
	// SecurityPolicyEnv controls startup-time weak secret detection:
	// warn (default), fail, or off.
	SecurityPolicyEnv = "ESB_SECURITY_POLICY"

	minAdminPasswordLength = 12
	maxAdminPasswordLength = 1024
	minServiceTokenLength  = 16
)

// ValidatePasswordStrength applies the administrator password policy shared
// by the startup checks and the runtime account API: at least 12 characters,
// at most 1024 characters (bounding hashing cost) and not a common weak
// password.
func ValidatePasswordStrength(secret string) error {
	length := utf8.RuneCountInString(secret)
	if length < minAdminPasswordLength {
		return fmt.Errorf("password must be at least %d characters", minAdminPasswordLength)
	}
	if length > maxAdminPasswordLength {
		return fmt.Errorf("password must be at most %d characters", maxAdminPasswordLength)
	}
	if weakPasswords[strings.ToLower(strings.TrimSpace(secret))] {
		return errors.New("password is a common weak password")
	}
	return nil
}

// SecurityPolicy is the enforcement level for startup checks.
type SecurityPolicy string

const (
	PolicyWarn SecurityPolicy = "warn"
	PolicyFail SecurityPolicy = "fail"
	PolicyOff  SecurityPolicy = "off"
)

// SecurityFinding describes one detected weak or unsafe configuration.
type SecurityFinding struct {
	Check   string `json:"check"`
	Message string `json:"message"`
}

// SecurityConfig carries the environment-derived values inspected by the
// startup policy. CredentialKey and CredentialKeys are raw environment values.
type SecurityConfig struct {
	AdminPassword  string
	AdminToken     string
	InternalToken  string
	CredentialKey  string
	CredentialKeys string
	StrictSSRF     bool
	HasAccountRepo bool
}

var weakPasswords = map[string]bool{
	"admin": true, "admin123": true, "admin123456": true, "administrator": true,
	"password": true, "password123": true, "password123456": true,
	"12345678": true, "1234567890": true, "123456789012": true,
	"qwerty123": true, "qwerty123456": true, "changeme": true, "change-me": true,
	"letmein": true, "p@ssw0rd": true, "secret": true, "secret-pw": true,
	"root123456": true, "test123456": true, "welcome123": true,
}

var exampleTokens = map[string]bool{
	"change-me": true, "change-me-now": true, "change_me": true, "replace-me": true,
	"local-verify-token": true, "e2e-admin-token": true, "e2e-internal-token": true,
	"dev-token": true, "test-token": true, "your-token": true, "secret": true,
	"token": true, "admin-token": true, "internal-token": true,
}

var exampleKeys = map[string]bool{
	"change-me": true, "change_me": true, "example-key": true, "your-base64-key-here": true,
	"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=": true, // 32 zero bytes
	"MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=": true, // 0123456789abcdef repeated
}

// ParseSecurityPolicy parses ESB_SECURITY_POLICY. An empty value defaults to
// warn; any other value is rejected so a typo cannot silently disable checks.
func ParseSecurityPolicy(raw string) (SecurityPolicy, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "warn":
		return PolicyWarn, nil
	case "fail":
		return PolicyFail, nil
	case "off":
		return PolicyOff, nil
	default:
		return "", fmt.Errorf("invalid %s=%q: expected warn, fail or off", SecurityPolicyEnv, raw)
	}
}

// CheckSecurity returns all findings for the given configuration.
func CheckSecurity(cfg SecurityConfig) []SecurityFinding {
	var findings []SecurityFinding
	add := func(check, message string) {
		findings = append(findings, SecurityFinding{Check: check, Message: message})
	}

	if secret := strings.TrimSpace(cfg.AdminPassword); secret != "" {
		if err := ValidatePasswordStrength(secret); err != nil {
			add("weak_admin_password", "ESB_ADMIN_PASSWORD is shorter than 12 characters, longer than 1024 characters or a common weak password")
		}
	}

	for _, item := range []struct{ name, value string }{
		{"ESB_INTERNAL_TOKEN", cfg.InternalToken},
		{"ESB_ADMIN_TOKEN", cfg.AdminToken},
	} {
		trimmed := strings.TrimSpace(item.value)
		if trimmed == "" {
			continue
		}
		if len(trimmed) < minServiceTokenLength || exampleTokens[strings.ToLower(trimmed)] {
			add("weak_token", item.name+" is shorter than 16 characters or an example value")
		}
	}

	for _, item := range []struct{ name, value string }{
		{secretbox.MasterKeyEnv, cfg.CredentialKey},
		{secretbox.KeyringEnv, cfg.CredentialKeys},
	} {
		checkCredentialKeyEnv(item.name, item.value, add)
	}

	if cfg.AdminToken == "" && !cfg.HasAccountRepo {
		add("no_admin_credentials", "no ESB_ADMIN_TOKEN and no administrator account repository; the management console has no way to sign in and every admin API request will be rejected")
	}
	if !cfg.StrictSSRF {
		add("ssrf_relaxed", "ESB_STRICT_SSRF=false only disables the dial-layer DNS resolution and per-IP deep validation; the hostname blacklist (loopback, .local, cloud metadata) and the baseline private-IP literal checks remain enforced for both saved and forwarded targets")
	}
	return findings
}

func checkCredentialKeyEnv(name, value string, add func(check, message string)) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return
	}
	for _, entry := range strings.Split(trimmed, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		encoded := entry
		if name == secretbox.KeyringEnv {
			_, key, ok := strings.Cut(entry, ":")
			if !ok || strings.TrimSpace(key) == "" {
				add("weak_credential_key", name+" contains an entry without a kid:base64key pair")
				continue
			}
			encoded = strings.TrimSpace(key)
		}
		if exampleKeys[strings.ToLower(encoded)] {
			add("weak_credential_key", name+" uses an example or all-zero key")
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(raw) != 32 {
			add("weak_credential_key", name+" is not a valid base64 encoded 32-byte key")
			continue
		}
		if isLowEntropyKey(raw) {
			add("weak_credential_key", name+" has low entropy (all-zero or repeated bytes)")
		}
	}
}

func isLowEntropyKey(raw []byte) bool {
	if len(raw) != 32 {
		return true
	}
	distinct := make(map[byte]bool, 32)
	for _, b := range raw {
		distinct[b] = true
	}
	return len(distinct) < 8 || string(raw[:16]) == string(raw[16:])
}

// ApplySecurityPolicy reads ESB_SECURITY_POLICY and applies the corresponding
// level. In warn mode each finding is logged as JSON WARN; in fail mode any
// finding is returned as an error so the caller refuses to start; off skips
// all checks.
func ApplySecurityPolicy(logger *slog.Logger, cfg SecurityConfig) error {
	policy, err := ParseSecurityPolicy(os.Getenv(SecurityPolicyEnv))
	if err != nil {
		return err
	}
	return EnforceSecurityPolicy(logger, policy, cfg)
}

// EnforceSecurityPolicy applies an explicit policy level to CheckSecurity.
func EnforceSecurityPolicy(logger *slog.Logger, policy SecurityPolicy, cfg SecurityConfig) error {
	if policy == PolicyOff {
		return nil
	}
	findings := CheckSecurity(cfg)
	if logger == nil {
		logger = slog.Default()
	}
	for _, finding := range findings {
		logger.Warn("security policy finding",
			"level", string(policy), "check", finding.Check, "message", finding.Message)
	}
	if policy == PolicyFail && len(findings) > 0 {
		return fmt.Errorf("%s: %d security finding(s)", string(policy), len(findings))
	}
	return nil
}
