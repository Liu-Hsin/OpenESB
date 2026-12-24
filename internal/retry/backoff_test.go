package retry

import (
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

func TestBackoffCapsJitterAtMaximum(t *testing.T) {
	const maximum = 60 * time.Second
	for i := 0; i < 1000; i++ {
		delay := Backoff(time.Second, maximum, 20)
		if delay <= 0 || delay > maximum {
			t.Fatalf("Backoff() = %v, want (0, %v]", delay, maximum)
		}
	}
}

func TestBackoffJitterRange(t *testing.T) {
	base := time.Second
	for i := 0; i < 1000; i++ {
		delay := Backoff(base, time.Minute, 0)
		if delay < base || delay > 1200*time.Millisecond {
			t.Fatalf("Backoff() = %v, want [1s, 1.2s]", delay)
		}
	}
}

func TestPrepareRetryAdvancesAttemptAndTime(t *testing.T) {
	now := time.UnixMilli(1000)
	msg := &contract.Message{Attempt: 0}
	delay := PrepareRetry(msg, time.Second, time.Minute, now)
	if msg.Attempt != 1 {
		t.Fatalf("Attempt = %d, want 1", msg.Attempt)
	}
	if got := msg.NextRetryAt; got < now.Add(delay).UnixMilli()-1 || got > now.Add(delay).UnixMilli()+1 {
		t.Fatalf("NextRetryAt = %d, inconsistent with delay %v", got, delay)
	}
}
