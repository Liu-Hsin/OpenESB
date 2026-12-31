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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openesb/forwardmq/internal/admin"
	"github.com/openesb/forwardmq/internal/auditstore"
	"github.com/openesb/forwardmq/internal/configstore"
	"github.com/openesb/forwardmq/internal/syncproxy"
	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/password"
	"github.com/openesb/forwardmq/pkg/secretbox"
)

type adminConfig struct {
	Addr          string
	SQLitePath    string
	MySQLDSN      string
	APIToken      string
	ProxyURL      string
	InternalToken string
	StrictSSRF    bool
	BootstrapUser string
	BootstrapPass string
	BootstrapName string

	AdminAuditRetentionDays     int
	AdminAuditRetentionInterval time.Duration
}

func envString(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil {
			return parsed
		}
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		if parsed, err := time.ParseDuration(value); err == nil {
			return parsed
		}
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
		Addr:          envString("ESB_ADMIN_ADDR", "127.0.0.1:8081"),
		SQLitePath:    envString("ESB_SQLITE_PATH", "./data/esb_config.db"),
		MySQLDSN:      strings.TrimSpace(os.Getenv("ESB_MYSQL_DSN")),
		APIToken:      os.Getenv("ESB_ADMIN_TOKEN"),
		ProxyURL:      envString("ESB_PROXY_URL", "http://127.0.0.1:8080"),
		InternalToken: os.Getenv("ESB_INTERNAL_TOKEN"),
		StrictSSRF:    envBool("ESB_STRICT_SSRF", true),
		BootstrapUser: strings.TrimSpace(os.Getenv("ESB_ADMIN_USERNAME")),
		BootstrapPass: os.Getenv("ESB_ADMIN_PASSWORD"),
		BootstrapName: strings.TrimSpace(os.Getenv("ESB_ADMIN_DISPLAY_NAME")),

		AdminAuditRetentionDays:     envInt("ESB_ADMIN_AUDIT_RETENTION_DAYS", 0),
		AdminAuditRetentionInterval: envDuration("ESB_AUDIT_RETENTION_INTERVAL", adminAuditPurgeInterval),
	}
}

// ensureBootstrapAccount creates the first administrator account when the
// configuration database has none. Without it a fresh deployment would have
// no way to sign in to the management console.
//
// The credentials are taken from the environment so that no default
// password is ever baked into the binary.
func ensureBootstrapAccount(ctx context.Context, repo esb.AccountRepo, logger *slog.Logger) error {
	accounts, err := repo.ListAccounts(ctx)
	if err != nil {
		return err
	}
	if len(accounts) > 0 {
		return nil
	}
	username := strings.TrimSpace(os.Getenv("ESB_ADMIN_USERNAME"))
	secret := os.Getenv("ESB_ADMIN_PASSWORD")
	if username == "" || secret == "" {
		logger.Warn("no administrator account exists; set ESB_ADMIN_USERNAME and ESB_ADMIN_PASSWORD to create the first one")
		return nil
	}
	displayName := strings.TrimSpace(os.Getenv("ESB_ADMIN_DISPLAY_NAME"))
	if displayName == "" {
		displayName = "Administrator"
	}
	hashed, err := password.Hash(secret)
	if err != nil {
		return err
	}
	account := &esb.Account{
		Username:     username,
		DisplayName:  displayName,
		Role:         esb.RoleAdmin,
		Enabled:      true,
		PasswordHash: hashed,
	}
	if err := repo.CreateAccount(ctx, account); err != nil {
		return err
	}
	logger.Info("created the initial administrator account", "username", username)
	return nil
}

// sessionPurgeInterval is how often expired login sessions are removed from
// the configuration database.
const sessionPurgeInterval = time.Hour

// adminAuditPurgeInterval is the fallback period for sys_admin_audit retention
// cleanup when ESB_AUDIT_RETENTION_INTERVAL is not set.
const adminAuditPurgeInterval = time.Hour

// sessionPurger is the subset of esb.AccountRepo required for periodic
// session cleanup.
type sessionPurger interface {
	PurgeExpiredSessions(ctx context.Context, now int64) error
}

// runSessionPurger removes expired sessions once immediately and then on
// every interval tick until ctx is cancelled. It is meant to run in a
// background goroutine so sys_account_session does not grow without bound.
func runSessionPurger(ctx context.Context, repo sessionPurger, interval time.Duration, logger *slog.Logger) {
	if repo == nil || interval <= 0 {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	purge := func() {
		if err := repo.PurgeExpiredSessions(ctx, time.Now().UnixMilli()); err != nil && ctx.Err() == nil {
			logger.Warn("purge expired sessions failed", "error", err)
		}
	}
	purge()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			purge()
		}
	}
}

// adminAuditPurger is the subset of esb.AdminAuditRepo required for periodic
// sys_admin_audit cleanup.
type adminAuditPurger interface {
	DeleteAdminAuditBefore(ctx context.Context, cutoffMillis int64) (int64, error)
}

