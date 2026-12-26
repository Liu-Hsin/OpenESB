package main

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// tlsSettings carries the certificate pair and TLS policy for one process.
// A nil Config means plaintext HTTP (the zero-breakage default).
type tlsSettings struct {
	CertFile string
	KeyFile  string
	Config   *tls.Config
}

func (s tlsSettings) enabled() bool {
	return s.Config != nil
}

// tlsSettingsFromEnv enables TLS only when both the certificate and the key
// are configured. Configuring just one side is a misconfiguration: fail fast
// instead of silently falling back to plaintext.
func tlsSettingsFromEnv(certEnv, keyEnv string) (tlsSettings, error) {
	cert := strings.TrimSpace(os.Getenv(certEnv))
	key := strings.TrimSpace(os.Getenv(keyEnv))
	if cert == "" && key == "" {
		return tlsSettings{}, nil
	}
	if cert == "" || key == "" {
		return tlsSettings{}, fmt.Errorf("%s and %s must be configured together", certEnv, keyEnv)
	}
	return tlsSettings{
		CertFile: cert,
		KeyFile:  key,
		Config:   &tls.Config{MinVersion: tls.VersionTLS12},
	}, nil
}

// listenAndServe serves TLS when configured and plaintext otherwise.
func listenAndServe(server *http.Server, cfg tlsSettings, logger *slog.Logger, role string) error {
	if cfg.enabled() {
		server.TLSConfig = cfg.Config
		logger.Info(role+" listening with TLS", "addr", server.Addr)
		return server.ListenAndServeTLS(cfg.CertFile, cfg.KeyFile)
	}
	return server.ListenAndServe()
}
