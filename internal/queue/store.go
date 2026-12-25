package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openesb/forwardmq/internal/observability"
	"github.com/openesb/forwardmq/pkg/contract"
)

var logger = observability.NewLogger()

type QueueStore struct {
	cfg        StoreConfig
	partitions []*partition
	dlq        *partition
	closed     atomic.Bool
	closeDone  chan struct{}
	closeErr   error
}

type PartitionStats struct {
	Partition               int32   `json:"partition"`
	Depth                   int     `json:"depth"`
	CommittedOffset         int64   `json:"committed_offset"`
	DLQCount                int64   `json:"dlq_count"`
	WALFsyncDurationSeconds float64 `json:"-"`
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
	store := &QueueStore{
		cfg: cfg, partitions: make([]*partition, cfg.Partitions), closeDone: make(chan struct{}),
	}
	for id := range store.partitions {
		p, err := openPartition(cfg, int32(id), false)
		if err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("open partition %d: %w", id, err)
		}
		store.partitions[id] = p
	}
	dlq, err := openPartition(cfg, dlqPartitionID, true)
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
	records, segments, next, discarded, err := recoverWALLimited(cfg.DataDir, id, committed, cfg.QueueCapacity)
	if err != nil {
		return nil, err
	}
	if next < committed+1 {
		next = committed + 1
	}
	if discarded > 0 {
		logger.Warn("recovery exceeded queue capacity; keeping newest messages",
			"ts", time.Now().UnixMilli(), "trace_id", "", "partition", id,
			"discarded", discarded, "capacity", cfg.QueueCapacity)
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
		published: next,
		pending:   make(map[int64]*contract.Message),
		failed:    make(map[int64]struct{}),
		ring:      NewRingBuffer(cfg.QueueCapacity, base),
		isDLQ:     isDLQ,
	}
	p.cond = sync.NewCond(&p.mu)
	if isDLQ {
		p.dlqCounts = make([]int64, cfg.Partitions)
	}
	for _, record := range records {
		msg := fromEnvelope(record.entry.Message)
		if isDLQ && record.entry.Reason != "" {
			if msg.Headers == nil {
				msg.Headers = make(map[string]string)
			}
			msg.Headers["X-DLQ-Reason"] = record.entry.Reason
		}
		if isDLQ && record.entry.SourcePartition >= 0 && int(record.entry.SourcePartition) < cfg.Partitions {
			p.dlqCounts[record.entry.SourcePartition]++
		}
		if !p.ring.Push(msg) {
			return nil, errors.New("recovered messages exceed queue capacity")
		}
	}
	if p.ring.Len() == cfg.QueueCapacity {
		p.fullSince = time.Now()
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
	enqueueLocked := true
	defer func() {
		if enqueueLocked {
			p.enqueueMu.Unlock()
		}
	}()
	if s.closed.Load() {
		return 0, contract.ErrNotReady
	}
	if p.writer.failed() {
		return 0, fmt.Errorf("%w: WAL writer is unavailable", contract.ErrStorage)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	p.mu.Lock()
	if p.publishErr != nil {
		err := p.publishErr
		p.mu.Unlock()
		return 0, fmt.Errorf("%w: %v", contract.ErrStorage, err)
	}
	if p.ring.Len()+p.reserved >= p.ring.capacity {
		if p.fullSince.IsZero() {
			p.fullSince = time.Now()
		}
		p.mu.Unlock()
		return 0, contract.ErrQueueFull
	}
	offset := p.next
	p.next++
	p.reserved++
	if p.ring.Len()+p.reserved >= p.ring.capacity && p.fullSince.IsZero() {
		p.fullSince = time.Now()
	}
	p.pendingWG.Add(1)
	p.mu.Unlock()
	defer p.pendingWG.Done()

	sourcePartition := msg.Partition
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
	payload, err := json.Marshal(walEntry{
		Message: toEnvelope(enqueued), Reason: reason, SourcePartition: sourcePartition,
	})
	if err != nil {
		p.releaseReservation(offset)
		p.markFailed(offset)
		p.mu.Lock()
		if p.next == offset+1 {
			p.next--
		}
		p.mu.Unlock()
		return 0, fmt.Errorf("%w: encode WAL message: %v", contract.ErrStorage, err)
	}
	if p.writer.failed() {
		p.releaseReservation(offset)
		p.markFailed(offset)
		p.mu.Lock()
		if p.next == offset+1 {
			p.next--
		}
		p.mu.Unlock()
		return 0, fmt.Errorf("%w: WAL writer is unavailable", contract.ErrStorage)
	}
	done := p.writer.submit(offset, payload)
	p.enqueueMu.Unlock()
	enqueueLocked = false

	if err := <-done; err != nil {
		p.releaseReservation(offset)
		p.markFailed(offset)
		return 0, fmt.Errorf("%w: %v", contract.ErrStorage, err)
	}

	p.mu.Lock()
	p.pending[offset] = enqueued
	for {
		next, ok := p.pending[p.published]
		if !ok {
			break
		}
		if !p.ring.Push(next) {
			p.publishErr = fmt.Errorf("partition %d ring rejected persisted offset %d", p.id, p.published)
			p.cond.Broadcast()
			p.mu.Unlock()
			return 0, fmt.Errorf("%w: %v", contract.ErrStorage, p.publishErr)
		}
		delete(p.pending, p.published)
		p.published++
		p.reserved--
		if p.isDLQ {
			p.dlqCount++
			if sourcePartition >= 0 && int(sourcePartition) < len(p.dlqCounts) {
				p.dlqCounts[sourcePartition]++
			}
		}
	}
	if p.ring.Len() < p.ring.capacity && p.reserved == 0 {
		p.fullSince = time.Time{}
	}
	p.cond.Broadcast()
	for p.published <= offset && p.publishErr == nil {
		p.cond.Wait()
	}
	if p.publishErr != nil {
		err := p.publishErr
		p.mu.Unlock()
		return 0, fmt.Errorf("%w: %v", contract.ErrStorage, err)
	}
	p.mu.Unlock()
	return offset, nil
}

func (p *partition) releaseReservation(offset int64) {
	p.mu.Lock()
	if _, ok := p.pending[offset]; !ok && p.reserved > 0 {
		p.reserved--
	}
	if p.ring.Len()+p.reserved < p.ring.capacity {
		p.fullSince = time.Time{}
	}
	p.cond.Broadcast()
	p.mu.Unlock()
}

func (p *partition) markFailed(offset int64) {
	p.mu.Lock()
	p.failed[offset] = struct{}{}
	for {
		if _, failed := p.failed[p.published]; failed {
			delete(p.failed, p.published)
			p.published++
			p.cond.Broadcast()
			continue
		}
		next, ok := p.pending[p.published]
		if !ok {
			break
		}
		if !p.ring.Push(next) {
			p.publishErr = fmt.Errorf("partition %d ring rejected persisted offset %d", p.id, p.published)
			p.cond.Broadcast()
			break
		}
		delete(p.pending, p.published)
		p.published++
	}
	p.cond.Broadcast()
	p.mu.Unlock()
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
	if offset < 0 {
		return contract.ErrInvalidParam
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
	if offset >= p.published {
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
	if p.ring.Len()+p.reserved < p.ring.capacity {
		p.fullSince = time.Time{}
	}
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
		<-s.closeDone
		return s.closeErr
	}
	var closeErr error
	defer close(s.closeDone)
	all := append(append([]*partition(nil), s.partitions...), s.dlq)
	for _, p := range all {
		if p == nil {
			continue
		}
		p.enqueueMu.Lock()
		p.enqueueMu.Unlock()
		p.pendingWG.Wait()
		if err := p.writer.close(); err != nil && closeErr == nil {
			closeErr = err
		}
	}
	s.closeErr = closeErr
	return s.closeErr
}

func (s *QueueStore) Stats() []PartitionStats {
	stats := make([]PartitionStats, 0, len(s.partitions))
	s.dlq.mu.RLock()
	for _, p := range s.partitions {
		p.mu.RLock()
		stats = append(stats, PartitionStats{
			Partition:               p.id,
			Depth:                   p.ring.Len(),
			CommittedOffset:         p.committed,
			DLQCount:                s.dlq.dlqCounts[p.id],
			WALFsyncDurationSeconds: p.writer.fsyncDurationSeconds(),
		})
		p.mu.RUnlock()
	}
	s.dlq.mu.RUnlock()
	return stats
}

func (s *QueueStore) PartitionCount() int {
	return len(s.partitions)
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
	now := time.Now()
	for _, p := range s.partitions {
		p.mu.RLock()
		fullSince := p.fullSince
		publishErr := p.publishErr
		p.mu.RUnlock()
		if publishErr != nil {
			return false
		}
		if !fullSince.IsZero() && now.Sub(fullSince) >= time.Second {
			return false
		}
	}
	return !s.closed.Load() && s.dataDirWritable()
}

func (s *QueueStore) dataDirWritable() bool {
	f, err := os.CreateTemp(s.cfg.DataDir, ".ready-*")
	if err != nil {
		logger.Warn("readiness write check failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		return false
	}
	name := f.Name()
	if _, err := f.Write([]byte{0}); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		logger.Warn("readiness write check failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		return false
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		logger.Warn("readiness sync check failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		return false
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		logger.Warn("readiness close check failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		return false
	}
	if err := os.Remove(name); err != nil {
		logger.Warn("readiness cleanup failed", "ts", time.Now().UnixMilli(), "trace_id", "", "error", err)
		return false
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
