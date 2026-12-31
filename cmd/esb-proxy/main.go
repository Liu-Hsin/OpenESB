package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openesb/forwardmq/internal/auditstore"
	"github.com/openesb/forwardmq/internal/configstore"
	"github.com/openesb/forwardmq/internal/syncproxy"
	"github.com/openesb/forwardmq/pkg/esb"
)

type noopAuditRepo struct{}

func (noopAuditRepo) Insert(context.Context, *esb.CallLog) (int64, error) { return 0, nil }
func (noopAuditRepo) GetByID(context.Context, int64) (*esb.CallLog, error) {
	return nil, esb.ErrNotFound
}
func (noopAuditRepo) ExistsSuccessfulRequest(context.Context, string, string) (bool, error) {
	return false, nil
}
func (noopAuditRepo) Query(context.Context, esb.LogQuery) ([]esb.CallLog, int64, error) {
	return nil, 0, nil
}

const auditDSNRequiredMessage = "MySQL audit DSN is required: set ESB_MYSQL_DSN. " +
	"Using ESB_ALLOW_NO_AUDIT=true for explicit degradation disables BOTH audit logging (including manual retry audit records) " +
	"and request_id idempotency replay protection (esb_request_claim deduplication placeholder), which risks duplicate submissions; " +
	"it is allowed ONLY for demos or emergencies — production must configure ESB_MYSQL_DSN and alert on esb_audit_disabled == 1"

