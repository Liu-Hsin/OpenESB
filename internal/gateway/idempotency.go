package gateway

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"
)

var errIdempotencyCapacity = errors.New("idempotency table is full of pending requests")

type idempotentEntry struct {
	key       string
	offset    int64
	partition int32
	messageID string
	expires   time.Time
	pending   bool
	done      chan struct{}
}

type idempotencyTable struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration
	entries  map[string]*list.Element
	lru      *list.List
}

func newIdempotencyTable(capacity int, ttl time.Duration) *idempotencyTable {
	return &idempotencyTable{
		capacity: capacity,
		ttl:      ttl,
		entries:  make(map[string]*list.Element, capacity),
		lru:      list.New(),
	}
}

func (t *idempotencyTable) reserve(ctx context.Context, key string) (*idempotentEntry, bool, error) {
	for {
		t.mu.Lock()
		if element := t.entries[key]; element != nil {
			entry := element.Value.(*idempotentEntry)
			if entry.pending {
				done := entry.done
				t.mu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return nil, false, ctx.Err()
				}
			}
			if time.Now().After(entry.expires) {
				t.remove(element)
			} else {
				t.lru.MoveToFront(element)
				t.mu.Unlock()
				return entry, false, nil
			}
		}

		for len(t.entries) >= t.capacity {
			oldest := t.lru.Back()
			if oldest == nil {
				t.mu.Unlock()
				return nil, false, errIdempotencyCapacity
			}
			entry := oldest.Value.(*idempotentEntry)
			if entry.pending {
				oldest = oldest.Prev()
				for oldest != nil && oldest.Value.(*idempotentEntry).pending {
					oldest = oldest.Prev()
				}
				if oldest == nil {
					t.mu.Unlock()
					return nil, false, errIdempotencyCapacity
				}
			}
			t.remove(oldest)
		}

		entry := &idempotentEntry{key: key, pending: true, done: make(chan struct{})}
		t.entries[key] = t.lru.PushFront(entry)
		t.mu.Unlock()
		return entry, true, nil
	}
}

func (t *idempotencyTable) complete(entry *idempotentEntry, offset int64, partition int32, messageID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if element := t.entries[entry.key]; element != nil && element.Value.(*idempotentEntry) == entry {
		entry.offset = offset
		entry.partition = partition
		entry.messageID = messageID
		entry.expires = time.Now().Add(t.ttl)
		entry.pending = false
		close(entry.done)
		entry.done = nil
	}
}

func (t *idempotencyTable) rollback(entry *idempotentEntry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if element := t.entries[entry.key]; element != nil && element.Value.(*idempotentEntry) == entry {
		delete(t.entries, entry.key)
		t.lru.Remove(element)
		entry.pending = false
		close(entry.done)
		entry.done = nil
	}
}

func (t *idempotencyTable) remove(element *list.Element) {
	entry := element.Value.(*idempotentEntry)
	delete(t.entries, entry.key)
	t.lru.Remove(element)
}
