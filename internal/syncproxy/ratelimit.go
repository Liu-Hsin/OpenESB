package syncproxy

import (
	"container/list"
	"math"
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

// rateLimiter enforces a global token bucket and an optional per-tenant token
// bucket keyed by (system_code, service_id). All thresholds are disabled when
// zero, in which case allow takes no lock at all.
type rateLimiter struct {
	mu         sync.Mutex
	globalQPS  int
	tenantQPS  int
	maxTenants int
	global     tokenBucket
	tenants    map[string]*list.Element
	lru        *list.List
}

func newRateLimiter(globalQPS, tenantQPS, maxTenants int) *rateLimiter {
	if maxTenants <= 0 {
		maxTenants = 4096
	}
	now := time.Now()
	return &rateLimiter{
		globalQPS:  globalQPS,
		tenantQPS:  tenantQPS,
		maxTenants: maxTenants,
		global: tokenBucket{
			capacity: float64(globalQPS),
			rate:     float64(globalQPS),
			tokens:   float64(globalQPS),
			last:     now,
		},
		tenants: make(map[string]*list.Element),
		lru:     list.New(),
	}
}

// allow reports whether a request may proceed and, when rejected, how long the
// caller should wait for a token.
func (l *rateLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	if l == nil || (l.globalQPS <= 0 && l.tenantQPS <= 0) {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	wait := time.Duration(0)
	if l.globalQPS > 0 {
		refillBucket(&l.global, now)
		if d := waitForBucketToken(&l.global); d > wait {
			wait = d
		}
	}
	if l.tenantQPS > 0 {
		element := l.tenants[key]
		if element == nil {
			if len(l.tenants) >= l.maxTenants {
				if oldest := l.lru.Back(); oldest != nil {
					delete(l.tenants, oldest.Value.(*tenantBucket).key)
					l.lru.Remove(oldest)
				}
			}
			state := &tenantBucket{
				key: key,
				bucket: tokenBucket{
					capacity: float64(l.tenantQPS),
					rate:     float64(l.tenantQPS),
					tokens:   float64(l.tenantQPS),
					last:     now,
				},
			}
			element = l.lru.PushFront(state)
			l.tenants[key] = element
		} else {
			l.lru.MoveToFront(element)
		}
		tenant := &element.Value.(*tenantBucket).bucket
		refillBucket(tenant, now)
		if d := waitForBucketToken(tenant); d > wait {
			wait = d
		}
	}
	if wait > 0 {
		return false, wait
	}
	if l.globalQPS > 0 {
		l.global.tokens--
	}
	if l.tenantQPS > 0 {
		l.tenants[key].Value.(*tenantBucket).bucket.tokens--
	}
	return true, 0
}

func refillBucket(bucket *tokenBucket, now time.Time) {
	if now.After(bucket.last) {
		bucket.tokens += now.Sub(bucket.last).Seconds() * bucket.rate
		if bucket.tokens > bucket.capacity {
			bucket.tokens = bucket.capacity
		}
		bucket.last = now
	}
}

func waitForBucketToken(bucket *tokenBucket) time.Duration {
	if bucket.tokens >= 1 {
		return 0
	}
	seconds := (1 - bucket.tokens) / bucket.rate
	return time.Duration(math.Ceil(seconds * float64(time.Second)))
}

func retryAfterSeconds(wait time.Duration) int64 {
	seconds := int64(math.Ceil(wait.Seconds()))
	if seconds < 1 {
		return 1
	}
	return seconds
}
