package forwarder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/openesb/forwardmq/internal/dispatcher"
	"github.com/openesb/forwardmq/internal/retry"
	"github.com/openesb/forwardmq/pkg/contract"
)

type Forwarder struct {
	cfg    ForwarderConfig
	store  contract.QueueStore
	hosts  *hostPool
	http   *httpForwarder
	logger *slog.Logger
}

func NewForwarder(cfg ForwarderConfig, store contract.QueueStore) *Forwarder {
	cfg = cfg.withDefaults()
	hosts := newHostPool(cfg)
	return &Forwarder{
		cfg:    cfg,
		store:  store,
		hosts:  hosts,
		http:   &httpForwarder{hosts: hosts, cfg: cfg},
		logger: newJSONLogger(),
	}
}

func (f *Forwarder) Run(ctx context.Context) error {
	if f.store == nil {
		return errors.New("forwarder requires a queue store")
	}
	partitions := f.cfg.Partitions
	if source, ok := f.store.(interface{ PartitionCount() int }); ok {
		if count := source.PartitionCount(); count > 0 {
			partitions = count
		}
	}
	if partitions < 1 {
		return errors.New("forwarder requires at least one partition")
	}

	serviceCtx, cancelService := context.WithCancel(context.Background())
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	wheelCtx, cancelWheel := context.WithCancel(serviceCtx)
	cleanerDone := make(chan struct{})
	go func() {
		defer close(cleanerDone)
		f.hosts.runCleaner(serviceCtx)
	}()
	defer func() {
		cancelFetch()
		cancelWheel()
		cancelService()
		<-cleanerDone
		f.hosts.close()
	}()

	var wheel *retry.TimingWheel
	pool := newWorkerPool(f.cfg.Workers, func(ctx context.Context, item task) {
		f.process(ctx, item, wheel)
	})
	pool.Start(serviceCtx, f.cfg.Workers)
	committerMu := sync.RWMutex{}
	committers := make(map[int32]*dispatcher.OrderedCommitter)
	committerFor := func(partition int32) *dispatcher.OrderedCommitter {
		committerMu.RLock()
		defer committerMu.RUnlock()
		return committers[partition]
	}
	wheel = retry.NewTimingWheelWithCapacity(f.cfg.RetryQueueCapacity,
		func(ctx context.Context, msg *contract.Message) error {
			return pool.Submit(ctx, msg, committerFor(msg.Partition))
		},
		func(ctx context.Context, msg *contract.Message) error {
			return f.deadLetter(ctx, msg, retry.ReasonShutdownPending, committerFor(msg.Partition))
		},
	)
	wheelDone := make(chan error, 1)
	go func() { wheelDone <- wheel.Run(wheelCtx) }()

	dispatchCfg := dispatcher.Config{
		FetchBatch: f.cfg.FetchBatch, FetchInterval: time.Duration(f.cfg.FetchIntervalMS) * time.Millisecond,
		MaxFetchInterval:  time.Duration(f.cfg.MaxFetchIntervalMS) * time.Millisecond,
		PartitionInflight: f.cfg.PartitionInflight,
	}
	var schedulers sync.WaitGroup
	errorsFromSchedulers := make(chan error, partitions)
	for partition := 0; partition < partitions; partition++ {
		scheduler, err := dispatcher.NewScheduler(f.store, int32(partition), pool, dispatchCfg)
		if err != nil {
			cancelFetch()
			cancelWheel()
			pool.Close()
			pool.Wait()
			<-wheelDone
			_ = wheel.Close(context.Background())
			return err
		}
		committerMu.Lock()
		committers[int32(partition)] = scheduler.Committer()
		committerMu.Unlock()
		schedulers.Add(1)
		go func(scheduler *dispatcher.Scheduler) {
			defer schedulers.Done()
			if err := scheduler.Run(fetchCtx, serviceCtx); err != nil {
				errorsFromSchedulers <- err
			}
		}(scheduler)
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errorsFromSchedulers:
	case wheelErr := <-wheelDone:
		if wheelErr != nil {
			runErr = wheelErr
		}
	}

	cancelFetch()
	cancelWheel()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), f.cfg.ShutdownTimeout)
	defer cancelShutdown()

	if !waitGroup(shutdownCtx, &schedulers) {
		runErr = errors.Join(runErr, errors.New("partition schedulers did not stop before shutdown timeout"))
		cancelService()
		waitGroup(context.Background(), &schedulers)
	}
	select {
	case wheelErr := <-wheelDone:
		if wheelErr != nil {
			runErr = errors.Join(runErr, wheelErr)
		}
	case <-shutdownCtx.Done():
		runErr = errors.Join(runErr, errors.New("retry timing wheel did not stop before shutdown timeout"))
		cancelService()
	}

	pool.Close()
	workersDone := make(chan struct{})
	go func() {
		pool.Wait()
		close(workersDone)
	}()
	select {
	case <-workersDone:
	case <-shutdownCtx.Done():
		runErr = errors.Join(runErr, errors.New("workers did not drain before shutdown timeout"))
		cancelService()
		<-workersDone
	}

	if err := wheel.Close(shutdownCtx); err != nil {
		runErr = errors.Join(runErr, err)
	}
	if err := shutdownCtx.Err(); err != nil && runErr == nil {
		runErr = fmt.Errorf("forwarder shutdown: %w", err)
	}
	return runErr
}

