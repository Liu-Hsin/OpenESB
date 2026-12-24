package queue

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

func BenchmarkQueueStoreEnqueue(b *testing.B) {
	for _, partitions := range []int{1, 16} {
		b.Run(fmt.Sprintf("partitions-%d", partitions), func(b *testing.B) {
			store, err := NewQueueStore(StoreConfig{
				Partitions:         partitions,
				DataDir:            b.TempDir(),
				QueueCapacity:      1000000,
				WALBatchSize:       128,
				WALFlushIntervalMS: 5,
			})
			if err != nil {
				b.Fatal(err)
			}
			defer func() {
				if err := store.(*QueueStore).Close(); err != nil {
					b.Error(err)
				}
			}()
			var workerID atomic.Uint64
			var latencyMu sync.Mutex
			latencies := make([]time.Duration, 0, b.N)
			b.SetParallelism(32)
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				host := fmt.Sprintf("target-%d.example.test", workerID.Add(1))
				msg := &contract.Message{TargetURL: "https://" + host + "/hook", Method: "POST"}
				local := make([]time.Duration, 0, b.N/512+1)
				for pb.Next() {
					start := time.Now()
					if _, err := store.Enqueue(context.Background(), msg); err != nil {
						b.Error(err)
						return
					}
					local = append(local, time.Since(start))
				}
				latencyMu.Lock()
				latencies = append(latencies, local...)
				latencyMu.Unlock()
			})
			b.StopTimer()
			if len(latencies) > 0 {
				sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
				p99 := latencies[(len(latencies)*99+99)/100-1]
				b.ReportMetric(float64(p99)/float64(time.Millisecond), "p99-ms")
			}
		})
	}
}
