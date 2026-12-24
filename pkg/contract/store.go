package contract

import "context"

type QueueStore interface {
	Enqueue(ctx context.Context, msg *Message) (offset int64, err error)
	Fetch(ctx context.Context, partition int32, offset int64, limit int) ([]*Message, error)
	Commit(ctx context.Context, partition int32, offset int64) error
	PutDLQ(ctx context.Context, msg *Message, reason string) error
}
