package admin

import "github.com/openesb/forwardmq/internal/ssrf"

type AdminConfig struct {
	WebDir        string
	APIToken      string
	StrictSSRF    bool
	StrictSSRFSet bool
	SSRFAllowlist ssrf.Allowlist
}

func (c AdminConfig) withDefaults() AdminConfig {
	if c.WebDir == "" {
		c.WebDir = "./web/dist"
	}
	if !c.StrictSSRFSet {
		c.StrictSSRF = true
	}
	return c
}
