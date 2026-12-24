package queue

import (
	"context"
	"errors"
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
}

func closeStore(store contract.QueueStore) error {
	closer, ok := store.(interface{ Close() error })
	if !ok {
		return nil
	}
	return closer.Close()
}
