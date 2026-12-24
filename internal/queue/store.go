package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

type QueueStore struct {
	cfg        StoreConfig
	partitions []*partition
	dlq        *partition
	closed     atomic.Bool
}

type PartitionStats struct {
	Partition       int32 `json:"partition"`
	Depth           int   `json:"depth"`
	CommittedOffset int64 `json:"committed_offset"`
	DLQCount        int64 `json:"dlq_count"`
}

var _ contract.QueueStore = (*QueueStore)(nil)

func NewQueueStore(cfg StoreConfig) (contract.QueueStore, error) {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	store := &QueueStore{cfg: cfg, partitions: make([]*partition, cfg.Partitions)}
	for id := range store.partitions {
		p, err := openPartition(cfg, int32(id), false)
		if err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("open partition %d: %w", id, err)
		}
		store.partitions[id] = p
	}
	dlq, err := openPartition(cfg, int32(cfg.Partitions), true)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("open DLQ partition: %w", err)
	}
	store.dlq = dlq
	return store, nil
}

func openPartition(cfg StoreConfig, id int32, isDLQ bool) (*partition, error) {
	committed, err := readCheckpoint(cfg.DataDir, id)
	if err != nil {
		return nil, err
	}
	records, segments, next, err := recoverWAL(cfg.DataDir, id, committed)
	if err != nil {
		return nil, err
	}
	if next < committed+1 {
		next = committed + 1
	}
	if len(records) > cfg.QueueCapacity {
		slog.Warn("recovery exceeded queue capacity; keeping newest messages",
			"ts", time.Now().UnixMilli(), "trace_id", "", "partition", id,
			"recovered", len(records), "capacity", cfg.QueueCapacity)
		records = records[len(records)-cfg.QueueCapacity:]
	}
	base := committed + 1
	if len(records) > 0 {
		base = records[0].offset
	} else {
		base = next
	}
	p := &partition{
		id:        id,
		dir:       cfg.DataDir,
		committed: committed,
		next:      next,
		ring:      NewRingBuffer(cfg.QueueCapacity, base),
	}
	for _, record := range records {
		msg := fromEnvelope(record.entry.Message)
		if isDLQ && record.entry.Reason != "" {
			if msg.Headers == nil {
				msg.Headers = make(map[string]string)
			}
			msg.Headers["X-DLQ-Reason"] = record.entry.Reason
		}
		if !p.ring.Push(msg) {
			return nil, errors.New("recovered messages exceed queue capacity")
		}
	}
	p.dlqCount = int64(next)
	p.writer, err = newWALWriter(cfg.DataDir, id, cfg.WALSegmentBytes, cfg.WALBatchSize,
		time.Duration(cfg.WALFlushIntervalMS)*time.Millisecond, segments)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (s *QueueStore) Enqueue(ctx context.Context, msg *contract.Message) (int64, error) {
	if msg == nil {
		return 0, contract.ErrInvalidParam
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	id, err := routePartition(msg.TargetURL, len(s.partitions))
	if err != nil {
		return 0, err
	}
	p := s.partitions[id]
	return s.enqueue(ctx, p, msg, "")
}

func (s *QueueStore) enqueue(ctx context.Context, p *partition, msg *contract.Message, reason string) (int64, error) {
	if s.closed.Load() {
		return 0, contract.ErrNotReady
	}
	p.enqueueMu.Lock()
	defer p.enqueueMu.Unlock()
	if s.closed.Load() {
		return 0, contract.ErrNotReady
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	p.mu.RLock()
	if p.ring.Len() >= p.ring.capacity {
		p.mu.RUnlock()
		return 0, contract.ErrQueueFull
	}
	offset := p.next
	p.mu.RUnlock()

	enqueued := cloneMessage(msg)
	enqueued.Partition = p.id
	enqueued.Offset = offset
	if enqueued.CreatedAt == 0 {
		enqueued.CreatedAt = time.Now().UnixMilli()
	}
	if reason != "" {
		if enqueued.Headers == nil {
			enqueued.Headers = make(map[string]string)
		}
		enqueued.Headers["X-DLQ-Reason"] = reason
	}
	payload, err := json.Marshal(walEntry{Message: toEnvelope(enqueued), Reason: reason})
	if err != nil {
		return 0, fmt.Errorf("%w: encode WAL message: %v", contract.ErrStorage, err)
	}
	if err := p.writer.append(offset, payload); err != nil {
		return 0, fmt.Errorf("%w: %v", contract.ErrStorage, err)
	}

	p.mu.Lock()
	pushed := p.ring.Push(enqueued)
	if pushed {
		p.next++
		if reason != "" {
			p.dlqCount++
		}
	}
	p.mu.Unlock()
	if !pushed {
		return 0, fmt.Errorf("%w: durable message could not enter memory queue", contract.ErrStorage)
	}
	return offset, nil
}

func (s *QueueStore) Fetch(ctx context.Context, id int32, offset int64, limit int) ([]*contract.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if offset < 0 || limit < 1 {
		return nil, contract.ErrInvalidParam
	}
	p, err := s.getPartition(id)
	if err != nil {
		return nil, err
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ring.RangeFrom(offset, limit), nil
}

func (s *QueueStore) Commit(ctx context.Context, id int32, offset int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := s.getPartition(id)
	if err != nil {
		return err
	}
	p.commitMu.Lock()
	defer p.commitMu.Unlock()
	p.mu.RLock()
	if offset <= p.committed {
		p.mu.RUnlock()
		return nil
	}
	if offset >= p.next {
		p.mu.RUnlock()
		return contract.ErrInvalidParam
	}
	p.mu.RUnlock()

	if err := writeCheckpoint(p.dir, p.id, offset); err != nil {
		return fmt.Errorf("%w: %v", contract.ErrStorage, err)
	}
	p.mu.Lock()
	p.committed = offset
	p.ring.RemoveBefore(offset + 1)
	p.mu.Unlock()
	if err := p.writer.removeCommitted(offset); err != nil {
		return fmt.Errorf("%w: %v", contract.ErrStorage, err)
	}
	return nil
}

func (s *QueueStore) PutDLQ(ctx context.Context, msg *contract.Message, reason string) error {
	if msg == nil || reason == "" {
		return contract.ErrInvalidParam
	}
	_, err := s.enqueue(ctx, s.dlq, msg, reason)
	return err
}

func (s *QueueStore) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	var closeErr error
	all := append(append([]*partition(nil), s.partitions...), s.dlq)
	for _, p := range all {
		if p == nil {
			continue
		}
		p.enqueueMu.Lock()
		if err := p.writer.close(); err != nil && closeErr == nil {
			closeErr = err
		}
		p.enqueueMu.Unlock()
	}
	return closeErr
}

func (s *QueueStore) Stats() []PartitionStats {
	stats := make([]PartitionStats, 0, len(s.partitions))
	s.dlq.mu.RLock()
	dlqCount := s.dlq.dlqCount
	s.dlq.mu.RUnlock()
	for _, p := range s.partitions {
		p.mu.RLock()
		stats = append(stats, PartitionStats{
			Partition:       p.id,
			Depth:           p.ring.Len(),
			CommittedOffset: p.committed,
			DLQCount:        dlqCount,
		})
		p.mu.RUnlock()
	}
	return stats
}

func (s *QueueStore) Ready() bool {
	if s.closed.Load() {
		return false
	}
	for _, p := range append(append([]*partition(nil), s.partitions...), s.dlq) {
		if p == nil || p.writer.failed() {
			return false
		}
	}
	return true
}

func (s *QueueStore) getPartition(id int32) (*partition, error) {
	if id < 0 || int(id) >= len(s.partitions) {
		return nil, contract.ErrInvalidParam
	}
	return s.partitions[id], nil
}

func cloneMessage(msg *contract.Message) *contract.Message {
	copyOf := *msg
	copyOf.Body = append([]byte(nil), msg.Body...)
	if msg.Headers != nil {
		copyOf.Headers = make(map[string]string, len(msg.Headers))
		for key, value := range msg.Headers {
			copyOf.Headers[key] = value
		}
	}
	return &copyOf
}

func toEnvelope(msg *contract.Message) *messageEnvelope {
	return &messageEnvelope{
		ID: msg.ID, IdempotencyKey: msg.IdempotencyKey, Partition: msg.Partition,
		Offset: msg.Offset, TargetURL: msg.TargetURL, Method: msg.Method,
		Headers: msg.Headers, Body: msg.Body, CreatedAt: msg.CreatedAt,
		Attempt: msg.Attempt, NextRetryAt: msg.NextRetryAt, MaxAttempts: msg.MaxAttempts,
	}
}

func fromEnvelope(msg *messageEnvelope) *contract.Message {
	return &contract.Message{
		ID: msg.ID, IdempotencyKey: msg.IdempotencyKey, Partition: msg.Partition,
		Offset: msg.Offset, TargetURL: msg.TargetURL, Method: msg.Method,
		Headers: msg.Headers, Body: msg.Body, CreatedAt: msg.CreatedAt,
		Attempt: msg.Attempt, NextRetryAt: msg.NextRetryAt, MaxAttempts: msg.MaxAttempts,
	}
}