// resolveAuditRepo enforces fail-closed audit startup: an empty ESB_MYSQL_DSN
// is a configuration error unless ESB_ALLOW_NO_AUDIT=true explicitly opts into
// running without audit logging and request_id replay protection.
func resolveAuditRepo(cfg proxyConfig, logger *slog.Logger) (esb.AuditRepo, *auditstore.AsyncStore, error) {
	if strings.TrimSpace(cfg.MySQLDSN) == "" {
		if !envBool("ESB_ALLOW_NO_AUDIT", false) {
			return nil, nil, errors.New(auditDSNRequiredMessage)
		}
		logger.Warn("AUDIT DISABLED: ESB_ALLOW_NO_AUDIT=true with empty ESB_MYSQL_DSN; " +
			"WARNING SIDE EFFECTS: full auditing (including manual retry audit records), request_id idempotency protection, " +
			"and the esb_request_claim deduplication placeholder are ALL OFF, " +
			"so duplicate submissions can be forwarded repeatedly; " +
			"this mode is ONLY for demos or emergencies — production MUST configure ESB_MYSQL_DSN " +
			"and alert on esb_audit_disabled == 1; /healthz/ready reports degraded=true")
		syncproxy.SetAuditDisabled(true)
		return noopAuditRepo{}, nil, nil
	}
	asyncStore, err := auditstore.NewAsync(auditstore.AsyncConfig{
		DSN: cfg.MySQLDSN, QueueSize: cfg.QueueSize,
		BatchSize: cfg.BatchSize, FlushInterval: time.Duration(cfg.FlushMS) * time.Millisecond,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("initialize async audit writer: %w", err)
	}
	syncproxy.SetAuditDisabled(false)
	return asyncStore, asyncStore, nil
}

type proxyConfig struct {
	Addr                  string
	SQLitePath            string
	MySQLDSN              string
	InternalToken         string
	StrictSSRF            bool
	TimeoutMS             int
	MaxBodyBytes          int64
	QueueSize             int
	BatchSize             int
	FlushMS               int
	GlobalQPS             int
	TenantQPS             int
	RateLimitTenants      int
	CircuitEnabled        bool
	CircuitWindowMS       int
	CircuitErrorRate      float64
	CircuitMinSamples     int
	CircuitCooldownMS     int
	CircuitProbes         int
	ReadyMaxAuditFailures int64
	MetricsToken          string
	PassThroughHeaders    []string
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

func envBool(key string, fallback bool) bool {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		if parsed, err := strconv.ParseBool(value); err == nil {
			return parsed
		}
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		if parsed, err := strconv.ParseFloat(value, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func envStringList(key string) []string {
	raw := os.Getenv(key)
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	seen := make(map[string]bool)
	var values []string
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		lower := strings.ToLower(item)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		values = append(values, item)
	}
	return values
}

func loadConfig() proxyConfig {
	errorRate := envFloat("ESB_CIRCUIT_ERROR_RATE", 0)
	return proxyConfig{
		Addr:                  envString("ESB_PROXY_ADDR", ":8080"),
		SQLitePath:            envString("ESB_SQLITE_PATH", "./data/esb_config.db"),
		MySQLDSN:              strings.TrimSpace(os.Getenv("ESB_MYSQL_DSN")),
		InternalToken:         os.Getenv("ESB_INTERNAL_TOKEN"),
		StrictSSRF:            envBool("ESB_STRICT_SSRF", true),
		TimeoutMS:             envInt("ESB_REQUEST_TIMEOUT_MS", 10000),
		MaxBodyBytes:          int64(envInt("ESB_MAX_BODY_BYTES", 1<<20)),
		QueueSize:             envInt("ESB_AUDIT_QUEUE_SIZE", 8192),
		BatchSize:             envInt("ESB_AUDIT_BATCH_SIZE", 64),
		FlushMS:               envInt("ESB_AUDIT_FLUSH_MS", 200),
		GlobalQPS:             envInt("ESB_GLOBAL_QPS", 0),
		TenantQPS:             envInt("ESB_TENANT_QPS", 0),
		RateLimitTenants:      envInt("ESB_RATE_LIMIT_TENANTS", 4096),
		CircuitEnabled:        errorRate > 0,
		CircuitWindowMS:       envInt("ESB_CIRCUIT_WINDOW_SEC", 10) * 1000,
		CircuitErrorRate:      errorRate,
		CircuitMinSamples:     envInt("ESB_CIRCUIT_MIN_SAMPLES", 10),
		CircuitCooldownMS:     envInt("ESB_CIRCUIT_COOLDOWN_SEC", 30) * 1000,
		CircuitProbes:         envInt("ESB_CIRCUIT_PROBES", 3),
		ReadyMaxAuditFailures: int64(envInt("ESB_READY_MAX_AUDIT_FAILURES", 0)),
		MetricsToken:          strings.TrimSpace(os.Getenv("ESB_METRICS_TOKEN")),
		PassThroughHeaders:    envStringList("ESB_PASS_THROUGH_HEADERS"),
	}
}

func auditStatsProvider(store *auditstore.AsyncStore) syncproxy.AuditStatsProvider {
	if store == nil {
		return nil
	}
	return store
}

func newHandler(cfg proxyConfig, cfgRepo esb.ConfigRepo, auditRepo esb.AuditRepo, asyncStore *auditstore.AsyncStore) http.Handler {
	proxy := syncproxy.NewHandler(syncproxy.HandlerConfig{
		StrictSSRF:         cfg.StrictSSRF,
		MaxBodyBytes:       cfg.MaxBodyBytes,
		MaxTimeoutMS:       cfg.TimeoutMS,
		PassThroughHeaders: cfg.PassThroughHeaders,
		GlobalQPS:          cfg.GlobalQPS,
		TenantQPS:          cfg.TenantQPS,
		RateLimitTenants:   cfg.RateLimitTenants,
		CircuitEnabled:     cfg.CircuitEnabled,
		CircuitWindow:      time.Duration(cfg.CircuitWindowMS) * time.Millisecond,
		CircuitErrorRate:   cfg.CircuitErrorRate,
		CircuitMinSamples:  cfg.CircuitMinSamples,
		CircuitCooldown:    time.Duration(cfg.CircuitCooldownMS) * time.Millisecond,
		CircuitProbes:      cfg.CircuitProbes,
	}, cfgRepo, auditRepo)

	if asyncStore != nil {
		syncproxy.SetDedupFallbackSource(asyncStore.DedupFallbacks)
	} else {
		syncproxy.SetDedupFallbackSource(nil)
	}

	mux := http.NewServeMux()
	mux.Handle("/Esb/Service/", proxy)
	if cfg.InternalToken != "" {
		mux.Handle("/internal/retry", syncproxy.NewInternalRetryHandler(proxy, cfg.InternalToken))
	}
	mux.Handle("/healthz/live", syncproxy.LiveHandler("proxy"))
	mux.Handle("/healthz/ready", syncproxy.ReadyHandler("proxy",
		syncproxy.ProxyReadyCheck(cfgRepo, auditStatsProvider(asyncStore), cfg.ReadyMaxAuditFailures)))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		healthy := true
		sqliteOK := true
		if pinger, ok := cfgRepo.(interface{ Ping(context.Context) error }); ok {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			sqliteOK = pinger.Ping(ctx) == nil
			cancel()
		}
		healthy = sqliteOK
		status := "ok"
		if !healthy {
			status = "error"
		}
		body := map[string]any{"status": status, "sqlite": sqliteOK, "role": "proxy"}
		if asyncStore != nil {
			written, dropped, failed, queued := asyncStore.Stats()
			body["audit_async"] = map[string]any{
				"written": written, "dropped": dropped, "failed": failed, "queued": queued,
			}
		} else {
			body["audit_async"] = "disabled"
			body["audit_disabled"] = true
			body["degraded"] = true
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if !healthy {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.Handle("/metrics", newMetricsHandler(cfg.MetricsToken))
	return mux
}

// newMetricsHandler serves Prometheus metrics only to loopback callers or to
// callers presenting the shared ESB_METRICS_TOKEN. When no token is
// configured the endpoint is loopback-only. /healthz* keeps its own
// unauthenticated semantics.
func newMetricsHandler(token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !metricsAccessAllowed(token, r) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code":    "FORBIDDEN",
				"message": "metrics endpoint requires loopback access or a valid metrics token",
			})
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = syncproxy.WritePrometheus(w)
	})
}

func metricsAccessAllowed(token string, r *http.Request) bool {
	if ip := remoteIP(r.RemoteAddr); ip != nil && ip.IsLoopback() {
		return true
	}
	if token == "" {
		return false
	}
	presented := strings.TrimSpace(r.Header.Get("X-Metrics-Token"))
	if presented == "" {
		authorization := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(authorization) > 7 && strings.EqualFold(authorization[:7], "bearer ") {
			presented = strings.TrimSpace(authorization[7:])
		}
	}
	if presented == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1
}

func remoteIP(addr string) net.IP {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return net.ParseIP(strings.Trim(host, "[]"))
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cfg := loadConfig()
	tp, err := syncproxy.InitTracer(syncproxy.TraceConfigFromEnv("esb-proxy"))
	if err != nil {
		logger.Warn("esb-proxy OTel tracer unavailable", "error", err)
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
		logger.Error("proxy cannot start without SQLite config", "error", err)
		os.Exit(1)
	}
	defer cfgRepo.Close()

	auditRepo, asyncStore, err := resolveAuditRepo(cfg, logger)
	if err != nil {
		logger.Error("proxy cannot start: audit repository misconfigured", "error", err)
		os.Exit(1)
	}
	if asyncStore != nil {
		defer asyncStore.Close()
	}

	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           newHandler(cfg, cfgRepo, auditRepo, asyncStore),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      time.Duration(cfg.TimeoutMS+5000) * time.Millisecond,
		IdleTimeout:       90 * time.Second,
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	tlsCfg, err := tlsSettingsFromEnv("ESB_PROXY_TLS_CERT", "ESB_PROXY_TLS_KEY")
	if err != nil {
		logger.Error("esb-proxy invalid TLS configuration", "error", err)
		os.Exit(1)
	}
	logger.Info("esb-proxy listening", "addr", cfg.Addr, "strict_ssrf", cfg.StrictSSRF, "async_audit", cfg.MySQLDSN != "")
	if err := listenAndServe(server, tlsCfg, logger, "esb-proxy"); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("esb-proxy stopped", "error", err)
		os.Exit(1)
	}
}
