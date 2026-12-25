package forwarder

import "time"

type ForwarderConfig struct {
	Workers               int
	Partitions            int
	FetchBatch            int
	FetchIntervalMS       int
	MaxFetchIntervalMS    int
	PartitionInflight     int
	RetryQueueCapacity    int
	HostConcurrency       int
	HostQPS               int
	StrictSSRF            bool
	MaxAttempts           int32
	ConnectTimeout        time.Duration
	ResponseHeaderTimeout time.Duration
	TotalTimeout          time.Duration
	MaxResponseBytes      int64
	BaseDelay             time.Duration
	MaxDelay              time.Duration
	CircuitWindow         time.Duration
	CircuitErrorRate      float64
	CircuitMinSamples     int
	CircuitCooldown       time.Duration
	ShutdownTimeout       time.Duration
}

func (c ForwarderConfig) withDefaults() ForwarderConfig {
	if c.Workers <= 0 {
		c.Workers = 256
	}
	if c.Partitions <= 0 {
		c.Partitions = 16
	}
	if c.FetchBatch <= 0 {
		c.FetchBatch = 100
	}
	if c.FetchIntervalMS <= 0 {
		c.FetchIntervalMS = 10
	}
	if c.MaxFetchIntervalMS <= 0 {
		c.MaxFetchIntervalMS = 50
	}
	if c.MaxFetchIntervalMS < c.FetchIntervalMS {
		c.MaxFetchIntervalMS = c.FetchIntervalMS
	}
	if c.PartitionInflight <= 0 {
		c.PartitionInflight = 512
	}
	if c.RetryQueueCapacity <= 0 {
		c.RetryQueueCapacity = c.Partitions * c.PartitionInflight
	}
	if c.HostConcurrency <= 0 {
		c.HostConcurrency = 32
	}
	if c.HostQPS <= 0 {
		c.HostQPS = 100
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 5
	}
	if c.ConnectTimeout <= 0 {
		c.ConnectTimeout = 3 * time.Second
	}
	if c.ResponseHeaderTimeout <= 0 {
		c.ResponseHeaderTimeout = 5 * time.Second
	}
	if c.TotalTimeout <= 0 {
		c.TotalTimeout = 10 * time.Second
	}
	if c.MaxResponseBytes <= 0 {
		c.MaxResponseBytes = 1 << 20
	}
	if c.BaseDelay <= 0 {
		c.BaseDelay = time.Second
	}
	if c.MaxDelay <= 0 {
		c.MaxDelay = 60 * time.Second
	}
	if c.MaxDelay < c.BaseDelay {
		c.MaxDelay = c.BaseDelay
	}
	if c.CircuitWindow <= 0 {
		c.CircuitWindow = 10 * time.Second
	}
	if c.CircuitErrorRate <= 0 || c.CircuitErrorRate > 1 {
		c.CircuitErrorRate = 0.5
	}
	if c.CircuitMinSamples <= 0 {
		c.CircuitMinSamples = 10
	}
	if c.CircuitCooldown <= 0 {
		c.CircuitCooldown = 30 * time.Second
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = 30 * time.Second
	}
	return c
}
