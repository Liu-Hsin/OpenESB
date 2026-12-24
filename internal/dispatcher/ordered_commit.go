package dispatcher

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

var commitLogger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
	ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
		if attr.Key == slog.TimeKey {
			attr.Key = "ts"
		}
		return attr
	},
}))

type OrderedCommitter struct {
	store     contract.QueueStore
	partition int32

	mu          sync.Mutex
	commitMu    sync.Mutex
	next        int64
	initialized bool
	pending     map[int64]struct{}
	tracked     map[int64]struct{}
	inflight    int
	changed     chan struct{}
}

func NewOrderedCommitter(store contract.QueueStore, partition int32) *OrderedCommitter {
	return &OrderedCommitter{
		store:     store,
		partition: partition,
		pending:   make(map[int64]struct{}),
		tracked:   make(map[int64]struct{}),
		changed:   make(chan struct{}),
	}
}

func (c *OrderedCommitter) Track(offset int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.tracked[offset]; exists {
		return false
	}
	if c.initialized && offset < c.next {
		return false
	}
	if !c.initialized {
		c.next = offset
		c.initialized = true
	}
	c.tracked[offset] = struct{}{}
	c.inflight++
	return true
}

func (c *OrderedCommitter) Untrack(offset int64) {
	c.mu.Lock()
	if _, exists := c.tracked[offset]; exists {
		delete(c.tracked, offset)
		delete(c.pending, offset)
		c.inflight--
		c.signalLocked()
	}
	c.mu.Unlock()
}

func (c *OrderedCommitter) Done(ctx context.Context, offset int64, _ bool) error {
	c.commitMu.Lock()
	defer c.commitMu.Unlock()

	c.mu.Lock()
	if _, exists := c.tracked[offset]; !exists {
		c.mu.Unlock()
		return nil
	}
	c.pending[offset] = struct{}{}
	c.mu.Unlock()

	for {
		c.mu.Lock()
		if !c.initialized {
			c.mu.Unlock()
			return nil
		}
		if _, ready := c.pending[c.next]; !ready {
			c.mu.Unlock()
			return nil
		}
		commitOffset := c.next
		c.mu.Unlock()

		for {
			if err := c.store.Commit(ctx, c.partition, commitOffset); err != nil {
				if ctx.Err() != nil {
					return fmt.Errorf("commit partition %d offset %d: %w", c.partition, commitOffset, ctx.Err())
				}
				commitLogger.Error("offset commit failed; retrying",
					"trace_id", "", "partition", c.partition, "offset", commitOffset, "error", err)
				timer := time.NewTimer(100 * time.Millisecond)
				select {
				case <-ctx.Done():
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					return fmt.Errorf("commit partition %d offset %d: %w", c.partition, commitOffset, ctx.Err())
				case <-timer.C:
				}
				continue
			}
			break
		}

		c.mu.Lock()
		delete(c.pending, c.next)
		delete(c.tracked, c.next)
		c.next++
		c.inflight--
		c.signalLocked()
		c.mu.Unlock()
	}
}

func (c *OrderedCommitter) Inflight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inflight
}

func (c *OrderedCommitter) WaitBelow(ctx context.Context, limit int) error {
	for {
		c.mu.Lock()
		if c.inflight < limit {
			c.mu.Unlock()
			return nil
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (c *OrderedCommitter) signalLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}
