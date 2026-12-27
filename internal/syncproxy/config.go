package syncproxy

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/openesb/forwardmq/internal/retry"
)

// defaultSensitiveHeaders are masked in every audited request/response header
// unless a caller supplies an explicit SensitiveHeaders list.
var defaultSensitiveHeaders = []string{
	"Authorization", "Cookie", "X-Api-Key",
	"Set-Cookie", "Proxy-Authorization", "X-CSRF-Token", "X-Auth-Token",
	"X-ESB-Signature", "X-Internal-Token", "X-Admin-Token",
}

type HandlerConfig struct {
	StrictSSRF            bool
	MaxBodyBytes          int64
	MaxTimeoutMS          int
	ConnectTimeout        time.Duration
	ResponseHeaderTimeout time.Duration
	SensitiveHeaders      []string
	AuditMaskFields       []string
	PassThroughHeaders    []string
	GlobalQPS             int
	TenantQPS             int
	RateLimitTenants      int
	CircuitEnabled        bool
	CircuitWindow         time.Duration
	CircuitErrorRate      float64
	CircuitMinSamples     int
	CircuitCooldown       time.Duration
	CircuitProbes         int
	Logger                *slog.Logger
	// DataAuth optionally injects inbound authentication settings. When nil
	// the settings are read from ESB_DATA_AUTH_SECRET / ESB_DATA_AUTH_REQUIRED.
	DataAuth *DataAuthConfig
	// TraceIDFromContext optionally extracts an infrastructure trace ID from
	// the request context. When nil, log fields carry an empty trace_id.
	TraceIDFromContext func(context.Context) string
}

func (c HandlerConfig) withDefaults() HandlerConfig {
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = 1 << 20
	}
	if c.MaxTimeoutMS <= 0 {
		c.MaxTimeoutMS = 30000
	}
	if c.ConnectTimeout <= 0 {
		c.ConnectTimeout = 3 * time.Second
	}
	if c.ResponseHeaderTimeout <= 0 {
		c.ResponseHeaderTimeout = 5 * time.Second
	}
	if c.SensitiveHeaders == nil {
		c.SensitiveHeaders = append([]string(nil), defaultSensitiveHeaders...)
	}
	if c.AuditMaskFields == nil {
		c.AuditMaskFields = auditMaskFieldsFromEnv()
	}
	if c.RateLimitTenants <= 0 {
		c.RateLimitTenants = 4096
	}
	if c.TraceIDFromContext == nil {
		c.TraceIDFromContext = TraceIDFromContext
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
			ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
				if attr.Key == slog.TimeKey {
					attr.Key = "ts"
				}
				return attr
			},
		}))
	}
	if c.DataAuth == nil {
		auth := DataAuthConfigFromEnv()
		c.DataAuth = &auth
	} else {
		copied := *c.DataAuth
		c.DataAuth = &copied
	}
	*c.DataAuth = c.DataAuth.withDefaults()
	return c
}

func (c HandlerConfig) circuitConfig() retry.CircuitConfig {
	return retry.CircuitConfig{
		Window:     c.CircuitWindow,
		ErrorRate:  c.CircuitErrorRate,
		MinSamples: c.CircuitMinSamples,
		Cooldown:   c.CircuitCooldown,
		Probes:     c.CircuitProbes,
	}
}