func (f *Forwarder) process(ctx context.Context, item task, wheel *retry.TimingWheel) {
	msg := item.msg
	traceID := msg.Headers["X-Trace-Id"]
	targetLabel := metricTarget(msg.TargetURL)
	if msg.MaxAttempts <= 0 {
		msg.MaxAttempts = f.cfg.MaxAttempts
	}
	if _, err := parseTarget(msg.TargetURL); err != nil {
		recordForward(targetLabel, "4xx", 0)
		if dlqErr := f.deadLetter(ctx, msg, retry.ReasonInvalidTargetURL, item.committer); dlqErr != nil {
			f.logError(msg, "persist invalid target to DLQ", dlqErr)
		}
		return
	}
	if msg.Attempt >= msg.MaxAttempts {
		if err := f.deadLetter(ctx, msg, retry.ReasonMaxAttemptsExceeded, item.committer); err != nil {
			f.logError(msg, "persist message to DLQ", err)
		}
		return
	}

	result := f.http.deliver(ctx, msg)
	if result.err != nil {
		f.logger.Error("downstream delivery failed",
			"trace_id", traceID, "message_id", msg.ID,
			"target", targetLabel, "code", result.code, "error", result.err)
	}
	if result.success {
		if item.committer != nil {
			if err := item.committer.Done(ctx, msg.Offset, true); err != nil {
				f.logError(msg, "commit delivered message", err)
			}
		}
		return
	}
	if ctx.Err() != nil {
		return
	}
	if result.code == "circuit_open" {
		f.scheduleRetry(ctx, msg, item.committer, wheel, f.cfg.CircuitCooldown, false)
		return
	}
	if !result.retryable {
		if err := f.deadLetter(ctx, msg, retry.ReasonNonRetryable4xx, item.committer); err != nil {
			f.logError(msg, "persist non-retryable message to DLQ", err)
		}
		return
	}

	nextAttempt := msg.Attempt + 1
	if nextAttempt >= msg.MaxAttempts {
		if err := f.deadLetter(ctx, msg, retry.ReasonMaxAttemptsExceeded, item.committer); err != nil {
			f.logError(msg, "persist exhausted message to DLQ", err)
		}
		return
	}
	f.scheduleRetry(ctx, msg, item.committer, wheel, 0, true)
}

func (f *Forwarder) scheduleRetry(
	ctx context.Context,
	msg *contract.Message,
	committer *dispatcher.OrderedCommitter,
	wheel *retry.TimingWheel,
	delay time.Duration,
	incrementAttempt bool,
) {
	now := time.Now()
	if incrementAttempt {
		delay = retry.PrepareRetry(msg, f.cfg.BaseDelay, f.cfg.MaxDelay, now)
	} else {
		msg.NextRetryAt = now.Add(delay).UnixMilli()
	}
	if err := wheel.Schedule(msg, delay); err != nil {
		reason := retry.ReasonShutdownPending
		if errors.Is(err, retry.ErrTimingWheelFull) {
			reason = retry.ReasonRetryQueueFull
		}
		if persistErr := f.deadLetter(ctx, msg, reason, committer); persistErr != nil {
			f.logError(msg, "persist unscheduled retry to DLQ", persistErr)
		}
		return
	}
	recordRetry(metricTarget(msg.TargetURL))
}

func (f *Forwarder) deadLetter(
	ctx context.Context,
	msg *contract.Message,
	reason string,
	committer *dispatcher.OrderedCommitter,
) error {
	delay := 100 * time.Millisecond
	for {
		if err := retry.PutDLQ(ctx, f.store, msg, reason); err == nil {
			recordDLQ(reason)
			if committer != nil {
				return committer.Done(ctx, msg.Offset, true)
			}
			return nil
		} else if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		} else {
			f.logError(msg, "write DLQ", err)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		case <-timer.C:
		}
		if delay < time.Second {
			delay *= 2
			if delay > time.Second {
				delay = time.Second
			}
		}
	}
}

func (f *Forwarder) logError(msg *contract.Message, action string, err error) {
	traceID := ""
	if msg != nil {
		traceID = msg.Headers["X-Trace-Id"]
	}
	f.logger.Error(action, "trace_id", traceID, "error", err)
}

func metricTarget(target string) string {
	u, err := parseTarget(target)
	if err != nil {
		return "invalid"
	}
	return strings.ToLower(u.Host)
}

func newJSONLogger() *slog.Logger {
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey {
				attr.Key = "ts"
			}
			return attr
		},
	})
	return slog.New(handler)
}

func waitGroup(ctx context.Context, group *sync.WaitGroup) bool {
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

var _ dispatcher.Submitter = (*workerPool)(nil)
