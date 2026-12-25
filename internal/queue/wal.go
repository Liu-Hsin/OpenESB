package queue

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	walMagic     = "FMQ1"
	walHeaderLen = 20
	maxWALRecord = 16 << 20
)

type walEntry struct {
	Message         *messageEnvelope `json:"message"`
	Reason          string           `json:"reason,omitempty"`
	SourcePartition int32            `json:"source_partition,omitempty"`
}

type messageEnvelope struct {
	ID             string            `json:"id"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	Partition      int32             `json:"partition"`
	Offset         int64             `json:"offset"`
	TargetURL      string            `json:"target_url"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           []byte            `json:"body,omitempty"`
	CreatedAt      int64             `json:"created_at"`
	Attempt        int32             `json:"attempt"`
	NextRetryAt    int64             `json:"next_retry_at"`
	MaxAttempts    int32             `json:"max_attempts"`
}

type walRecord struct {
	offset  int64
	payload []byte
	entry   walEntry
}

type walSegment struct {
	path  string
	start int64
	end   int64
	size  int64
}

type writeRequest struct {
	offset  int64
	payload []byte
	done    chan error
}

type reclaimRequest struct {
	committed int64
	done      chan error
}

type walWriter struct {
	dir       string
	partition int32
	segmentMB int64
	batchSize int
	flush     time.Duration
	pending   chan writeRequest
	reclaim   chan reclaimRequest
	stop      chan struct{}
	done      chan struct{}
	errMu     sync.RWMutex
	failure   error
	closeErr  error
	closeOnce sync.Once
	lastFsync atomic.Uint64
}

func newWALWriter(dir string, partition int32, segmentBytes int64, batchSize int, flush time.Duration, segments []walSegment) (*walWriter, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create WAL directory: %w", err)
	}
	var current *os.File
	var currentSegment *walSegment
	if len(segments) > 0 {
		last := segments[len(segments)-1]
		f, err := os.OpenFile(last.path, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return nil, fmt.Errorf("open current WAL segment: %w", err)
		}
		current = f
		currentSegment = &last
	}
	w := &walWriter{
		dir:       dir,
		partition: partition,
		segmentMB: segmentBytes,
		batchSize: batchSize,
		flush:     flush,
		pending:   make(chan writeRequest, batchSize*2),
		reclaim:   make(chan reclaimRequest),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	go w.run(segments, current, currentSegment)
	return w, nil
}

func (w *walWriter) append(offset int64, payload []byte) error {
	done := w.submit(offset, payload)
	return <-done
}

func (w *walWriter) submit(offset int64, payload []byte) <-chan error {
	req := writeRequest{offset: offset, payload: payload, done: make(chan error, 1)}
	w.pending <- req
	return req.done
}

func (w *walWriter) removeCommitted(committed int64) error {
	req := reclaimRequest{committed: committed, done: make(chan error, 1)}
	select {
	case w.reclaim <- req:
	case <-w.done:
		return errors.New("WAL writer is closed")
	}
	return <-req.done
}

func (w *walWriter) close() error {
	w.closeOnce.Do(func() { close(w.stop) })
	<-w.done
	return w.closeErr
}

func (w *walWriter) failed() bool {
	w.errMu.RLock()
	defer w.errMu.RUnlock()
	return w.failure != nil
}

func (w *walWriter) fsyncDurationSeconds() float64 {
	return float64(w.lastFsync.Load()) / float64(time.Second)
}

