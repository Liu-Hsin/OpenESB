package queue

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWALRecoverAndTruncateCorruptTail(t *testing.T) {
	dir := t.TempDir()
	writer, err := newWALWriter(dir, 0, 1<<20, 2, time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	for offset := int64(0); offset < 2; offset++ {
		payload, err := json.Marshal(walEntry{Message: &messageEnvelope{ID: string(rune('a' + offset))}})
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.append(offset, payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, walFileName(0, 0))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("damaged")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	records, segments, next, err := recoverWAL(dir, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || next != 2 || len(segments) != 1 {
		t.Fatalf("recovered records=%d next=%d segments=%d", len(records), next, len(segments))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != segments[0].size {
		t.Fatalf("segment size=%d, recovered size=%d", info.Size(), segments[0].size)
	}
}

func TestWALSegmentRotationAndReclamation(t *testing.T) {
	dir := t.TempDir()
	writer, err := newWALWriter(dir, 2, 1, 1, time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	for offset := int64(0); offset < 2; offset++ {
		payload, err := json.Marshal(walEntry{Message: &messageEnvelope{ID: "message"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.append(offset, payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "wal-0002-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("got %d WAL segments, want 2", len(paths))
	}
	_, segments, _, err := recoverWAL(dir, 2, -1)
	if err != nil {
		t.Fatal(err)
	}
	if err := removeCommittedSegments(&segments, nil, 1); err != nil {
		t.Fatal(err)
	}
	remaining, err := filepath.Glob(filepath.Join(dir, "wal-0002-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 {
		t.Fatalf("got %d WAL segments after reclamation, want 1", len(remaining))
	}
}

func TestRecoveryKeepsOnlyNewestMessagesWithinCapacity(t *testing.T) {
	dir := t.TempDir()
	writer, err := newWALWriter(dir, 1, 1<<20, 1, time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	for offset := int64(0); offset < 5; offset++ {
		payload, err := json.Marshal(walEntry{Message: &messageEnvelope{ID: "message"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.append(offset, payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}
	records, _, next, discarded, err := recoverWALLimited(dir, 1, -1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].offset != 3 || records[1].offset != 4 ||
		next != 5 || discarded != 3 {
		t.Fatalf("recovered offsets=%v next=%d discarded=%d", records, next, discarded)
	}
}
