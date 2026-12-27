package syncproxy

import (
	"sync"

	"github.com/openesb/forwardmq/internal/retry"
)

// tenantKey scopes per-service state to its owning system because a
// service_id is only unique within a system.
func tenantKey(systemCode, serviceID string) string {
	return systemCode + "/" + serviceID
}

// serviceBreakers keeps one circuit breaker per (system_code, service_id)
// by reusing the exported retry.CircuitBreaker state machine. It is inert
// unless enabled.
type serviceBreakers struct {
	mu       sync.RWMutex
	enabled  bool
	cfg      retry.CircuitConfig
	breakers map[string]*retry.CircuitBreaker
}

func newServiceBreakers(cfg HandlerConfig) *serviceBreakers {
	return &serviceBreakers{
		enabled:  cfg.CircuitEnabled,
		cfg:      cfg.circuitConfig(),
		breakers: make(map[string]*retry.CircuitBreaker),
	}
}

func (b *serviceBreakers) get(key string) *retry.CircuitBreaker {
	if b == nil || !b.enabled || key == "" {
		return nil
	}
	b.mu.RLock()
	breaker := b.breakers[key]
	b.mu.RUnlock()
	if breaker != nil {
		return breaker
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if breaker = b.breakers[key]; breaker == nil {
		breaker = retry.NewCircuitBreaker(b.cfg)
		b.breakers[key] = breaker
	}
	return breaker
}

func (b *serviceBreakers) allow(key string) bool {
	breaker := b.get(key)
	if breaker == nil {
		return true
	}
	return breaker.Allow()
}

func (b *serviceBreakers) record(key string, success bool) {
	breaker := b.get(key)
	if breaker == nil {
		return
	}
	breaker.Record(success)
}
