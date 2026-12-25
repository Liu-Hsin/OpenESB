package main

import (
	"context"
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
	"github.com/openesb/forwardmq/internal/forwarder"
	"github.com/openesb/forwardmq/internal/gateway"
	"github.com/openesb/forwardmq/internal/queue"
	"github.com/openesb/forwardmq/internal/ssrf"
	"github.com/openesb/forwardmq/internal/syncproxy"
)

type appConfig struct {
	Partitions         int               `yaml:"fmq_partitions"`
	QueueCapacity      int               `yaml:"fmq_queue_capacity"`
	WALDir             string            `yaml:"fmq_wal_dir"`
	WALSegmentMB       int               `yaml:"fmq_wal_segment_mb"`
	WALBatchSize       int               `yaml:"fmq_wal_batch_size"`
	WALFlushIntervalMS int               `yaml:"fmq_wal_flush_interval_ms"`
	APIAddr            string            `yaml:"fmq_api_addr"`
	APIKeys            map[string]string `yaml:"fmq_api_keys"`
	SQLitePath         string            `yaml:"-"`
	MySQLDSN           string            `yaml:"-"`
	WebDir             string            `yaml:"-"`
	AdminToken         string            `yaml:"-"`
	RequestTimeoutMS   int               `yaml:"-"`
	MaxBodyBytes       int64             `yaml:"-"`
	ESBStrictSSRF      bool              `yaml:"-"`
	ESBSSRFAllowlist   ssrf.Allowlist    `yaml:"-"`
	GlobalQPS          int               `yaml:"fmq_global_qps"`
	TenantQPS          int               `yaml:"fmq_tenant_qps"`
	Workers            int               `yaml:"fmq_workers"`
	HostConcurrency    int               `yaml:"fmq_host_concurrency"`
	HostQPS            int               `yaml:"fmq_host_qps"`
	StrictSSRF         bool              `yaml:"fmq_strict_ssrf"`
	MaxAttempts        int32             `yaml:"fmq_max_attempts"`
	ConnectTimeoutMS   int               `yaml:"fmq_http_connect_timeout_ms"`
	HeaderTimeoutMS    int               `yaml:"fmq_http_header_timeout_ms"`
	TotalTimeoutMS     int               `yaml:"fmq_http_total_timeout_ms"`
	ShutdownTimeoutMS  int               `yaml:"fmq_shutdown_timeout_ms"`
}

