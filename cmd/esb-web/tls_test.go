package main

import (
	"crypto/tls"
	"testing"
)

func TestWebTLSSettingsFromEnv(t *testing.T) {
	t.Setenv("ESB_WEB_TLS_CERT", "")
	t.Setenv("ESB_WEB_TLS_KEY", "")
	cfg, err := tlsSettingsFromEnv("ESB_WEB_TLS_CERT", "ESB_WEB_TLS_KEY")
	if err != nil || cfg.enabled() {
		t.Fatalf("no TLS vars: want disabled, got %+v err=%v", cfg, err)
	}

	t.Setenv("ESB_WEB_TLS_CERT", "/tmp/web.crt")
	if _, err := tlsSettingsFromEnv("ESB_WEB_TLS_CERT", "ESB_WEB_TLS_KEY"); err == nil {
		t.Fatal("cert without key must be rejected")
	}
	t.Setenv("ESB_WEB_TLS_CERT", "")
	t.Setenv("ESB_WEB_TLS_KEY", "/tmp/web.key")
	if _, err := tlsSettingsFromEnv("ESB_WEB_TLS_CERT", "ESB_WEB_TLS_KEY"); err == nil {
		t.Fatal("key without cert must be rejected")
	}

	t.Setenv("ESB_WEB_TLS_CERT", "/tmp/web.crt")
	t.Setenv("ESB_WEB_TLS_KEY", "/tmp/web.key")
	cfg, err = tlsSettingsFromEnv("ESB_WEB_TLS_CERT", "ESB_WEB_TLS_KEY")
	if err != nil || !cfg.enabled() || cfg.Config.MinVersion != tls.VersionTLS12 {
		t.Fatalf("configured TLS: got %+v err=%v", cfg, err)
	}
}
