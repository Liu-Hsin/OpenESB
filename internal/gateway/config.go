package gateway

import (
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

type IngressConfig struct {
	Addr          string
	APIKeys       map[string]string
	GlobalQPS     int
	TenantQPS     int
	IdempotentTTL time.Duration
	IdempotentCap int
}

type Ingress struct {
	cfg         IngressConfig
	store       contract.QueueStore
	limiter     *rateLimiter
	idempotency *idempotencyTable
	metrics     *ingressMetrics
}

func NewIngress(cfg IngressConfig, store contract.QueueStore) *Ingress {
	if cfg.Addr == "" {
		cfg.Addr = ":8080"
	}
	if cfg.GlobalQPS <= 0 {
		cfg.GlobalQPS = 20000
	}
	if cfg.TenantQPS <= 0 {
		cfg.TenantQPS = 5000
	}
	if cfg.IdempotentTTL <= 0 {
		cfg.IdempotentTTL = 24 * time.Hour
	}
	if cfg.IdempotentCap <= 0 {
		cfg.IdempotentCap = 1000000
	}
	keys := make(map[string]string, len(cfg.APIKeys))
	for key, secret := range cfg.APIKeys {
		keys[key] = secret
	}
	cfg.APIKeys = keys
	return &Ingress{
		cfg:         cfg,
		store:       store,
		limiter:     newRateLimiter(cfg.GlobalQPS, cfg.TenantQPS, 100000),
		idempotency: newIdempotencyTable(cfg.IdempotentCap, cfg.IdempotentTTL),
		metrics:     newIngressMetrics(),
	}
}