func main() {
	if err := run(context.Background()); err != nil {
		slog.Error("forwardmq stopped", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		os.Exit(1)
	}
}

func run(parent context.Context) error {
	cfg, err := loadConfig(os.Args)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.MySQLDSN) == "" {
		return errors.New("ESB_MYSQL_DSN is required")
	}
	configRepo, err := configstore.NewSQLite(configstore.SQLiteConfig{Path: cfg.SQLitePath})
	if err != nil {
		return fmt.Errorf("create SQLite config repository: %w", err)
	}
	defer closeRepository("SQLite config repository", configRepo.Close)
	auditRepo, err := auditstore.NewMySQL(auditstore.MySQLConfig{DSN: cfg.MySQLDSN})
	if err != nil {
		return fmt.Errorf("create MySQL audit repository: %w", err)
	}
	defer closeRepository("MySQL audit repository", auditRepo.Close)

	store, err := queue.NewQueueStore(queue.StoreConfig{
		Partitions: cfg.Partitions, DataDir: cfg.WALDir,
		QueueCapacity: cfg.QueueCapacity, WALSegmentBytes: int64(cfg.WALSegmentMB) << 20,
		WALBatchSize: cfg.WALBatchSize, WALFlushIntervalMS: cfg.WALFlushIntervalMS,
	})
	if err != nil {
		return fmt.Errorf("create queue store: %w", err)
	}
	closer, canClose := store.(interface{ Close() error })
	if canClose {
		defer func() {
			if err := closer.Close(); err != nil {
				slog.Error("close queue store", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
			}
		}()
	}

	ingress := gateway.NewIngress(gateway.IngressConfig{
		Addr: cfg.APIAddr, APIKeys: cfg.APIKeys,
		GlobalQPS: cfg.GlobalQPS, TenantQPS: cfg.TenantQPS,
		IdempotentTTL: 24 * time.Hour, IdempotentCap: 1000000,
	}, store)
	fwd := forwarder.NewForwarder(forwarder.ForwarderConfig{
		Partitions: cfg.Partitions, Workers: cfg.Workers,
		HostConcurrency: cfg.HostConcurrency, HostQPS: cfg.HostQPS,
		StrictSSRF:            cfg.StrictSSRF,
		MaxAttempts:           cfg.MaxAttempts,
		ConnectTimeout:        time.Duration(cfg.ConnectTimeoutMS) * time.Millisecond,
		ResponseHeaderTimeout: time.Duration(cfg.HeaderTimeoutMS) * time.Millisecond,
		TotalTimeout:          time.Duration(cfg.TotalTimeoutMS) * time.Millisecond,
		ShutdownTimeout:       time.Duration(cfg.ShutdownTimeoutMS) * time.Millisecond,
	}, store)
	proxy := syncproxy.NewHandler(syncproxy.HandlerConfig{
		StrictSSRF:            cfg.ESBStrictSSRF,
		SSRFAllowlist:         cfg.ESBSSRFAllowlist,
		MaxBodyBytes:          cfg.MaxBodyBytes,
		MaxTimeoutMS:          cfg.RequestTimeoutMS,
		ConnectTimeout:        3 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
	}, configRepo, auditRepo)
	adminHandler := admin.NewHandler(admin.AdminConfig{
		WebDir: cfg.WebDir, APIToken: cfg.AdminToken,
		StrictSSRF: cfg.ESBStrictSSRF, StrictSSRFSet: true, SSRFAllowlist: cfg.ESBSSRFAllowlist,
	}, configRepo, auditRepo, proxy)
	legacyHandler := ingress.Handler()

	ctx, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	server := &http.Server{
		Addr:              cfg.APIAddr,
		Handler:           newHTTPHandler(proxy, adminHandler, legacyHandler),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      time.Duration(cfg.RequestTimeoutMS+5000) * time.Millisecond,
		IdleTimeout:       90 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() {
		slog.Info("forwardmq listening", "ts", time.Now().UnixMilli(), "trace_id", "", "addr", cfg.APIAddr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
		}
	}()
	forwardErrors := make(chan error, 1)
	go func() { forwardErrors <- fwd.Run(ctx) }()

	select {
	case err := <-serverErrors:
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Duration(cfg.ShutdownTimeoutMS)*time.Millisecond)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
		<-forwardErrors
		return fmt.Errorf("HTTP server: %w", err)
	case err := <-forwardErrors:
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Duration(cfg.ShutdownTimeoutMS)*time.Millisecond)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
		return err
	case <-ctx.Done():
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Duration(cfg.ShutdownTimeoutMS)*time.Millisecond)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
		return <-forwardErrors
	}
}

func newHTTPHandler(proxy, adminHandler, legacyHandler http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/Esb/Service/", proxy)
	mux.Handle("/api/", adminHandler)
	mux.Handle("/healthz", adminHandler)
	mux.Handle("/readyz", legacyHandler)
	mux.Handle("/metrics", combinedMetricsHandler(legacyHandler))
	mux.Handle("/v1/", legacyHandler)
	mux.Handle("/", adminHandler)
	return mux
}

