package forwarder

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestStrictSSRFPolicyRejectsCGNAT(t *testing.T) {
	target, err := url.Parse("http://100.100.100.200/hook")
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePublicTarget(target); err == nil {
		t.Fatal("CGNAT target was accepted")
	}
	if isPublicIP(net.ParseIP("100.100.100.200")) {
		t.Fatal("CGNAT address was classified as public")
	}
}

func TestHostPoolReusesAndIsolatesClients(t *testing.T) {
	cfg := (ForwarderConfig{HostConcurrency: 2, HostQPS: 100}).withDefaults()
	pool := newHostPool(cfg)
	first, err := pool.get("http://one.example.test/hook")
	if err != nil {
		t.Fatal(err)
	}
	again, err := pool.get("http://one.example.test/other")
	if err != nil {
		t.Fatal(err)
	}
	other, err := pool.get("http://two.example.test/hook")
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatal("same host did not reuse its client")
	}
	if first == other || first.transport == other.transport {
		t.Fatal("different hosts shared a client or transport")
	}
	pool.close()
}

func TestHostPoolSemaphoreHonorsContext(t *testing.T) {
	cfg := (ForwarderConfig{HostConcurrency: 1, HostQPS: 1000}).withDefaults()
	pool := newHostPool(cfg)
	server := httptest.NewServer(nil)
	defer server.Close()

	first, err := pool.acquire(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := pool.acquire(ctx, server.URL); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second acquire error = %v, want deadline exceeded", err)
	}
	first.release(true)
	pool.close()
}

func TestHostPoolCleansIdleClients(t *testing.T) {
	cfg := (ForwarderConfig{}).withDefaults()
	pool := newHostPool(cfg)
	client, err := pool.get("https://idle.example.test/path")
	if err != nil {
		t.Fatal(err)
	}
	client.lastUsed.Store(time.Now().Add(-11 * time.Minute).UnixNano())
	pool.cleanIdle(time.Now(), 10*time.Minute)
	pool.mu.RLock()
	count := len(pool.clients)
	pool.mu.RUnlock()
	if count != 0 {
		t.Fatalf("idle host count = %d, want 0", count)
	}
}
