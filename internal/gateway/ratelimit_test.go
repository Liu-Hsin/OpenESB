package gateway

import (
	"testing"
	"time"
)

func TestRateLimiterTenantIsolationAndRefill(t *testing.T) {
	now := time.Now()
	limiter := newRateLimiter(2, 1, 10)
	if allowed, _ := limiter.allow("tenant-a", now); !allowed {
		t.Fatal("first tenant-a request was limited")
	}
	if allowed, retry := limiter.allow("tenant-a", now); allowed || retry <= 0 {
		t.Fatalf("second tenant-a request allowed=%v retry=%v", allowed, retry)
	}
	if allowed, _ := limiter.allow("tenant-b", now); !allowed {
		t.Fatal("tenant-a limit affected tenant-b")
	}
	if allowed, _ := limiter.allow("tenant-a", now.Add(time.Second)); !allowed {
		t.Fatal("tenant-a token did not refill")
	}
}
