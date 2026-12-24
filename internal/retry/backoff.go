package retry

import (
	"math/rand"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

func Backoff(base, maximum time.Duration, attempt int32) time.Duration {
	if base <= 0 {
		base = time.Second
	}
	if maximum < base {
		maximum = base
	}
	delay := base
	for i := int32(0); i < attempt && delay < maximum; i++ {
		if delay > maximum/2 {
			delay = maximum
			break
		}
		delay *= 2
	}
	if delay > maximum {
		delay = maximum
	}
	jittered := time.Duration(float64(delay) * (1 + rand.Float64()*0.2))
	if jittered > maximum {
		return maximum
	}
	return jittered
}

func PrepareRetry(msg *contract.Message, base, maximum time.Duration, now time.Time) time.Duration {
	msg.Attempt++
	delay := Backoff(base, maximum, msg.Attempt-1)
	msg.NextRetryAt = now.Add(delay).UnixMilli()
	return delay
}
