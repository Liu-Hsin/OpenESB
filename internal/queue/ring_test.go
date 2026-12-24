package queue

import (
	"testing"

	"github.com/openesb/forwardmq/pkg/contract"
)

func TestRingBufferPushPopAndWrap(t *testing.T) {
	r := NewRingBuffer(2, 0)
	if _, ok := r.Pop(); ok {
		t.Fatal("Pop on empty ring succeeded")
	}
	first := &contract.Message{Offset: 0}
	second := &contract.Message{Offset: 1}
	third := &contract.Message{Offset: 2}
	if !r.Push(first) || !r.Push(second) {
		t.Fatal("Push unexpectedly failed")
	}
	if r.Push(third) {
		t.Fatal("Push on full ring succeeded")
	}
	if got, ok := r.Pop(); !ok || got.Offset != first.Offset {
		t.Fatalf("Pop() = %v, %v; want first message", got, ok)
	}
	if !r.Push(third) {
		t.Fatal("Push after Pop failed")
	}
	got := r.RangeFrom(1, 2)
	if len(got) != 2 || got[0].Offset != second.Offset || got[1].Offset != third.Offset {
		t.Fatalf("RangeFrom() = %#v; want second and third messages", got)
	}
}

func TestRingBufferRemoveBefore(t *testing.T) {
	r := NewRingBuffer(3, 5)
	for i := int64(5); i < 8; i++ {
		if !r.Push(&contract.Message{Offset: i}) {
			t.Fatal("Push unexpectedly failed")
		}
	}
	r.RemoveBefore(7)
	got := r.RangeFrom(7, 3)
	if len(got) != 1 || got[0].Offset != 7 || r.Len() != 1 {
		t.Fatalf("after RemoveBefore, messages=%v depth=%d", got, r.Len())
	}
}
