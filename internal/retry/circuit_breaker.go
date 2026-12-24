package retry

import (
	"sync"
	"time"
)

type CircuitState uint8

const (
	CircuitClosed CircuitState = iota
	CircuitOpen
	CircuitHalfOpen
)

type CircuitConfig struct {
	Window     time.Duration
	ErrorRate  float64
	MinSamples int
	Cooldown   time.Duration
	Probes     int
}

type circuitResult struct {
	at      time.Time
	success bool
}

type CircuitBreaker struct {
	mu         sync.Mutex
	cfg        CircuitConfig
	state      CircuitState
	results    []circuitResult
	openedAt   time.Time
	probesUsed int
	probesDone int
}

func NewCircuitBreaker(cfg CircuitConfig) *CircuitBreaker {
	if cfg.Window <= 0 {
		cfg.Window = 10 * time.Second
	}
	if cfg.ErrorRate <= 0 || cfg.ErrorRate > 1 {
		cfg.ErrorRate = 0.5
	}
	if cfg.MinSamples <= 0 {
		cfg.MinSamples = 10
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 30 * time.Second
	}
	if cfg.Probes <= 0 {
		cfg.Probes = 3
	}
	return &CircuitBreaker{cfg: cfg}
}

func (b *CircuitBreaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == CircuitOpen {
		if time.Since(b.openedAt) < b.cfg.Cooldown {
			return false
		}
		b.state = CircuitHalfOpen
		b.probesUsed = 0
		b.probesDone = 0
	}
	if b.state == CircuitHalfOpen {
		if b.probesUsed >= b.cfg.Probes {
			return false
		}
		b.probesUsed++
	}
	return true
}

func (b *CircuitBreaker) Record(success bool) {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case CircuitClosed:
		b.results = append(b.results, circuitResult{at: now, success: success})
		b.pruneLocked(now)
		if len(b.results) < b.cfg.MinSamples {
			return
		}
		failures := 0
		for _, result := range b.results {
			if !result.success {
				failures++
			}
		}
		if float64(failures)/float64(len(b.results)) > b.cfg.ErrorRate {
			b.openLocked(now)
		}
	case CircuitHalfOpen:
		b.probesDone++
		if !success {
			b.openLocked(now)
			return
		}
		if b.probesDone == b.probesUsed && b.probesUsed > 0 {
			b.state = CircuitClosed
			b.results = nil
			b.probesUsed = 0
			b.probesDone = 0
		}
	}
}

func (b *CircuitBreaker) State() CircuitState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == CircuitOpen && time.Since(b.openedAt) >= b.cfg.Cooldown {
		return CircuitHalfOpen
	}
	return b.state
}

func (b *CircuitBreaker) pruneLocked(now time.Time) {
	cutoff := now.Add(-b.cfg.Window)
	first := 0
	for first < len(b.results) && b.results[first].at.Before(cutoff) {
		first++
	}
	if first > 0 {
		copy(b.results, b.results[first:])
		b.results = b.results[:len(b.results)-first]
	}
}

func (b *CircuitBreaker) openLocked(now time.Time) {
	b.state = CircuitOpen
	b.openedAt = now
	b.probesUsed = 0
	b.probesDone = 0
	b.results = nil
}
