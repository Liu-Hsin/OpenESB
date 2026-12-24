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
