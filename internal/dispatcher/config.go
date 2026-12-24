package dispatcher

import "time"

type Config struct {
	FetchBatch        int
	FetchInterval     time.Duration
	MaxFetchInterval  time.Duration
	PartitionInflight int
}

func (c Config) withDefaults() Config {
	if c.FetchBatch <= 0 {
		c.FetchBatch = 100
	}
	if c.FetchInterval <= 0 {
		c.FetchInterval = 10 * time.Millisecond
	}
	if c.MaxFetchInterval <= 0 {
		c.MaxFetchInterval = 50 * time.Millisecond
	}
	if c.MaxFetchInterval < c.FetchInterval {
		c.MaxFetchInterval = c.FetchInterval
	}
	if c.PartitionInflight <= 0 {
		c.PartitionInflight = 512
	}
	return c
}
