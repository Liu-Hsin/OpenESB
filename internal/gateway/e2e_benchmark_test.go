package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openesb/forwardmq/internal/forwarder"
	"github.com/openesb/forwardmq/internal/queue"
	"github.com/openesb/forwardmq/pkg/contract"
)

func BenchmarkHTTPIngressToForwarder(b *testing.B) {
	oldLogger := gatewayLogger
	gatewayLogger = slog.New(slog.NewTextHandler(io.Discard, nil))
	defer func() { gatewayLogger = oldLogger }()

	var delivered atomic.Int64
	started := sync.Map{}
	var latencyMu sync.Mutex
	latencies := make([]time.Duration, 0, b.N)
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err == nil {
			if value, ok := started.Load(string(body)); ok {
				latencyMu.Lock()
				latencies = append(latencies, time.Since(value.(time.Time)))
				latencyMu.Unlock()
			}
		}
		delivered.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()

	baseStore, err := queue.NewQueueStore(queue.StoreConfig{
		Partitions: 16, DataDir: b.TempDir(), QueueCapacity: 100000,
		WALBatchSize: 128, WALFlushIntervalMS: 5,
	})
	if err != nil {
		b.Fatal(err)
	}
	store := &benchmarkQueueStore{QueueStore: baseStore.(*queue.QueueStore), targetURL: downstream.URL}
	ctx, cancel := context.WithCancel(context.Background())
	forward := forwarder.NewForwarder(forwarder.ForwarderConfig{
		Partitions: 16, Workers: 256, HostConcurrency: 256, HostQPS: 1000000,
		MaxAttempts: 1, StrictSSRF: false,
	}, store)
	forwardDone := make(chan error, 1)
	go func() { forwardDone <- forward.Run(ctx) }()
	forwardComplete := false
	defer func() {
		cancel()
		if !forwardComplete {
			<-forwardDone
		}
		if err := store.QueueStore.Close(); err != nil {
			b.Errorf("close queue store: %v", err)
		}
	}()

	const apiKey, secret = "bench-key", "bench-secret"
	handler := NewIngress(IngressConfig{
		APIKeys:   map[string]string{apiKey: secret},
		GlobalQPS: 1000000, TenantQPS: 1000000,
	}, store)
	upstream := httptest.NewServer(handler.Handler())
	defer upstream.Close()
	client := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, MaxConnsPerHost: 32,
		MaxIdleConns: 32, MaxIdleConnsPerHost: 32,
	}}
	requestTemplate := struct {
		TargetURL   string `json:"target_url"`
		Method      string `json:"method"`
		Body        string `json:"body"`
		MaxAttempts int    `json:"max_attempts"`
	}{
		TargetURL: "https://example.com/hook", Method: http.MethodPost, MaxAttempts: 1,
	}
	b.ResetTimer()
	start := time.Now()
	for i := 0; i < b.N; i++ {
		token := strconv.Itoa(i)
		started.Store(token, time.Now())
		requestData := requestTemplate
		requestData.Body = base64.StdEncoding.EncodeToString([]byte(token))
		body, err := json.Marshal(requestData)
		if err != nil {
			b.Fatal(err)
		}
		timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(timestamp + "." + string(body)))
		request, err := http.NewRequest(http.MethodPost, upstream.URL+"/v1/messages", bytes.NewReader(body))
		if err != nil {
			b.Fatal(err)
		}
		request.Header.Set("X-API-Key", apiKey)
		request.Header.Set("X-Timestamp", timestamp)
		request.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			b.Fatal(err)
		}
		responseBody, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			b.Fatal(readErr)
		}
		if response.StatusCode != http.StatusAccepted {
			b.Fatalf("ingress status=%d body=%s", response.StatusCode, responseBody)
		}
	}

	elapsed := time.Since(start)
	b.StopTimer()

	deadline := time.Now().Add(10 * time.Second)
	for delivered.Load() < int64(b.N) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if delivered.Load() != int64(b.N) {
		b.Fatalf("delivered %d of %d messages", delivered.Load(), b.N)
	}
	if len(latencies) > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		p99 := latencies[(len(latencies)*99+99)/100-1]
		b.ReportMetric(float64(p99)/float64(time.Millisecond), "e2e-p99-ms")
	}
	b.ReportMetric(float64(b.N)/elapsed.Seconds(), "accepted-msg/s")
	b.ReportMetric(float64(delivered.Load()), "delivered")
	cancel()
	err = <-forwardDone
	forwardComplete = true
	if err != nil {
		b.Fatal(fmt.Errorf("stop forwarder: %w", err))
	}
}

type benchmarkQueueStore struct {
	*queue.QueueStore
	targetURL string
}

func (s *benchmarkQueueStore) Enqueue(ctx context.Context, msg *contract.Message) (int64, error) {
	copy := *msg
	copy.TargetURL = s.targetURL
	return s.QueueStore.Enqueue(ctx, &copy)
}