func loadConfig(args []string) (appConfig, error) {
	cfg := defaultConfig()
	configPath := ""
	for i := 1; i < len(args); i++ {
		if args[i] == "-config" && i+1 < len(args) {
			configPath = args[i+1]
			i++
		}
	}
	if configPath != "" {
		data, err := os.ReadFile(configPath)
		if err != nil {
			return appConfig{}, fmt.Errorf("read YAML config %q: %w", configPath, err)
		}
		if err := parseYAMLConfig(data, &cfg); err != nil {
			return appConfig{}, fmt.Errorf("parse YAML config %q: %w", configPath, err)
		}
	}
	if err := cfg.applyEnv(); err != nil {
		return appConfig{}, err
	}
	cfg = cfg.withDefaults()
	if cfg.APIAddr == "" || cfg.Partitions < 1 || cfg.QueueCapacity < 1 ||
		cfg.WALSegmentMB < 1 || cfg.WALBatchSize < 1 || cfg.WALFlushIntervalMS < 1 ||
		cfg.Workers < 1 || cfg.HostConcurrency < 1 || cfg.HostQPS < 1 ||
		cfg.MaxAttempts < 1 || cfg.ConnectTimeoutMS < 1 ||
		cfg.HeaderTimeoutMS < 1 || cfg.TotalTimeoutMS < 1 || cfg.ShutdownTimeoutMS < 1 ||
		cfg.RequestTimeoutMS < 1 || cfg.RequestTimeoutMS > 300000 || cfg.MaxBodyBytes < 1 {
		return appConfig{}, errors.New("invalid forwardmq configuration")
	}
	return cfg, nil
}

func defaultConfig() appConfig {
	return appConfig{
		Partitions: 16, QueueCapacity: 100000, WALDir: "./data/wal",
		WALSegmentMB: 64, WALBatchSize: 128, WALFlushIntervalMS: 5,
		APIAddr: ":8080", APIKeys: make(map[string]string),
		SQLitePath: "./data/esb_config.db", WebDir: "./web/dist",
		RequestTimeoutMS: 10000, MaxBodyBytes: 1 << 20, ESBStrictSSRF: true,
		GlobalQPS: 20000, TenantQPS: 5000, Workers: 256,
		HostConcurrency: 32, HostQPS: 100, MaxAttempts: 5,
		StrictSSRF:       true,
		ConnectTimeoutMS: 3000, HeaderTimeoutMS: 5000, TotalTimeoutMS: 10000,
		ShutdownTimeoutMS: 30000,
	}
}

func (c appConfig) withDefaults() appConfig {
	fallback := defaultConfig()
	if c.Partitions == 0 {
		c.Partitions = fallback.Partitions
	}
	if c.QueueCapacity == 0 {
		c.QueueCapacity = fallback.QueueCapacity
	}
	if c.WALDir == "" {
		c.WALDir = fallback.WALDir
	}
	if c.WALSegmentMB == 0 {
		c.WALSegmentMB = fallback.WALSegmentMB
	}
	if c.WALBatchSize == 0 {
		c.WALBatchSize = fallback.WALBatchSize
	}
	if c.WALFlushIntervalMS == 0 {
		c.WALFlushIntervalMS = fallback.WALFlushIntervalMS
	}
	if c.APIAddr == "" {
		c.APIAddr = fallback.APIAddr
	}
	if c.SQLitePath == "" {
		c.SQLitePath = fallback.SQLitePath
	}
	if c.WebDir == "" {
		c.WebDir = fallback.WebDir
	}
	if c.RequestTimeoutMS == 0 {
		c.RequestTimeoutMS = fallback.RequestTimeoutMS
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = fallback.MaxBodyBytes
	}
	if c.GlobalQPS == 0 {
		c.GlobalQPS = fallback.GlobalQPS
	}
	if c.TenantQPS == 0 {
		c.TenantQPS = fallback.TenantQPS
	}
	if c.Workers == 0 {
		c.Workers = fallback.Workers
	}
	if c.HostConcurrency == 0 {
		c.HostConcurrency = fallback.HostConcurrency
	}
	if c.HostQPS == 0 {
		c.HostQPS = fallback.HostQPS
	}
	if c.MaxAttempts == 0 {
		c.MaxAttempts = fallback.MaxAttempts
	}
	if c.ConnectTimeoutMS == 0 {
		c.ConnectTimeoutMS = fallback.ConnectTimeoutMS
	}
	if c.HeaderTimeoutMS == 0 {
		c.HeaderTimeoutMS = fallback.HeaderTimeoutMS
	}
	if c.TotalTimeoutMS == 0 {
		c.TotalTimeoutMS = fallback.TotalTimeoutMS
	}
	if c.ShutdownTimeoutMS == 0 {
		c.ShutdownTimeoutMS = fallback.ShutdownTimeoutMS
	}
	return c
}

