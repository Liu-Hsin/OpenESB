package main

import (
	"crypto/tls"
	"testing"
)

func TestAdminDefaultAddrIsLoopbackOnly(t *testing.T) {
	t.Setenv("ESB_ADMIN_ADDR", "")
	if got := loadConfig().Addr; got != "127.0.0.1:8081" {
		t.Fatalf("default admin addr = %q, want 127.0.0.1:8081", got)
	}
	t.Setenv("ESB_ADMIN_ADDR", ":8091")
	if got := loadConfig().Addr; got != ":8091" {
		t.Fatalf("explicit admin addr = %q, want :8091", got)
	}
}

func TestAdminTLSSettingsFromEnv(t *testing.T) {
	t.Setenv("ESB_ADMIN_TLS_CERT", "")
	t.Setenv("ESB_ADMIN_TLS_KEY", "")
	cfg, err := tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY")
	if err != nil || cfg.enabled() {
		t.Fatalf("no TLS vars: want disabled, got %+v err=%v", cfg, err)
	}

	t.Setenv("ESB_ADMIN_TLS_CERT", "/tmp/admin.crt")
	if _, err := tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY"); err == nil {
		t.Fatal("cert without key must be rejected")
	}
	t.Setenv("ESB_ADMIN_TLS_CERT", "")
	t.Setenv("ESB_ADMIN_TLS_KEY", "/tmp/admin.key")
	if _, err := tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY"); err == nil {
		t.Fatal("key without cert must be rejected")
	}

	t.Setenv("ESB_ADMIN_TLS_CERT", "/tmp/admin.crt")
	t.Setenv("ESB_ADMIN_TLS_KEY", "/tmp/admin.key")
	cfg, err = tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY")
	if err != nil || !cfg.enabled() || cfg.Config.MinVersion != tls.VersionTLS12 {
		t.Fatalf("configured TLS: got %+v err=%v", cfg, err)
	}
}
