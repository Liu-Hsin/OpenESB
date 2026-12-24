package dispatcher

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

type commitStore struct {
	mu       sync.Mutex
	commits  []int64
	failures int
}

func (s *commitStore) Enqueue(context.Context, *contract.Message) (int64, error) {
	return 0, nil
}

func (s *commitStore) Fetch(context.Context, int32, int64, int) ([]*contract.Message, error) {
	return nil, nil
}

func (s *commitStore) Commit(_ context.Context, _ int32, offset int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures > 0 {
		s.failures--
		return errors.New("temporary commit failure")
	}
	s.commits = append(s.commits, offset)
	return nil
}

func (s *commitStore) PutDLQ(context.Context, *contract.Message, string) error {
	return nil
}

func (s *commitStore) committed() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.commits...)
}

func TestOrderedCommitterCommitsSequentially(t *testing.T) {
	store := &commitStore{}
	committer := NewOrderedCommitter(store, 0)
	for i := int64(4); i < 7; i++ {
		if !committer.Track(i) {
			t.Fatalf("Track(%d) failed", i)
		}
	}
	if err := committer.Done(context.Background(), 4, true); err != nil {
		t.Fatal(err)
	}
	if err := committer.Done(context.Background(), 5, true); err != nil {
		t.Fatal(err)
	}
	if err := committer.Done(context.Background(), 6, true); err != nil {
		t.Fatal(err)
	}
	got := store.committed()
	if len(got) != 3 || got[0] != 4 || got[1] != 5 || got[2] != 6 {
		t.Fatalf("committed %v, want [4 5 6]", got)
	}
}

func TestOrderedCommitterDoesNotSkipIncompleteOffset(t *testing.T) {
	store := &commitStore{}
	committer := NewOrderedCommitter(store, 0)
	committer.Track(10)
	committer.Track(11)
	if err := committer.Done(context.Background(), 11, true); err != nil {
		t.Fatal(err)
	}
	if got := store.committed(); len(got) != 0 {
		t.Fatalf("committed %v before offset 10 completed", got)
	}
	if err := committer.Done(context.Background(), 10, true); err != nil {
		t.Fatal(err)
	}
	got := store.committed()
	if len(got) != 2 || got[0] != 10 || got[1] != 11 {
		t.Fatalf("committed %v, want [10 11]", got)
	}
}

func TestOrderedCommitterRepeatedOffsetIsIdempotent(t *testing.T) {
	store := &commitStore{}
	committer := NewOrderedCommitter(store, 0)
	committer.Track(2)
	if committer.Track(2) {
		t.Fatal("duplicate Track succeeded")
	}
	if err := committer.Done(context.Background(), 2, true); err != nil {
		t.Fatal(err)
	}
	if err := committer.Done(context.Background(), 2, true); err != nil {
		t.Fatal(err)
	}
	if got := store.committed(); len(got) != 1 || got[0] != 2 {
		t.Fatalf("committed %v, want [2]", got)
	}
}

func TestOrderedCommitterRetriesFailedCommit(t *testing.T) {
	store := &commitStore{failures: 2}
	committer := NewOrderedCommitter(store, 0)
	committer.Track(0)
	done := make(chan error, 1)
	go func() { done <- committer.Done(context.Background(), 0, true) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("commit was not retried")
	}
	if got := store.committed(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("committed %v, want [0]", got)
	}
}
