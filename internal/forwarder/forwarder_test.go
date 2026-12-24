package forwarder

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

type memoryStore struct {
	mu       sync.Mutex
	messages []*contract.Message
	commits  []int64
	dlq      []string
	commitCh chan int64
}

func newMemoryStore(messages ...*contract.Message) *memoryStore {
	return &memoryStore{messages: messages, commitCh: make(chan int64, 16)}
}

func (s *memoryStore) PartitionCount() int {
	return 1
}

func (s *memoryStore) Enqueue(context.Context, *contract.Message) (int64, error) {
	return 0, errors.New("not implemented")
}

func (s *memoryStore) Fetch(ctx context.Context, partition int32, offset int64, limit int) ([]*contract.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if partition != 0 {
		return nil, errors.New("unexpected partition")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]*contract.Message, 0, limit)
	for _, msg := range s.messages {
		if msg.Offset >= offset {
			result = append(result, msg)
			if len(result) == limit {
				break
			}
		}
	}
	return result, nil
}

func (s *memoryStore) Commit(_ context.Context, _ int32, offset int64) error {
	s.mu.Lock()
	s.commits = append(s.commits, offset)
	remaining := s.messages[:0]
	for _, msg := range s.messages {
		if msg.Offset > offset {
			remaining = append(remaining, msg)
		}
	}
	s.messages = remaining
	s.mu.Unlock()
	select {
	case s.commitCh <- offset:
	default:
	}
	return nil
}

func (s *memoryStore) PutDLQ(_ context.Context, msg *contract.Message, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dlq = append(s.dlq, reason+":"+msg.ID)
	return nil
}

func (s *memoryStore) state() ([]int64, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.commits...), append([]string(nil), s.dlq...)
}

func testForwarderConfig() ForwarderConfig {
	return ForwarderConfig{
		Workers: 4, HostConcurrency: 4, HostQPS: 1000,
		FetchIntervalMS: 1, MaxFetchIntervalMS: 2,
		BaseDelay: 5 * time.Millisecond, MaxDelay: 10 * time.Millisecond,
		TotalTimeout: time.Second, ShutdownTimeout: 2 * time.Second,
	}
}

