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

// circuitBucketCount is the fixed number of time buckets that cover the
// rolling Window. Memory is bounded regardless of request volume: Record is
// O(bucketCount) in the worst case and O(1) amortized, never proportional to
// the number of samples inside the window.
const circuitBucketCount = 60

type CircuitConfig struct {
	Window     time.Duration
	ErrorRate  float64
	MinSamples int
	Cooldown   time.Duration
	Probes     int
}

type circuitBucket struct {
	index    int64
	valid    bool
	total    int
	failures int
}

type CircuitBreaker struct {
	mu         sync.Mutex
	cfg        CircuitConfig
	state      CircuitState
	buckets    [circuitBucketCount]circuitBucket
	total      int
	failures   int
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
		b.recordClosedLocked(now, success)
		if b.total < b.cfg.MinSamples {
			return
		}
		if float64(b.failures)/float64(b.total) > b.cfg.ErrorRate {
			b.openLocked(now)
		}
	case CircuitHalfOpen:
		b.probesDone++
		if !success {
			b.openLocked(now)
			return
		}
		// Close only after every configured probe has reported success.
		if b.probesDone >= b.cfg.Probes {
			b.closeLocked()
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

func (b *CircuitBreaker) bucketWidth() time.Duration {
	width := b.cfg.Window / circuitBucketCount
	if width <= 0 {
		width = time.Nanosecond
	}
	return width
}

func (b *CircuitBreaker) recordClosedLocked(now time.Time, success bool) {
	b.pruneLocked(now)
	index := now.UnixNano() / int64(b.bucketWidth())
	slot := &b.buckets[((index%circuitBucketCount)+circuitBucketCount)%circuitBucketCount]
	if !slot.valid || slot.index != index {
		if slot.valid {
			b.total -= slot.total
			b.failures -= slot.failures
		}
		*slot = circuitBucket{index: index, valid: true}
	}
	slot.total++
	b.total++
	if !success {
		slot.failures++
		b.failures++
	}
}

// pruneLocked drops buckets whose entire span falls outside the rolling
// Window. Buckets are time aligned, so a bucket is stale once its start index
// is older than the window cutoff.
func (b *CircuitBreaker) pruneLocked(now time.Time) {
	cutoff := now.Add(-b.cfg.Window).UnixNano() / int64(b.bucketWidth())
	for i := range b.buckets {
		bucket := &b.buckets[i]
		if !bucket.valid || bucket.index >= cutoff {
			continue
		}
		b.total -= bucket.total
		b.failures -= bucket.failures
		*bucket = circuitBucket{}
	}
}

func (b *CircuitBreaker) resetWindowLocked() {
	b.buckets = [circuitBucketCount]circuitBucket{}
	b.total = 0
	b.failures = 0
}

func (b *CircuitBreaker) openLocked(now time.Time) {
	b.state = CircuitOpen
	b.openedAt = now
	b.probesUsed = 0
	b.probesDone = 0
	b.resetWindowLocked()
}

func (b *CircuitBreaker) closeLocked() {
	b.state = CircuitClosed
	b.probesUsed = 0
	b.probesDone = 0
	b.resetWindowLocked()
}
