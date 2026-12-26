package main

import (
	"context"
	"errors"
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
	server := &http.Server{
		Addr:              addr,
		Handler:           syncproxy.TraceMiddleware(newWebHealthHandler(dir, newWebHandler(dir, upstream, logger)), "Esb/Web/HTTP"),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	logger.Info("esb-web listening", "addr", addr, "dir", dir, "admin_upstream", upstreamLabel)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("esb-web stopped", "error", err)
		os.Exit(1)
	}
}
