package retry

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

const wheelSlots = 60

type scheduledMessage struct {
	msg *contract.Message
	due time.Time
}

type TimingWheel struct {
	mu         sync.Mutex
	interval   time.Duration
	slots      [wheelSlots][]scheduledMessage
	cursor     int
	closed     bool
	dispatch   func(context.Context, *contract.Message) error
	onShutdown func(context.Context, *contract.Message) error
}

func NewTimingWheel(
	dispatch func(context.Context, *contract.Message) error,
	onShutdown func(context.Context, *contract.Message) error,
) *TimingWheel {
	return newTimingWheel(time.Second, dispatch, onShutdown)
}

func newTimingWheel(
	interval time.Duration,
	dispatch func(context.Context, *contract.Message) error,
	onShutdown func(context.Context, *contract.Message) error,
) *TimingWheel {
	if interval <= 0 {
		interval = time.Second
	}
	return &TimingWheel{
		interval:   interval,
		dispatch:   dispatch,
		onShutdown: onShutdown,
	}
}

func (w *TimingWheel) Schedule(msg *contract.Message, delay time.Duration) error {
	if msg == nil {
		return errors.New("nil retry message")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("retry timing wheel is closed")
	}
	if delay < 0 {
		delay = 0
	}
	maximum := time.Duration(wheelSlots) * w.interval
	if delay > maximum {
		delay = maximum
	}
	ticks := int((delay + w.interval - 1) / w.interval)
	if ticks < 1 {
		ticks = 1
	}
	due := time.Now().Add(delay)
	slot := (w.cursor + ticks) % wheelSlots
	w.slots[slot] = append(w.slots[slot], scheduledMessage{msg: msg, due: due})
	return nil
}

func (w *TimingWheel) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			w.mu.Lock()
			w.cursor = (w.cursor + 1) % wheelSlots
			slot := w.cursor
			items := w.slots[slot]
			w.slots[slot] = nil
			w.mu.Unlock()
			for _, item := range items {
				if item.due.After(now) {
					if err := w.Schedule(item.msg, item.due.Sub(now)); err != nil {
						return fmt.Errorf("reschedule retry message %q: %w", item.msg.ID, err)
					}
					continue
				}
				if w.dispatch == nil {
					return errors.New("retry timing wheel has no dispatch callback")
				}
				if err := w.dispatch(ctx, item.msg); err != nil {
					_ = w.Schedule(item.msg, w.interval)
					return fmt.Errorf("dispatch retry message %q: %w", item.msg.ID, err)
				}
			}
		}
	}
}

func (w *TimingWheel) Close(ctx context.Context) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	pending := make([]*contract.Message, 0)
	for i := range w.slots {
		for _, item := range w.slots[i] {
			pending = append(pending, item.msg)
		}
		w.slots[i] = nil
	}
	w.mu.Unlock()

	var failures []error
	for _, msg := range pending {
		if w.onShutdown == nil {
			failures = append(failures, fmt.Errorf("no shutdown handler for pending message %q", msg.ID))
			continue
		}
		if err := w.onShutdown(ctx, msg); err != nil {
			failures = append(failures, fmt.Errorf("persist pending message %q: %w", msg.ID, err))
		}
	}
	return errors.Join(failures...)
}
