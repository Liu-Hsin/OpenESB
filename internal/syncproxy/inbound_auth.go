package syncproxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	inboundTimestampHeader = "X-ESB-Timestamp"
	inboundSignatureHeader = "X-ESB-Signature"
	inboundSignaturePrefix = "sha256="
	defaultInboundSkew     = 300 * time.Second
)

// DataAuthConfig controls data-plane inbound authentication.
//
// A per-system key is derived from Secret with HMAC-SHA256(secret, system_code),
// so a signature issued for one calling system cannot be replayed as another.
// When Required is false the whole check is bypassed, keeping existing
// deployments and deploy.ps1 regressions unchanged.
type DataAuthConfig struct {
	Secret    string
	Required  bool
	ClockSkew time.Duration
	Now       func() time.Time
}

// DataAuthConfigFromEnv reads ESB_DATA_AUTH_SECRET and ESB_DATA_AUTH_REQUIRED.
// When ESB_DATA_AUTH_REQUIRED is unset or empty, requiring authentication is
// derived from the presence of ESB_DATA_AUTH_SECRET so a configured secret is
// never silently ignored. An explicit true/false value always wins.
func DataAuthConfigFromEnv() DataAuthConfig {
	secret := strings.TrimSpace(os.Getenv("ESB_DATA_AUTH_SECRET"))
	return DataAuthConfig{
		Secret:   secret,
		Required: parseEnvBool("ESB_DATA_AUTH_REQUIRED", secret != ""),
	}
}

func (c DataAuthConfig) withDefaults() DataAuthConfig {
	if c.ClockSkew <= 0 {
		c.ClockSkew = defaultInboundSkew
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

// deriveDataAuthKey returns the HMAC key bound to one system code.
func deriveDataAuthKey(secret, systemCode string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(systemCode))
	return mac.Sum(nil)
}

// inboundSignaturePayload builds the canonical string covered by a signature.
// Fields are joined with '\n': method, request_id, system_code, service_id,
// timestamp, path, canonical (sorted) query string, body. Binding the method,
// path and query prevents a valid signature from being replayed against a
// different HTTP method or with extra query parameters.
func inboundSignaturePayload(method, requestID, systemCode, serviceID, timestamp, path, query string, body []byte) []byte {
	var builder strings.Builder
	builder.Grow(len(method) + len(requestID) + len(systemCode) + len(serviceID) +
		len(timestamp) + len(path) + len(query) + len(body) + 7)
	for _, field := range []string{method, requestID, systemCode, serviceID, timestamp, path, query} {
		builder.WriteString(field)
		builder.WriteByte('\n')
	}
	builder.Write(body)
	return []byte(builder.String())
}

func computeInboundSignature(secret, method, requestID, systemCode, serviceID, timestamp, path, query string, body []byte) []byte {
	mac := hmac.New(sha256.New, deriveDataAuthKey(secret, systemCode))
	_, _ = mac.Write(inboundSignaturePayload(method, requestID, systemCode, serviceID, timestamp, path, query, body))
	return mac.Sum(nil)
}

func signInboundRequest(secret, method, requestID, systemCode, serviceID, timestamp, path, query string, body []byte) string {
	return inboundSignaturePrefix + hex.EncodeToString(
		computeInboundSignature(secret, method, requestID, systemCode, serviceID, timestamp, path, query, body))
}

// authenticateInbound verifies the timestamp window and constant-time HMAC
// signature of an inbound request. It is a no-op unless Required is true.
func authenticateInbound(header http.Header, method, requestID, systemCode, serviceID, path, query string, body []byte, cfg DataAuthConfig) error {
	if !cfg.Required {
		return nil
	}
	if cfg.Secret == "" {
		return errors.New("ESB_DATA_AUTH_SECRET is not configured")
	}
	cfg = cfg.withDefaults()
	timestamp := strings.TrimSpace(header.Get(inboundTimestampHeader))
	if timestamp == "" {
		return errors.New("missing X-ESB-Timestamp")
	}
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("invalid X-ESB-Timestamp")
	}
	now := cfg.Now().Unix()
	var delta int64
	if unix > now {
		delta = unix - now
	} else {
		delta = now - unix
	}
	maxSkewSeconds := int64(cfg.ClockSkew / time.Second)
	if delta > maxSkewSeconds {
		return errors.New("X-ESB-Timestamp outside allowed window")
	}
	signature := strings.TrimSpace(header.Get(inboundSignatureHeader))
	if !strings.HasPrefix(signature, inboundSignaturePrefix) {
		return errors.New("missing or invalid X-ESB-Signature")
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(signature, inboundSignaturePrefix))
	if err != nil || len(provided) != sha256.Size {
		return errors.New("invalid X-ESB-Signature")
	}
	expected := computeInboundSignature(cfg.Secret, method, requestID, systemCode, serviceID, timestamp, path, query, body)
	if !hmac.Equal(provided, expected) {
		return errors.New("inbound signature mismatch")
	}
	return nil
}
