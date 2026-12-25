package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openesb/forwardmq/internal/admin"
	"github.com/openesb/forwardmq/internal/auditstore"
	"github.com/openesb/forwardmq/internal/configstore"
	"github.com/openesb/forwardmq/pkg/esb"
)

type adminConfig struct {
	Addr          string
	SQLitePath    string
	MySQLDSN      string
	APIToken      string
	ProxyURL      string
	InternalToken string
	StrictSSRF    bool
}

func envString(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		if parsed, err := strconv.ParseBool(value); err == nil {
			return parsed
		}
	}
	return fallback
}

func loadConfig() adminConfig {
	return adminConfig{
		Addr:          envString("ESB_ADMIN_ADDR", ":8081"),
		SQLitePath:    envString("ESB_SQLITE_PATH", "./data/esb_config.db"),
		MySQLDSN:      strings.TrimSpace(os.Getenv("ESB_MYSQL_DSN")),
		APIToken:      os.Getenv("ESB_ADMIN_TOKEN"),
		ProxyURL:      envString("ESB_PROXY_URL", "http://127.0.0.1:8080"),
		InternalToken: os.Getenv("ESB_INTERNAL_TOKEN"),
		StrictSSRF:    envBool("ESB_STRICT_SSRF", true),
	}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cfg := loadConfig()
	cfgRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: cfg.SQLitePath})
	if err != nil {
		logger.Error("esb-admin cannot start without SQLite config", "error", err)
		os.Exit(1)
	}
	defer cfgRepo.Close()

	var auditRepo esb.AuditRepo
	if cfg.MySQLDSN != "" {
		lazy, err := auditstore.NewLazyMySQL(auditstore.MySQLConfig{DSN: cfg.MySQLDSN})
		if err != nil {
			logger.Error("esb-admin cannot initialize audit driver", "error", err)
			os.Exit(1)
		}
		defer lazy.Close()
		auditRepo = lazy
	}

	handler := admin.NewHandler(admin.AdminConfig{
		APIToken: cfg.APIToken, StrictSSRF: cfg.StrictSSRF, StrictSSRFSet: true, DisableStatic: true,
	}, cfgRepo, auditRepo, admin.NewHTTPRetryer(cfg.ProxyURL, cfg.InternalToken))

	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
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
	logger.Info("esb-admin listening", "addr", cfg.Addr, "proxy", cfg.ProxyURL, "audit_configured", cfg.MySQLDSN != "")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("esb-admin stopped", "error", err)
		os.Exit(1)
	}
}
