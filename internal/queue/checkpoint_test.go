package queue

import "testing"

func TestCheckpointRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := writeCheckpoint(dir, 3, 10); err != nil {
		t.Fatal(err)
	}
	got, err := readCheckpoint(dir, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10 {
		t.Fatalf("committed offset=%d, want 10", got)
	}
}

func TestCheckpointAtomicReplace(t *testing.T) {
	dir := t.TempDir()
	if err := writeCheckpoint(dir, 1, 4); err != nil {
		t.Fatal(err)
	}
	if err := writeCheckpoint(dir, 1, 8); err != nil {
		t.Fatal(err)
	}
	got, err := readCheckpoint(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 8 {
		t.Fatalf("checkpoint=%d, want 8", got)
	}
}
