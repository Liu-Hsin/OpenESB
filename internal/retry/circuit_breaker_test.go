package retry

import (
	"sync"
	"testing"
	"time"
)

func TestCircuitBreakerTransitionsAndRecovery(t *testing.T) {
	breaker := NewCircuitBreaker(CircuitConfig{
		Window: time.Second, ErrorRate: 0.5, MinSamples: 3,
		Cooldown: 20 * time.Millisecond, Probes: 3,
	})
	for i := 0; i < 3; i++ {
		if !breaker.Allow() {
			t.Fatal("closed circuit rejected request")
		}
		breaker.Record(false)
	}
	if breaker.State() != CircuitOpen || breaker.Allow() {
		t.Fatal("breaker did not open after threshold")
	}
	time.Sleep(25 * time.Millisecond)
	for i := 0; i < 3; i++ {
		if !breaker.Allow() {
			t.Fatal("half-open circuit rejected an available probe")
		}
	}
	if breaker.Allow() {
		t.Fatal("half-open circuit allowed more than three probes")
	}
	for i := 0; i < 3; i++ {
		breaker.Record(true)
	}
	if breaker.State() != CircuitClosed {
		t.Fatal("breaker did not close after successful probes")
	}
}

func TestCircuitBreakerProbeFailureReopens(t *testing.T) {
	breaker := NewCircuitBreaker(CircuitConfig{
		MinSamples: 1, ErrorRate: 0.5, Cooldown: 10 * time.Millisecond,
	})
	if !breaker.Allow() {
		t.Fatal("closed circuit rejected request")
	}
	breaker.Record(false)
	time.Sleep(15 * time.Millisecond)
	if !breaker.Allow() {
		t.Fatal("breaker did not enter half-open")
	}
	breaker.Record(false)
	if breaker.State() != CircuitOpen || breaker.Allow() {
		t.Fatal("probe failure did not reopen breaker")
	}
}

func TestCircuitBreakerConcurrentAccess(t *testing.T) {
	breaker := NewCircuitBreaker(CircuitConfig{MinSamples: 100})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				if breaker.Allow() {
					breaker.Record(j%2 == 0)
				}
				_ = breaker.State()
			}
		}()
	}
	wg.Wait()
}

func TestCircuitBreakerHalfOpenClosesOnlyAfterAllProbes(t *testing.T) {
	breaker := NewCircuitBreaker(CircuitConfig{
		Window: time.Second, ErrorRate: 0.5, MinSamples: 1,
		Cooldown: 10 * time.Millisecond, Probes: 3,
	})
	breaker.Allow()
	breaker.Record(false)
	time.Sleep(15 * time.Millisecond)

	for probe := 1; probe <= 3; probe++ {
		if !breaker.Allow() {
			t.Fatalf("probe %d rejected in half-open", probe)
		}
		breaker.Record(true)
		if probe < 3 && breaker.State() != CircuitHalfOpen {
			t.Fatalf("circuit closed after only %d of 3 successful probes", probe)
		}
	}
	if breaker.State() != CircuitClosed {
		t.Fatalf("circuit state = %v after all probes succeeded, want closed", breaker.State())
	}
}

func TestCircuitBreakerHalfOpenProbeDoesNotSkipRemainingProbes(t *testing.T) {
	breaker := NewCircuitBreaker(CircuitConfig{
		Window: time.Second, ErrorRate: 0.5, MinSamples: 1,
		Cooldown: 10 * time.Millisecond, Probes: 3,
	})
	breaker.Allow()
	breaker.Record(false)
	time.Sleep(15 * time.Millisecond)

	// Only one probe is issued and succeeds; the circuit must stay half-open
	// and keep accepting the remaining configured probes.
	if !breaker.Allow() {
		t.Fatal("first probe rejected")
	}
	breaker.Record(true)
	if breaker.State() != CircuitHalfOpen {
		t.Fatalf("circuit state = %v after a single successful probe, want half-open", breaker.State())
	}
	if !breaker.Allow() {
		t.Fatal("second probe should still be allowed")
	}
	if !breaker.Allow() {
		t.Fatal("third probe should still be allowed")
	}
	if breaker.Allow() {
		t.Fatal("fourth probe must not be allowed")
	}
}

func TestCircuitBreakerWindowIsTimeBucketedAndBounded(t *testing.T) {
	breaker := NewCircuitBreaker(CircuitConfig{
		Window: 150 * time.Millisecond, ErrorRate: 1, MinSamples: 2,
		Cooldown: time.Second, Probes: 2,
	})
	for i := 0; i < 2000; i++ {
		breaker.Record(false)
	}
	if breaker.State() != CircuitClosed {
		t.Fatal("ErrorRate 1.0 should not open on failures alone")
	}
	if breaker.total != 2000 || breaker.failures != 2000 {
		t.Fatalf("window sample accounting = %d/%d, want 2000/2000", breaker.failures, breaker.total)
	}
	time.Sleep(200 * time.Millisecond)
	breaker.Record(true)
	breaker.mu.Lock()
	total, failures := breaker.total, breaker.failures
	breaker.mu.Unlock()
	if total != 1 || failures != 0 {
		t.Fatalf("stale samples were not pruned: total=%d failures=%d", total, failures)
	}
}
