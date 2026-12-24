package queue

import (
	"errors"
	"path/filepath"
)

type StoreConfig struct {
	Partitions         int
	DataDir            string
	QueueCapacity      int
	WALSegmentBytes    int64
	WALBatchSize       int
	WALFlushIntervalMS int
}

func (c StoreConfig) withDefaults() (StoreConfig, error) {
	if c.Partitions == 0 {
		c.Partitions = 16
	}
	if c.DataDir == "" {
		c.DataDir = filepath.Join(".", "data", "wal")
	}
	if c.QueueCapacity == 0 {
		c.QueueCapacity = 100000
	}
	if c.WALSegmentBytes == 0 {
		c.WALSegmentBytes = 64 << 20
	}
	if c.WALBatchSize == 0 {
		c.WALBatchSize = 128
	}
	if c.WALFlushIntervalMS == 0 {
		c.WALFlushIntervalMS = 5
	}
	if c.Partitions < 1 || c.QueueCapacity < 1 || c.WALSegmentBytes < 1 ||
		c.WALBatchSize < 1 || c.WALFlushIntervalMS < 1 {
		return StoreConfig{}, errors.New("queue configuration values must be positive")
	}
	return c, nil
}