func (w *walWriter) run(segments []walSegment, current *os.File, currentSegment *walSegment) {
	defer close(w.done)
	defer func() {
		if current != nil {
			if err := current.Sync(); err != nil && w.closeErr == nil {
				w.closeErr = err
			}
			if err := current.Close(); err != nil && w.closeErr == nil {
				w.closeErr = err
			}
		}
	}()

	known := append([]walSegment(nil), segments...)
	poisoned := error(nil)
	for {
		select {
		case <-w.stop:
			return
		case req := <-w.pending:
			batch := []writeRequest{req}
			timer := time.NewTimer(w.flush)
		collect:
			for len(batch) < w.batchSize {
				select {
				case next := <-w.pending:
					batch = append(batch, next)
				case reclaim := <-w.reclaim:
					reclaim.done <- removeCommittedSegments(&known, currentSegment, reclaim.committed)
				case <-timer.C:
					break collect
				case <-w.stop:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					break collect
				}
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			if poisoned == nil {
				var err error
				current, currentSegment, known, err = w.writeBatch(batch, current, currentSegment, known)
				poisoned = err
				if err != nil {
					w.errMu.Lock()
					w.failure = err
					w.errMu.Unlock()
				}
			}
			for _, item := range batch {
				item.done <- poisoned
			}
		case reclaim := <-w.reclaim:
			reclaim.done <- removeCommittedSegments(&known, currentSegment, reclaim.committed)
		}
	}
}

func (w *walWriter) writeBatch(batch []writeRequest, current *os.File, currentSegment *walSegment, known []walSegment) (*os.File, *walSegment, []walSegment, error) {
	opened := make(map[*os.File]struct{})
	defer func() {
		for f := range opened {
			if f != current {
				_ = f.Close()
			}
		}
	}()

	for _, req := range batch {
		frame, err := encodeWALRecord(req.payload)
		if err != nil {
			return current, currentSegment, known, err
		}
		if currentSegment == nil || (currentSegment.size > 0 && currentSegment.size+int64(len(frame)) > w.segmentMB) {
			if current != nil {
				opened[current] = struct{}{}
			}
			seg := walSegment{
				path:  filepath.Join(w.dir, walFileName(w.partition, req.offset)),
				start: req.offset,
				end:   req.offset - 1,
			}
			f, err := os.OpenFile(seg.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return current, currentSegment, known, err
			}
			current = f
			currentSegment = &seg
			opened[current] = struct{}{}
			known = append(known, seg)
		}
		if _, err := current.Write(frame); err != nil {
			return current, currentSegment, known, err
		}
		currentSegment.size += int64(len(frame))
		currentSegment.end = req.offset
		known[len(known)-1] = *currentSegment
	}

	synced := make(map[*os.File]struct{})
	fsyncStarted := time.Now()
	for f := range opened {
		if err := f.Sync(); err != nil {
			w.lastFsync.Store(uint64(time.Since(fsyncStarted)))
			return current, currentSegment, known, err
		}
		synced[f] = struct{}{}
	}
	if current != nil {
		if _, ok := synced[current]; !ok {
			if err := current.Sync(); err != nil {
				w.lastFsync.Store(uint64(time.Since(fsyncStarted)))
				return current, currentSegment, known, err
			}
		}
	}
	w.lastFsync.Store(uint64(time.Since(fsyncStarted)))

	for f := range opened {
		if f != current {
			if err := f.Close(); err != nil {
				return current, currentSegment, known, err
			}
			delete(opened, f)
		}
	}
	return current, currentSegment, known, nil
}

func encodeWALRecord(payload []byte) ([]byte, error) {
	if len(payload) > maxWALRecord {
		return nil, fmt.Errorf("WAL record exceeds %d bytes", maxWALRecord)
	}
	frame := make([]byte, walHeaderLen+len(payload))
	copy(frame[:4], walMagic)
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(payload)))
	binary.BigEndian.PutUint64(frame[12:20], uint64(time.Now().UnixMilli()))
	copy(frame[20:], payload)
	crcInput := make([]byte, 8+len(payload))
	copy(crcInput[:8], frame[12:20])
	copy(crcInput[8:], payload)
	binary.BigEndian.PutUint32(frame[8:12], crc32.ChecksumIEEE(crcInput))
	return frame, nil
}

func decodeWALEntry(payload []byte) (walEntry, error) {
	var entry walEntry
	if err := json.Unmarshal(payload, &entry); err != nil {
		return walEntry{}, err
	}
	if entry.Message == nil {
		return walEntry{}, errors.New("WAL record has no message")
	}
	return entry, nil
}

func walFileName(partition int32, start int64) string {
	return fmt.Sprintf("wal-%04d-%020d.log", partition, start)
}

func removeCommittedSegments(segments *[]walSegment, current *walSegment, committed int64) error {
	kept := (*segments)[:0]
	var firstErr error
	for _, segment := range *segments {
		if current != nil && segment.path == current.path {
			kept = append(kept, segment)
			continue
		}
		if segment.end < committed {
			if err := os.Remove(segment.path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
				firstErr = fmt.Errorf("remove committed WAL segment %s: %w", segment.path, err)
				kept = append(kept, segment)
			}
			continue
		}
		kept = append(kept, segment)
	}
	*segments = kept
	return firstErr
}