func waitForCommit(t *testing.T, store *memoryStore, expected int64) {
	t.Helper()
	select {
	case offset := <-store.commitCh:
		if offset != expected {
			t.Fatalf("committed offset = %d, want %d", offset, expected)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for offset commit")
	}
}

func waitForDLQ(t *testing.T, store *memoryStore, expected string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, entries := store.state()
		for _, entry := range entries {
			if entry == expected {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, entries := store.state()
	t.Fatalf("DLQ entries = %v, want %q", entries, expected)
}

func TestForwarderForwardsAndCommits(t *testing.T) {
	requestReceived := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestReceived <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := newMemoryStore(&contract.Message{
		ID: "ok", Partition: 0, Offset: 0, TargetURL: server.URL,
		Method: http.MethodPost, MaxAttempts: 1,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(testForwarderConfig(), store).Run(ctx) }()
	select {
	case <-requestReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("downstream did not receive message")
	}
	waitForCommit(t, store, 0)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	commits, dlq := store.state()
	if len(commits) == 0 || len(dlq) != 0 {
		t.Fatalf("commits = %v, DLQ = %v", commits, dlq)
	}
}

func TestForwarderRetriesThenSucceeds(t *testing.T) {
	var mu sync.Mutex
	attempts := 0
	succeeded := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		current := attempts
		mu.Unlock()
		if got := r.Header.Get("X-Attempt"); got != strconv.Itoa(current) {
			t.Errorf("X-Attempt = %q, want %d", got, current)
		}
		if current < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		succeeded <- struct{}{}
	}))
	defer server.Close()

	store := newMemoryStore(&contract.Message{
		ID: "retry", Partition: 0, Offset: 0, TargetURL: server.URL,
		Method: http.MethodPost, MaxAttempts: 3,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(testForwarderConfig(), store).Run(ctx) }()
	select {
	case <-succeeded:
	case <-time.After(4 * time.Second):
		t.Fatal("retry sequence did not reach success")
	}
	waitForCommit(t, store, 0)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts != 3 {
		t.Fatalf("attempts = %d, want 3", gotAttempts)
	}
	_, dlq := store.state()
	if len(dlq) != 0 {
		t.Fatalf("unexpected DLQ entries: %v", dlq)
	}
}

func TestForwarderSendsNonRetryableResponseToDLQ(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	store := newMemoryStore(&contract.Message{
		ID: "bad", Partition: 0, Offset: 0, TargetURL: server.URL,
		Method: http.MethodPost, MaxAttempts: 5,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(testForwarderConfig(), store).Run(ctx) }()
	waitForDLQ(t, store, "non_retryable_4xx:bad")
	waitForCommit(t, store, 0)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	_, dlq := store.state()
	if len(dlq) != 1 || dlq[0] != "non_retryable_4xx:bad" {
		t.Fatalf("DLQ entries = %v", dlq)
	}
}

func TestForwarderDeadLettersAfterMaxAttempts(t *testing.T) {
	var mu sync.Mutex
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		attempts++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	store := newMemoryStore(&contract.Message{
		ID: "exhausted", Partition: 0, Offset: 0, TargetURL: server.URL,
		Method: http.MethodPost, MaxAttempts: 3,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(testForwarderConfig(), store).Run(ctx) }()
	waitForDLQ(t, store, "max_attempts_exceeded:exhausted")
	waitForCommit(t, store, 0)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts != 3 {
		t.Fatalf("attempts = %d, want 3", gotAttempts)
	}
	_, dlq := store.state()
	if len(dlq) != 1 || dlq[0] != "max_attempts_exceeded:exhausted" {
		t.Fatalf("DLQ entries = %v", dlq)
	}
}

func TestForwarderDoesNotConsumeAttemptsWhileCircuitOpen(t *testing.T) {
	var mu sync.Mutex
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		attempts++
		current := attempts
		mu.Unlock()
		if current == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	store := newMemoryStore(&contract.Message{
		ID: "circuit", Partition: 0, Offset: 0, TargetURL: server.URL,
		Method: http.MethodPost, MaxAttempts: 2,
	})
	cfg := testForwarderConfig()
	cfg.CircuitMinSamples = 1
	cfg.CircuitCooldown = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(cfg, store).Run(ctx) }()
	waitForCommit(t, store, 0)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts != 2 {
		t.Fatalf("downstream attempts = %d, want 2", gotAttempts)
	}
	_, dlq := store.state()
	if len(dlq) != 0 {
		t.Fatalf("unexpected DLQ entries: %v", dlq)
	}
}

func TestForwarderDeadLettersInvalidTarget(t *testing.T) {
	store := newMemoryStore(&contract.Message{
		ID: "invalid", Partition: 0, Offset: 0, TargetURL: "file:///etc/passwd",
		Method: http.MethodPost, MaxAttempts: 3,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(testForwarderConfig(), store).Run(ctx) }()
	waitForCommit(t, store, 0)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	_, dlq := store.state()
	if len(dlq) != 1 || dlq[0] != "invalid_target_url:invalid" {
		t.Fatalf("DLQ entries = %v", dlq)
	}
}

func TestForwarderShutdownPersistsPendingRetryBeforeCommit(t *testing.T) {
	firstAttempt := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstAttempt <- struct{}{}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	store := newMemoryStore(&contract.Message{
		ID: "pending", Partition: 0, Offset: 0, TargetURL: server.URL,
		Method: http.MethodPost, MaxAttempts: 5,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(testForwarderConfig(), store).Run(ctx) }()
	select {
	case <-firstAttempt:
	case <-time.After(2 * time.Second):
		t.Fatal("first delivery attempt did not start")
	}
	time.Sleep(30 * time.Millisecond)
	commits, _ := store.state()
	if len(commits) != 0 {
		t.Fatalf("committed %v while retry was only in memory", commits)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	commits, dlq := store.state()
	if len(commits) != 1 || commits[0] != 0 {
		t.Fatalf("commits = %v, want [0]", commits)
	}
	if len(dlq) != 1 || dlq[0] != "shutdown_pending_retry:pending" {
		t.Fatalf("DLQ entries = %v", dlq)
	}
}

func TestForwarderGracefulShutdownWaitsForInflightRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	store := newMemoryStore(&contract.Message{
		ID: "slow", Partition: 0, Offset: 0, TargetURL: server.URL,
		Method: http.MethodPost, MaxAttempts: 1,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewForwarder(testForwarderConfig(), store).Run(ctx) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err := <-done:
		t.Fatalf("Run() returned before in-flight request drained: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	commits, _ := store.state()
	if len(commits) == 0 || commits[0] != 0 {
		t.Fatalf("commits = %v, want offset 0", commits)
	}
}
