package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

type Submitter interface {
	Submit(context.Context, *contract.Message, *OrderedCommitter) error
}

type Scheduler struct {
	store     contract.QueueStore
	submitter Submitter
	committer *OrderedCommitter
	partition int32
	cfg       Config
}

func NewScheduler(store contract.QueueStore, partition int32, submitter Submitter, cfg Config) (*Scheduler, error) {
	if store == nil {
		return nil, errors.New("nil queue store")
	}
	if submitter == nil {
		return nil, errors.New("nil task submitter")
	}
	if partition < 0 {
		return nil, errors.New("negative partition")
	}
	return &Scheduler{
		store:     store,
		submitter: submitter,
		committer: NewOrderedCommitter(store, partition),
		partition: partition,
		cfg:       cfg.withDefaults(),
	}, nil
}

func (s *Scheduler) Committer() *OrderedCommitter {
	return s.committer
}

func (s *Scheduler) Run(fetchCtx, dispatchCtx context.Context) error {
	cursor := int64(0)
	interval := s.cfg.FetchInterval
	for {
		if err := fetchCtx.Err(); err != nil {
			return nil
		}
		available := s.cfg.PartitionInflight - s.committer.Inflight()
		if available <= 0 {
			if err := s.committer.WaitBelow(fetchCtx, s.cfg.PartitionInflight); err != nil {
				return nil
			}
			continue
		}
		limit := s.cfg.FetchBatch
		if limit > available {
			limit = available
		}
		messages, err := s.store.Fetch(fetchCtx, s.partition, cursor, limit)
		if err != nil {
			if fetchCtx.Err() != nil {
				return nil
			}
			return fmt.Errorf("fetch partition %d at offset %d: %w", s.partition, cursor, err)
		}
		if len(messages) == 0 {
			if !sleepContext(fetchCtx, interval) {
				return nil
			}
			if interval < s.cfg.MaxFetchInterval {
				interval *= 2
				if interval > s.cfg.MaxFetchInterval {
					interval = s.cfg.MaxFetchInterval
				}
			}
			continue
		}
		interval = s.cfg.FetchInterval
		for _, msg := range messages {
			if msg == nil {
				return errors.New("queue store returned nil message")
			}
			if !s.committer.Track(msg.Offset) {
				return fmt.Errorf("duplicate or stale offset %d from partition %d", msg.Offset, s.partition)
			}
			if err := s.submitter.Submit(dispatchCtx, msg, s.committer); err != nil {
				s.committer.Untrack(msg.Offset)
				return fmt.Errorf("submit partition %d offset %d: %w", s.partition, msg.Offset, err)
			}
			cursor = msg.Offset + 1
		}
	}
}

func sleepContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
