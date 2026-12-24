package contract

const (
	MetricEnqueueTotal       = "fmq_enqueue_total"
	MetricQueueDepth         = "fmq_queue_depth"
	MetricWALFsyncDuration   = "fmq_wal_fsync_duration_seconds"
	MetricForwardTotal       = "fmq_forward_total"
	MetricForwardDuration    = "fmq_forward_duration_seconds"
	MetricRetryTotal         = "fmq_retry_total"
	MetricDLQTotal           = "fmq_dlq_total"
)
