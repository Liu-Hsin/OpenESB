package retry

import (
	"context"
	"errors"
	"fmt"

	"github.com/openesb/forwardmq/pkg/contract"
)

const (
	ReasonMaxAttemptsExceeded = "max_attempts_exceeded"
	ReasonNonRetryable4xx     = "non_retryable_4xx"
	ReasonInvalidTargetURL    = "invalid_target_url"
	ReasonShutdownPending     = "shutdown_pending_retry"
	ReasonRetryQueueFull      = "retry_queue_full"
)

func PutDLQ(ctx context.Context, store contract.QueueStore, msg *contract.Message, reason string) error {
	if store == nil {
		return errors.New("nil queue store")
	}
	if msg == nil {
		return errors.New("nil message")
	}
	if reason == "" {
		return errors.New("empty DLQ reason")
	}
	if err := store.PutDLQ(ctx, msg, reason); err != nil {
		return fmt.Errorf("put message %q into DLQ (%s): %w", msg.ID, reason, err)
	}
	return nil
}