// runAdminAuditPurger removes sys_admin_audit rows older than the configured
// retention window once immediately and then on every interval tick until ctx
// is cancelled. days <= 0 disables it so administrative audit history is kept
// forever by default.
func runAdminAuditPurger(ctx context.Context, repo adminAuditPurger, days int, interval time.Duration, logger *slog.Logger) {
	if repo == nil || days <= 0 {
		return
	}
	if interval <= 0 {
		interval = adminAuditPurgeInterval
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("admin audit retention job started", "days", days, "interval", interval.String())
	purge := func() {
		cutoff := time.Now().AddDate(0, 0, -days).UnixMilli()
		removed, err := repo.DeleteAdminAuditBefore(ctx, cutoff)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("admin audit retention purge failed", "error", err)
			}
			return
		}
		if removed > 0 {
			logger.Info("admin audit retention purge removed expired rows", "deleted", removed, "days", days)
		}
	}
	purge()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			purge()
		}
	}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cfg := loadConfig()
	tp, traceErr := syncproxy.InitTracer(syncproxy.TraceConfigFromEnv("esb-admin"))
	if traceErr != nil {
		logger.Warn("esb-admin OTel tracer unavailable", "error", traceErr)
	}
	if tp != nil {
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = syncproxy.ShutdownTracer(shutdownCtx, tp)
		}()
	}
	cfgRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: cfg.SQLitePath})
	if err != nil {
		logger.Error("esb-admin cannot start without SQLite config", "error", err)
		os.Exit(1)
	}
	defer cfgRepo.Close()

	var auditRepo esb.AuditRepo
	var mysqlAuditStore *auditstore.MySQLStore
	if cfg.MySQLDSN != "" {
		lazy, err := auditstore.NewLazyMySQL(auditstore.MySQLConfig{DSN: cfg.MySQLDSN})
		if err != nil {
			logger.Error("esb-admin cannot initialize audit driver", "error", err)
			os.Exit(1)
		}
		defer lazy.Close()
		auditRepo = lazy
		mysqlAuditStore = lazy
		// Best-effort pool priming: keeps the first admin log query from
		// racing a cold or OS-reaped connection. Never blocks startup.
		lazy.Warmup(2, logger)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	handler := admin.NewHandlerWithAccounts(admin.AdminConfig{
		APIToken: cfg.APIToken, StrictSSRF: cfg.StrictSSRF, StrictSSRFSet: true, DisableStatic: true,
	}, cfgRepo, auditRepo, cfgRepo, admin.NewHTTPRetryer(cfg.ProxyURL, cfg.InternalToken))
	handler = syncproxy.HealthRoutes(handler, "admin", syncproxy.AdminReadyCheck(cfgRepo, auditRepo))
	handler = admin.SecurityHeaders(handler)
	handler = syncproxy.TraceMiddleware(handler, "Esb/Admin/HTTP")

	if err := ensureBootstrapAccount(ctx, cfgRepo, logger); err != nil {
		logger.Error("esb-admin could not prepare the administrator account", "error", err)
		os.Exit(1)
	}
	go runSessionPurger(ctx, cfgRepo, sessionPurgeInterval, logger)
	go auditstore.NewStoreRetentionJob(mysqlAuditStore, auditstore.RetentionConfigFromEnv(), logger).Run(ctx)
	go runAdminAuditPurger(ctx, cfgRepo, cfg.AdminAuditRetentionDays, cfg.AdminAuditRetentionInterval, logger)

	accounts, err := cfgRepo.ListAccounts(ctx)
	if err != nil {
		logger.Error("esb-admin could not verify administrator accounts", "error", err)
		os.Exit(1)
	}
	if err := admin.ApplySecurityPolicy(logger, admin.SecurityConfig{
		AdminPassword:  cfg.BootstrapPass,
		AdminToken:     cfg.APIToken,
		InternalToken:  cfg.InternalToken,
		CredentialKey:  os.Getenv(secretbox.MasterKeyEnv),
		CredentialKeys: os.Getenv(secretbox.KeyringEnv),
		StrictSSRF:     cfg.StrictSSRF,
		HasAccountRepo: len(accounts) > 0,
	}); err != nil {
		logger.Error("esb-admin refused to start by security policy", "error", err)
		os.Exit(1)
	}

	server := newAdminServer(cfg.Addr, handler)
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	tlsCfg, err := tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY")
	if err != nil {
		logger.Error("esb-admin invalid TLS configuration", "error", err)
		os.Exit(1)
	}
	logger.Info("esb-admin listening", "addr", cfg.Addr, "proxy", cfg.ProxyURL, "audit_configured", cfg.MySQLDSN != "")
	if err := listenAndServe(server, tlsCfg, logger, "esb-admin"); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("esb-admin stopped", "error", err)
		os.Exit(1)
	}
}

// adminWriteTimeout bounds how long a response may take to be written. It
// deliberately exceeds the 30s HTTPRetryer client timeout so a slow proxy
// retry can still produce a complete response before the connection is cut.
const adminWriteTimeout = 60 * time.Second

func newAdminServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      adminWriteTimeout,
		IdleTimeout:       90 * time.Second,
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
