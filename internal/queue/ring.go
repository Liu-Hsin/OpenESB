package queue

import (
	"sync"

	"github.com/openesb/forwardmq/pkg/contract"
)

type RingBuffer struct {
	buf      []*contract.Message
	head     int
	count    int
	capacity int
	base     int64
	mu       sync.RWMutex
}

func NewRingBuffer(capacity int, baseOffset int64) *RingBuffer {
	if capacity < 1 {
		panic("ring capacity must be positive")
	}
	return &RingBuffer{
		buf:      make([]*contract.Message, capacity),
		capacity: capacity,
		base:     baseOffset,
	}
}

func (r *RingBuffer) Push(m *contract.Message) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == r.capacity {
		return false
	}
	idx := (r.head + r.count) % r.capacity
	r.buf[idx] = m
	r.count++
	return true
}

func (r *RingBuffer) Pop() (*contract.Message, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 0 {
		return nil, false
	}
	m := r.buf[r.head]
	r.buf[r.head] = nil
	r.head = (r.head + 1) % r.capacity
	r.count--
	r.base++
	return m, true
}

func (r *RingBuffer) RangeFrom(offset int64, limit int) []*contract.Message {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if limit <= 0 || offset < r.base {
		return []*contract.Message{}
	}
	start := offset - r.base
	if start >= int64(r.count) {
		return []*contract.Message{}
	}
	count := r.count - int(start)
	if count > limit {
		count = limit
	}
	result := make([]*contract.Message, count)
	for i := 0; i < count; i++ {
		result[i] = cloneMessage(r.buf[(r.head+int(start)+i)%r.capacity])
	}
	return result
}

func (r *RingBuffer) RemoveBefore(offset int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.count > 0 && r.base < offset {
		r.buf[r.head] = nil
		r.head = (r.head + 1) % r.capacity
		r.count--
		r.base++
	}
}

func (r *RingBuffer) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.count
}

func (r *RingBuffer) BaseOffset() int64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.base
}