func (c *appConfig) applyEnv() error {
	envInt("FMQ_PARTITIONS", &c.Partitions)
	envInt("FMQ_QUEUE_CAPACITY", &c.QueueCapacity)
	envString("FMQ_WAL_DIR", &c.WALDir)
	envInt("FMQ_WAL_SEGMENT_MB", &c.WALSegmentMB)
	envInt("FMQ_WAL_BATCH_SIZE", &c.WALBatchSize)
	envInt("FMQ_WAL_FLUSH_INTERVAL_MS", &c.WALFlushIntervalMS)
	envString("FMQ_API_ADDR", &c.APIAddr)
	envString("ESB_LISTEN_ADDR", &c.APIAddr)
	envString("ESB_SQLITE_PATH", &c.SQLitePath)
	envString("ESB_MYSQL_DSN", &c.MySQLDSN)
	envString("ESB_WEB_DIR", &c.WebDir)
	envString("ESB_ADMIN_TOKEN", &c.AdminToken)
	if err := envIntStrict("ESB_REQUEST_TIMEOUT_MS", &c.RequestTimeoutMS); err != nil {
		return err
	}
	if err := envInt64Strict("ESB_MAX_BODY_BYTES", &c.MaxBodyBytes); err != nil {
		return err
	}
	if value, ok := os.LookupEnv("ESB_STRICT_SSRF"); ok {
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("invalid ESB_STRICT_SSRF: %w", err)
		}
		c.ESBStrictSSRF = parsed
	}
	if value, ok := os.LookupEnv("ESB_SSRF_ALLOWLIST"); ok {
		allowlist, err := ssrf.ParseAllowlist(value)
		if err != nil {
			return fmt.Errorf("invalid ESB_SSRF_ALLOWLIST: %w", err)
		}
		c.ESBSSRFAllowlist = allowlist
	}
	envInt("FMQ_GLOBAL_QPS", &c.GlobalQPS)
	envInt("FMQ_TENANT_QPS", &c.TenantQPS)
	envInt("FMQ_WORKERS", &c.Workers)
	envInt("FMQ_HOST_CONCURRENCY", &c.HostConcurrency)
	envInt("FMQ_HOST_QPS", &c.HostQPS)
	envBool("FMQ_STRICT_SSRF", &c.StrictSSRF)
	envInt32("FMQ_MAX_ATTEMPTS", &c.MaxAttempts)
	envInt("FMQ_HTTP_CONNECT_TIMEOUT_MS", &c.ConnectTimeoutMS)
	envInt("FMQ_HTTP_HEADER_TIMEOUT_MS", &c.HeaderTimeoutMS)
	envInt("FMQ_HTTP_TOTAL_TIMEOUT_MS", &c.TotalTimeoutMS)
	envInt("FMQ_SHUTDOWN_TIMEOUT_MS", &c.ShutdownTimeoutMS)
	if c.APIKeys == nil {
		c.APIKeys = make(map[string]string)
	}
	if value := strings.TrimSpace(os.Getenv("FMQ_API_KEYS")); value != "" {
		c.APIKeys = parseAPIKeys(value)
	}
	if key := strings.TrimSpace(os.Getenv("FMQ_API_KEY")); key != "" {
		c.APIKeys[key] = strings.TrimSpace(os.Getenv("FMQ_API_SECRET"))
	}
	return nil
}

func closeRepository(name string, closeFn func() error) {
	if err := closeFn(); err != nil {
		slog.Error("close "+name, "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
	}
}
