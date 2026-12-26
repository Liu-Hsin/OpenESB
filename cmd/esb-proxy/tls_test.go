package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func proxyTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestProxyTLSSettingsFromEnv(t *testing.T) {
	t.Setenv("ESB_PROXY_TLS_CERT", "")
	t.Setenv("ESB_PROXY_TLS_KEY", "")
	cfg, err := tlsSettingsFromEnv("ESB_PROXY_TLS_CERT", "ESB_PROXY_TLS_KEY")
	if err != nil || cfg.enabled() {
		t.Fatalf("no TLS vars: want disabled, got %+v err=%v", cfg, err)
	}

	t.Setenv("ESB_PROXY_TLS_CERT", "/tmp/proxy.crt")
	if _, err := tlsSettingsFromEnv("ESB_PROXY_TLS_CERT", "ESB_PROXY_TLS_KEY"); err == nil {
		t.Fatal("cert without key must be rejected")
	}
	t.Setenv("ESB_PROXY_TLS_CERT", "")
	t.Setenv("ESB_PROXY_TLS_KEY", "/tmp/proxy.key")
	if _, err := tlsSettingsFromEnv("ESB_PROXY_TLS_CERT", "ESB_PROXY_TLS_KEY"); err == nil {
		t.Fatal("key without cert must be rejected")
	}

	t.Setenv("ESB_PROXY_TLS_CERT", " /tmp/proxy.crt ")
	t.Setenv("ESB_PROXY_TLS_KEY", " /tmp/proxy.key ")
	cfg, err = tlsSettingsFromEnv("ESB_PROXY_TLS_CERT", "ESB_PROXY_TLS_KEY")
	if err != nil || !cfg.enabled() || cfg.CertFile != "/tmp/proxy.crt" || cfg.KeyFile != "/tmp/proxy.key" {
		t.Fatalf("configured TLS: got %+v err=%v", cfg, err)
	}
	if cfg.Config.MinVersion != tls.VersionTLS12 {
		t.Fatalf("MinVersion=%x, want TLS 1.2", cfg.Config.MinVersion)
	}
}

func writeProxySelfSignedCert(t *testing.T) (string, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestProxyListenAndServeTLSAndPlaintextFallback(t *testing.T) {
	certPath, keyPath := writeProxySelfSignedCert(t)
	t.Setenv("ESB_PROXY_TLS_CERT", certPath)
	t.Setenv("ESB_PROXY_TLS_KEY", keyPath)
	tlsCfg, err := tlsSettingsFromEnv("ESB_PROXY_TLS_CERT", "ESB_PROXY_TLS_KEY")
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	server := &http.Server{
		Addr:    addr,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "tls-ok") }),
	}
	done := make(chan error, 1)
	go func() { done <- listenAndServe(server, tlsCfg, proxyTestLogger(), "esb-proxy") }()
	defer func() {
		_ = server.Close()
		<-done
	}()

	var conn *tls.Conn
	for attempt := 0; attempt < 20; attempt++ {
		conn, err = tls.DialWithDialer(&net.Dialer{Timeout: 200 * time.Millisecond}, "tcp", addr,
			&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("TLS dial failed: %v", err)
	}
	defer conn.Close()
	if conn.ConnectionState().Version < tls.VersionTLS12 {
		t.Fatalf("negotiated TLS version lower than 1.2: %x", conn.ConnectionState().Version)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	response, err := io.ReadAll(conn)
	if err != nil || string(response) == "" {
		t.Fatalf("TLS request failed: %v %q", err, response)
	}

	// TLS 1.0/1.1 must be refused by the server policy.
	oldConn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", addr,
		&tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS10})
	if err == nil {
		_ = oldConn.Close()
		t.Fatal("TLS 1.0 handshake unexpectedly succeeded")
	}

	// Plaintext fallback must work when no TLS vars are set.
	t.Setenv("ESB_PROXY_TLS_CERT", "")
	t.Setenv("ESB_PROXY_TLS_KEY", "")
	plainCfg, err := tlsSettingsFromEnv("ESB_PROXY_TLS_CERT", "ESB_PROXY_TLS_KEY")
	if err != nil || plainCfg.enabled() {
		t.Fatalf("expected plaintext fallback, got %+v err=%v", plainCfg, err)
	}
	plainLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	plainAddr := plainLn.Addr().String()
	_ = plainLn.Close()
	plainServer := &http.Server{Addr: plainAddr, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "plain-ok")
	})}
	plainDone := make(chan error, 1)
	go func() { plainDone <- listenAndServe(plainServer, plainCfg, proxyTestLogger(), "esb-proxy") }()
	defer func() {
		_ = plainServer.Close()
		<-plainDone
	}()
	var plainResp *http.Response
	for attempt := 0; attempt < 20; attempt++ {
		plainResp, err = http.Get("http://" + plainAddr + "/")
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("plaintext GET failed: %v", err)
	}
	defer plainResp.Body.Close()
	body, _ := io.ReadAll(plainResp.Body)
	if plainResp.StatusCode != http.StatusOK || string(body) != "plain-ok" {
		t.Fatalf("plaintext response = %d %q", plainResp.StatusCode, body)
	}
}
