package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openesb/forwardmq/internal/forwarder"
	"github.com/openesb/forwardmq/internal/gateway"
	"github.com/openesb/forwardmq/internal/queue"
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

	ctx, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	server := &http.Server{
		Addr:              cfg.APIAddr,
		Handler:           ingress.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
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
	cfg.applyEnv()
	cfg = cfg.withDefaults()
	if cfg.APIAddr == "" || cfg.Partitions < 1 || cfg.QueueCapacity < 1 ||
		cfg.WALSegmentMB < 1 || cfg.WALBatchSize < 1 || cfg.WALFlushIntervalMS < 1 ||
		cfg.Workers < 1 || cfg.HostConcurrency < 1 || cfg.HostQPS < 1 ||
		cfg.MaxAttempts < 1 || cfg.ConnectTimeoutMS < 1 ||
		cfg.HeaderTimeoutMS < 1 || cfg.TotalTimeoutMS < 1 || cfg.ShutdownTimeoutMS < 1 {
		return appConfig{}, errors.New("invalid forwardmq configuration")
	}
	return cfg, nil
}

func defaultConfig() appConfig {
	return appConfig{
		Partitions: 16, QueueCapacity: 100000, WALDir: "./data/wal",
		WALSegmentMB: 64, WALBatchSize: 128, WALFlushIntervalMS: 5,
		APIAddr: ":8080", APIKeys: make(map[string]string),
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

func (c *appConfig) applyEnv() {
	envInt("FMQ_PARTITIONS", &c.Partitions)
	envInt("FMQ_QUEUE_CAPACITY", &c.QueueCapacity)
	envString("FMQ_WAL_DIR", &c.WALDir)
	envInt("FMQ_WAL_SEGMENT_MB", &c.WALSegmentMB)
	envInt("FMQ_WAL_BATCH_SIZE", &c.WALBatchSize)
	envInt("FMQ_WAL_FLUSH_INTERVAL_MS", &c.WALFlushIntervalMS)
	envString("FMQ_API_ADDR", &c.APIAddr)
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
}
