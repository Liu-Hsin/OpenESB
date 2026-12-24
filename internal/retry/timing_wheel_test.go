package retry

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

func TestTimingWheelDispatchesDueMessage(t *testing.T) {
	dispatched := make(chan string, 1)
	wheel := newTimingWheel(10*time.Millisecond, func(_ context.Context, msg *contract.Message) error {
		dispatched <- msg.ID
		return nil
	}, nil)
	if err := wheel.Schedule(&contract.Message{ID: "due"}, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- wheel.Run(ctx) }()
	select {
	case id := <-dispatched:
		if id != "due" {
			t.Fatalf("dispatched %q, want due", id)
		}
	case <-time.After(time.Second):
		t.Fatal("scheduled message was not dispatched")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTimingWheelRotatesAndDrainsOnClose(t *testing.T) {
	var mu sync.Mutex
	var drained []string
	wheel := newTimingWheel(5*time.Millisecond, func(context.Context, *contract.Message) error {
		t.Fatal("message dispatched before its long delay elapsed")
		return nil
	}, func(_ context.Context, msg *contract.Message) error {
		mu.Lock()
		drained = append(drained, msg.ID)
		mu.Unlock()
		return nil
	})
	if err := wheel.Schedule(&contract.Message{ID: "pending"}, time.Second); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- wheel.Run(ctx) }()
	time.Sleep(15 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := wheel.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(drained) != 1 || drained[0] != "pending" {
		t.Fatalf("drained = %v, want [pending]", drained)
	}
}

func TestTimingWheelRejectsBeyondCapacity(t *testing.T) {
	wheel := NewTimingWheelWithCapacity(1, nil, nil)
	if err := wheel.Schedule(&contract.Message{ID: "one"}, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := wheel.Schedule(&contract.Message{ID: "two"}, time.Second); err != ErrTimingWheelFull {
		t.Fatalf("second Schedule() error = %v, want ErrTimingWheelFull", err)
	}
}
