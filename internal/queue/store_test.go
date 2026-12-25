package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/openesb/forwardmq/pkg/contract"
)

func TestStoreEnqueueFetchCommitAndRecovery(t *testing.T) {
	cfg := StoreConfig{
		Partitions:         2,
		DataDir:            t.TempDir(),
		QueueCapacity:      2,
		WALBatchSize:       1,
		WALFlushIntervalMS: 1,
	}
	store, err := NewQueueStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	msg := &contract.Message{TargetURL: "https://api.example.test/hook", Method: "POST", Body: []byte("payload")}
	offset, err := store.Enqueue(context.Background(), msg)
	if err != nil || offset != 0 {
		t.Fatalf("Enqueue() = %d, %v; want offset 0", offset, err)
	}
	var partition int32
	var messages []*contract.Message
	for id := int32(0); id < 2; id++ {
		messages, err = store.Fetch(context.Background(), id, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) == 1 {
			partition = id
			break
		}
	}
	if len(messages) != 1 || messages[0].Offset != 0 || string(messages[0].Body) != "payload" {
		t.Fatalf("Fetch() = %#v", messages)
	}
	if err := store.Commit(context.Background(), partition, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(context.Background(), partition, 0); err != nil {
		t.Fatalf("repeated commit failed: %v", err)
	}
	if err := store.Commit(context.Background(), partition, -1); !errors.Is(err, contract.ErrInvalidParam) {
		t.Fatalf("negative commit error=%v, want invalid parameter", err)
	}
	if err := closeStore(store); err != nil {
		t.Fatal(err)
	}

	store, err = NewQueueStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(store)
	messages, err = store.Fetch(context.Background(), partition, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 0 {
		t.Fatalf("Fetch after committed recovery returned %d messages", len(messages))
	}
}

func TestStoreConcurrentEnqueuePublishesOffsetsInOrder(t *testing.T) {
	cfg := StoreConfig{
		Partitions:         1,
		DataDir:            t.TempDir(),
		QueueCapacity:      16,
		WALBatchSize:       8,
		WALFlushIntervalMS: 5,
	}
	store, err := NewQueueStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(store)
	const count = 8
	var wg sync.WaitGroup
	errs := make(chan error, count)
	for n := 0; n < count; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			msg := &contract.Message{
				TargetURL: "https://parallel.example.test/hook",
				Method:    "POST",
				Headers:   map[string]string{"X-Sequence": fmt.Sprint(n)},
			}
			if _, err := store.Enqueue(context.Background(), msg); err != nil {
				errs <- err
			}
		}(n)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	messages, err := store.Fetch(context.Background(), 0, 0, count)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != count {
		t.Fatalf("Fetch returned %d messages, want %d", len(messages), count)
	}
	for offset, msg := range messages {
		if msg.Offset != int64(offset) {
			t.Fatalf("message at index %d has offset %d", offset, msg.Offset)
		}
	}
}

func TestStoreQueueFullAndDLQ(t *testing.T) {
	cfg := StoreConfig{
		Partitions:         1,
		DataDir:            t.TempDir(),
		QueueCapacity:      1,
		WALBatchSize:       1,
		WALFlushIntervalMS: 1,
	}
	store, err := NewQueueStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(store)
	msg := &contract.Message{TargetURL: "https://api.example.test/hook", Method: "POST"}
	if _, err := store.Enqueue(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enqueue(context.Background(), msg); !errors.Is(err, contract.ErrQueueFull) {
		t.Fatalf("second Enqueue() error = %v, want ErrQueueFull", err)
	}
	if err := store.PutDLQ(context.Background(), msg, "failed"); err != nil {
		t.Fatal(err)
	}
	concrete, ok := store.(*QueueStore)
	if !ok {
		t.Fatal("NewQueueStore returned a non-queue implementation")
	}
	if stats := concrete.Stats(); len(stats) != 1 || stats[0].DLQCount != 1 {
		t.Fatalf("DLQ stats = %#v, want one dead letter", stats)
	}
}

func closeStore(store contract.QueueStore) error {
	closer, ok := store.(interface{ Close() error })
	if !ok {
		return nil
	}
	return closer.Close()
}
