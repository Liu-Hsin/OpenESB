package syncproxy

import (
	"sync"

	"github.com/openesb/forwardmq/internal/retry"
)

// serviceBreakers keeps one circuit breaker per service_id by reusing the
// exported retry.CircuitBreaker state machine. It is inert unless enabled.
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

func (b *serviceBreakers) get(service string) *retry.CircuitBreaker {
	if b == nil || !b.enabled || service == "" {
		return nil
	}
	b.mu.RLock()
	breaker := b.breakers[service]
	b.mu.RUnlock()
	if breaker != nil {
		return breaker
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if breaker = b.breakers[service]; breaker == nil {
		breaker = retry.NewCircuitBreaker(b.cfg)
		b.breakers[service] = breaker
	}
	return breaker
}

func (b *serviceBreakers) allow(service string) bool {
	breaker := b.get(service)
	if breaker == nil {
		return true
	}
	return breaker.Allow()
}

func (b *serviceBreakers) record(service string, success bool) {
	breaker := b.get(service)
	if breaker == nil {
		return
	}
	breaker.Record(success)
}
