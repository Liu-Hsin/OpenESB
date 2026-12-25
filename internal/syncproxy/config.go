package syncproxy

import (
	"log/slog"
	"os"
	"time"

	"github.com/openesb/forwardmq/internal/ssrf"
)

type HandlerConfig struct {
	StrictSSRF            bool
	SSRFAllowlist         ssrf.Allowlist
	MaxBodyBytes          int64
	MaxTimeoutMS          int
	ConnectTimeout        time.Duration
	ResponseHeaderTimeout time.Duration
	SensitiveHeaders      []string
	PassThroughHeaders    []string
	Logger                *slog.Logger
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
		c.SensitiveHeaders = []string{"Authorization", "Cookie", "X-Api-Key"}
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
	return c
}
