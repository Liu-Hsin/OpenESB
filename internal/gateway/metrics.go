package gateway

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"

	"github.com/openesb/forwardmq/internal/queue"
	"github.com/openesb/forwardmq/pkg/contract"
)

var errQueueStatsUnavailable = errors.New("queue statistics unavailable")

type enqueueMetricKey struct {
	partition int32
	code      int
}

type ingressMetrics struct {
	mu       sync.Mutex
	enqueues map[enqueueMetricKey]uint64
}

func newIngressMetrics() *ingressMetrics {
	return &ingressMetrics{enqueues: make(map[enqueueMetricKey]uint64)}
}

func (m *ingressMetrics) recordEnqueue(partition int32, code int) {
	m.mu.Lock()
	m.enqueues[enqueueMetricKey{partition: partition, code: code}]++
	m.mu.Unlock()
}

func (m *ingressMetrics) writePrometheus(w io.Writer, store contract.QueueStore) error {
	provider, ok := store.(interface{ Stats() []queue.PartitionStats })
	if !ok {
		return errQueueStatsUnavailable
	}
	stats := provider.Stats()
	m.mu.Lock()
	keys := make([]enqueueMetricKey, 0, len(m.enqueues))
	counts := make(map[enqueueMetricKey]uint64, len(m.enqueues))
	for key, count := range m.enqueues {
		keys = append(keys, key)
		counts[key] = count
	}
	m.mu.Unlock()
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].partition == keys[j].partition {
			return keys[i].code < keys[j].code
		}
		return keys[i].partition < keys[j].partition
	})
	if _, err := fmt.Fprintf(w, "# TYPE %s counter\n", contract.MetricEnqueueTotal); err != nil {
		return err
	}
	for _, key := range keys {
		if _, err := fmt.Fprintf(w, "%s{partition=\"%d\",code=\"%d\"} %d\n",
			contract.MetricEnqueueTotal, key.partition, key.code, counts[key]); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintf(w, "# TYPE %s gauge\n", contract.MetricQueueDepth); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "# TYPE %s gauge\n", contract.MetricWALFsyncDuration); err != nil {
		return err
	}
	for _, stat := range stats {
		if _, err := fmt.Fprintf(w, "%s{partition=\"%d\"} %d\n",
			contract.MetricQueueDepth, stat.Partition, stat.Depth); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%s{partition=\"%d\"} %g\n",
			contract.MetricWALFsyncDuration, stat.Partition, stat.WALFsyncDurationSeconds); err != nil {
			return err
		}
	}
	return nil
}
