package queue

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func recoverWAL(dir string, partition int32, committed int64) ([]walRecord, []walSegment, int64, error) {
	pattern := filepath.Join(dir, fmt.Sprintf("wal-%04d-*.log", partition))
	paths, err := filepath.Glob(pattern)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("list WAL segments: %w", err)
	}
	segments := make([]walSegment, 0, len(paths))
	for _, path := range paths {
		start, err := parseWALStart(path, partition)
		if err != nil {
			return nil, nil, 0, err
		}
		segments = append(segments, walSegment{path: path, start: start})
	}
	sort.Slice(segments, func(i, j int) bool { return segments[i].start < segments[j].start })

	nextOffset := committed + 1
	records := make([]walRecord, 0)
	var previousEnd int64 = -1
	for index := range segments {
		segment := &segments[index]
		if index == 0 && segment.start > nextOffset {
			return nil, nil, 0, fmt.Errorf("WAL starts at offset %d but checkpoint requires %d", segment.start, nextOffset)
		}
		if index > 0 && segment.start > previousEnd+1 && segment.start > committed+1 {
			return nil, nil, 0, fmt.Errorf("WAL gap before offset %d", segment.start)
		}
		if index > 0 && segment.start <= previousEnd {
			return nil, nil, 0, fmt.Errorf("overlapping WAL segment at offset %d", segment.start)
		}
		segmentRecords, size, end, err := readWALSegment(segment.path, segment.start, committed)
		if err != nil {
			return nil, nil, 0, err
		}
		segment.size = size
		segment.end = end
		records = append(records, segmentRecords...)
		if end >= 0 {
			previousEnd = end
			if end+1 > nextOffset {
				nextOffset = end + 1
			}
		} else if index == 0 {
			previousEnd = segment.start - 1
		}
	}
	return records, segments, nextOffset, nil
}

func readWALSegment(path string, start, committed int64) ([]walRecord, int64, int64, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("open WAL segment %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, 0, fmt.Errorf("stat WAL segment %s: %w", path, err)
	}

	var (
		position int64
		offset   = start
		records  []walRecord
	)
	for position < info.Size() {
		frameStart := position
		header := make([]byte, walHeaderLen)
		if _, err := io.ReadFull(f, header); err != nil {
			return truncateDamagedTail(f, path, frameStart, records, offset, err)
		}
		if string(header[:4]) != walMagic {
			return truncateDamagedTail(f, path, frameStart, records, offset, errors.New("invalid magic"))
		}
		length := binary.BigEndian.Uint32(header[4:8])
		if length > maxWALRecord {
			return truncateDamagedTail(f, path, frameStart, records, offset, errors.New("record length exceeds limit"))
		}
		payload := make([]byte, int(length))
		if _, err := io.ReadFull(f, payload); err != nil {
			return truncateDamagedTail(f, path, frameStart, records, offset, err)
		}
		crcInput := make([]byte, 8+len(payload))
		copy(crcInput[:8], header[12:20])
		copy(crcInput[8:], payload)
		if crc32.ChecksumIEEE(crcInput) != binary.BigEndian.Uint32(header[8:12]) {
			return truncateDamagedTail(f, path, frameStart, records, offset, errors.New("CRC mismatch"))
		}
		entry, err := decodeWALEntry(payload)
		if err != nil {
			return truncateDamagedTail(f, path, frameStart, records, offset, err)
		}
		if offset > committed {
			records = append(records, walRecord{offset: offset, payload: payload, entry: entry})
		}
		position += int64(walHeaderLen) + int64(length)
		offset++
	}
	return records, position, offset - 1, nil
}

func truncateDamagedTail(f *os.File, path string, position int64, records []walRecord, offset int64, cause error) ([]walRecord, int64, int64, error) {
	if err := f.Truncate(position); err != nil {
		return nil, 0, 0, fmt.Errorf("truncate damaged WAL segment %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		return nil, 0, 0, fmt.Errorf("sync truncated WAL segment %s: %w", path, err)
	}
	slog.Warn("WAL recovery truncated damaged tail", "ts", time.Now().UnixMilli(), "trace_id", "", "path", path, "offset", offset, "error", cause)
	return records, position, offset - 1, nil
}

func parseWALStart(path string, partition int32) (int64, error) {
	name := filepath.Base(path)
	prefix := fmt.Sprintf("wal-%04d-", partition)
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".log") {
		return 0, fmt.Errorf("invalid WAL segment name %s", name)
	}
	value := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".log")
	start, err := strconv.ParseInt(value, 10, 64)
	if err != nil || start < 0 {
		return 0, fmt.Errorf("invalid WAL segment offset in %s", name)
	}
	return start, nil
}
