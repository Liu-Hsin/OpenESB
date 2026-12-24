package gateway

import (
	"container/list"
	"sync"
	"time"
)

type tokenBucket struct {
	capacity float64
	rate     float64
	tokens   float64
	last     time.Time
}

type tenantBucket struct {
	key    string
	bucket tokenBucket
}

type rateLimiter struct {
	mu         sync.Mutex
	global     tokenBucket
	tenantQPS  int
	maxTenants int
	tenants    map[string]*list.Element
	lru        *list.List
}

func newRateLimiter(globalQPS, tenantQPS, maxTenants int) *rateLimiter {
	now := time.Now()
	return &rateLimiter{
		global: tokenBucket{
			capacity: float64(globalQPS),
			rate:     float64(globalQPS),
			tokens:   float64(globalQPS),
			last:     now,
		},
		tenantQPS:  tenantQPS,
		maxTenants: maxTenants,
		tenants:    make(map[string]*list.Element),
		lru:        list.New(),
	}
}

func (l *rateLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	refill(&l.global, now)
	element := l.tenants[key]
	if element == nil {
		if len(l.tenants) >= l.maxTenants {
			oldest := l.lru.Back()
			if oldest != nil {
				delete(l.tenants, oldest.Value.(*tenantBucket).key)
				l.lru.Remove(oldest)
			}
		}
		state := &tenantBucket{key: key}
		state.bucket = tokenBucket{
			capacity: float64(l.tenantQPS),
			rate:     float64(l.tenantQPS),
			tokens:   float64(l.tenantQPS),
			last:     now,
		}
		element = l.lru.PushFront(state)
		l.tenants[key] = element
	} else {
		l.lru.MoveToFront(element)
	}
	tenantState := element.Value.(*tenantBucket)
	tenant := &tenantState.bucket
	refill(tenant, now)

	globalWait := waitForToken(&l.global)
	tenantWait := waitForToken(tenant)
	if globalWait > 0 || tenantWait > 0 {
		if tenantWait > globalWait {
			globalWait = tenantWait
		}
		return false, globalWait
	}
	l.global.tokens--
	tenant.tokens--
	return true, 0
}

func refill(bucket *tokenBucket, now time.Time) {
	if now.After(bucket.last) {
		bucket.tokens += now.Sub(bucket.last).Seconds() * bucket.rate
		if bucket.tokens > bucket.capacity {
			bucket.tokens = bucket.capacity
		}
		bucket.last = now
	}
}

func waitForToken(bucket *tokenBucket) time.Duration {
	if bucket.tokens >= 1 {
		return 0
	}
	return time.Duration((1 - bucket.tokens) / bucket.rate * float64(time.Second))
}
