package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/openesb/forwardmq/internal/syncproxy"
)

const webContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

// securityHeaders adds the baseline browser hardening headers to every
// response, including static assets, proxied API replies and errors.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Content-Security-Policy", webContentSecurityPolicy)
		if r.TLS != nil {
			header.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// newWebServer builds the esb-web HTTP server. WriteTimeout bounds slow
// responses; it sits above the 30s admin upstream response header timeout so
// a proxied request can still complete or return its own 502/504.
func newWebServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
}

func newWebHealthHandler(dir string, next http.Handler) http.Handler {
	return syncproxy.HealthRoutes(next, "web", syncproxy.WebReadyCheck(dir))
}

func newStaticHandler(root string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			http.Error(w, "static root unavailable", http.StatusInternalServerError)
			return
		}
		requestPath := strings.TrimPrefix(r.URL.Path, "/")
		cleaned := filepath.Clean(filepath.FromSlash(requestPath))
		if cleaned == "." {
			cleaned = "index.html"
		}
		full := filepath.Join(absRoot, cleaned)
		relative, err := filepath.Rel(absRoot, full)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		if info, err := os.Stat(full); err == nil && !info.IsDir() {
			http.ServeFile(w, r, full)
			return
		}
		http.ServeFile(w, r, filepath.Join(absRoot, "index.html"))
	})
}

func envString(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	tp, traceErr := syncproxy.InitTracer(syncproxy.TraceConfigFromEnv("esb-web"))
	if traceErr != nil {
		logger.Warn("esb-web OTel tracer unavailable", "error", traceErr)
	}
	if tp != nil {
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = syncproxy.ShutdownTracer(shutdownCtx, tp)
		}()
	}
	addr := envString("ESB_WEB_ADDR", ":8082")
	dir := envString("ESB_WEB_DIR", "./web/dist")
	upstream, err := parseAdminUpstream(envString("ESB_ADMIN_UPSTREAM", defaultAdminUpstream))
	if err != nil {
		logger.Error("esb-web invalid ESB_ADMIN_UPSTREAM", "error", err)
		os.Exit(1)
	}
	upstreamLabel := "disabled"
	if upstream != nil {
		upstreamLabel = upstream.String()
	}
	server := newWebServer(addr, syncproxy.TraceMiddleware(securityHeaders(newWebHealthHandler(dir, newWebHandler(dir, upstream, logger))), "Esb/Web/HTTP"))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	tlsCfg, err := tlsSettingsFromEnv("ESB_WEB_TLS_CERT", "ESB_WEB_TLS_KEY")
	if err != nil {
		logger.Error("esb-web invalid TLS configuration", "error", err)
		os.Exit(1)
	}
	logger.Info("esb-web listening", "addr", addr, "dir", dir, "admin_upstream", upstreamLabel)
	if err := listenAndServe(server, tlsCfg, logger, "esb-web"); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("esb-web stopped", "error", err)
		os.Exit(1)
	}
}

type tlsSettings struct {
	CertFile string
	KeyFile  string
	Config   *tls.Config
}

func (s tlsSettings) enabled() bool {
	return s.Config != nil
}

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
		CertFile: cert, KeyFile: key,
		Config: &tls.Config{MinVersion: tls.VersionTLS12},
	}, nil
}

func listenAndServe(server *http.Server, cfg tlsSettings, logger *slog.Logger, role string) error {
	if cfg.enabled() {
		server.TLSConfig = cfg.Config
		logger.Info(role+" listening with TLS", "addr", server.Addr)
		return server.ListenAndServeTLS(cfg.CertFile, cfg.KeyFile)
	}
	return server.ListenAndServe()
}
