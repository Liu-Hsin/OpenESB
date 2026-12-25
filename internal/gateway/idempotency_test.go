package gateway

import (
	"context"
	"testing"
	"time"
)

func TestIdempotencyDuplicateTTLAndLRU(t *testing.T) {
	table := newIdempotencyTable(1, 15*time.Millisecond)
	first, owner, err := table.reserve(context.Background(), "first")
	if err != nil || !owner {
		t.Fatalf("first reservation owner=%v err=%v", owner, err)
	}
	table.complete(first, 9, 2, "message")
	cached, owner, err := table.reserve(context.Background(), "first")
	if err != nil || owner || cached.offset != 9 || cached.partition != 2 || cached.messageID != "message" {
		t.Fatalf("cached reservation=%#v owner=%v err=%v", cached, owner, err)
	}
	time.Sleep(25 * time.Millisecond)
	expired, owner, err := table.reserve(context.Background(), "first")
	if err != nil || !owner || expired == first {
		t.Fatalf("expired key owner=%v err=%v", owner, err)
	}
	table.rollback(expired)
	next, owner, err := table.reserve(context.Background(), "next")
	if err != nil || !owner || next.key != "next" {
		t.Fatalf("LRU reservation=%#v owner=%v err=%v", next, owner, err)
	}
	table.rollback(next)
}

func TestIdempotencyConcurrentReservationOnlyOneOwner(t *testing.T) {
	table := newIdempotencyTable(4, time.Hour)
	owner, ownsKey, err := table.reserve(context.Background(), "same")
	if err != nil || !ownsKey {
		t.Fatalf("initial reservation owner=%v err=%v", ownsKey, err)
	}
	result := make(chan bool, 1)
	go func() {
		entry, isOwner, err := table.reserve(context.Background(), "same")
		if err == nil && !isOwner {
			result <- entry.offset == 4
			return
		}
		result <- false
	}()
	table.complete(owner, 4, 1, "id")
	if ok := <-result; !ok {
		t.Fatal("concurrent duplicate did not receive the completed reservation")
	}
}

func TestIdempotencyEvictsLeastRecentlyUsed(t *testing.T) {
	table := newIdempotencyTable(2, time.Hour)
	for _, key := range []string{"old", "new"} {
		entry, owner, err := table.reserve(context.Background(), key)
		if err != nil || !owner {
			t.Fatalf("reserve %q owner=%v err=%v", key, owner, err)
		}
		table.complete(entry, 1, 0, key)
	}
	evictor, owner, err := table.reserve(context.Background(), "third")
	if err != nil || !owner {
		t.Fatalf("reserve third owner=%v err=%v", owner, err)
	}
	table.complete(evictor, 2, 0, "third")
	_, owner, err = table.reserve(context.Background(), "new")
	if err != nil || owner {
		t.Fatalf("recent key was evicted owner=%v err=%v", owner, err)
	}
	_, owner, err = table.reserve(context.Background(), "old")
	if err != nil || !owner {
		t.Fatalf("least-recent key was not evicted owner=%v err=%v", owner, err)
	}
}
