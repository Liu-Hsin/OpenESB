package syncproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

// perfConfigRepo is a thread-safe in-memory ConfigRepo returning fixed
// system/service rows and counting repository calls.
type perfConfigRepo struct {
	system          esb.System
	service         esb.Service
	getSystemCalls  atomic.Int64
	getServiceCalls atomic.Int64
}

func (r *perfConfigRepo) GetSystemByCode(ctx context.Context, code string) (*esb.System, error) {
	r.getSystemCalls.Add(1)
	if code != r.system.SystemCode {
		return nil, esb.ErrNotFound
	}
	sys := r.system
	return &sys, nil
}

func (r *perfConfigRepo) GetService(ctx context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	r.getServiceCalls.Add(1)
	if systemID != r.service.SystemID || serviceID != r.service.ServiceID {
		return nil, esb.ErrNotFound
	}
	svc := r.service
	return &svc, nil
}

func (r *perfConfigRepo) GetServiceByID(ctx context.Context, id int64) (*esb.Service, error) {
	if id != r.service.ID {
		return nil, esb.ErrNotFound
	}
	svc := r.service
	return &svc, nil
}
func (r *perfConfigRepo) ListSystems(ctx context.Context) ([]esb.System, error) {
	return []esb.System{r.system}, nil
}
func (r *perfConfigRepo) CreateSystem(ctx context.Context, s *esb.System) error { return nil }
func (r *perfConfigRepo) UpdateSystem(ctx context.Context, s *esb.System) error { return nil }
func (r *perfConfigRepo) DeleteSystem(ctx context.Context, id int64) error      { return nil }
func (r *perfConfigRepo) ListServices(ctx context.Context, systemID int64) ([]esb.Service, error) {
	return []esb.Service{r.service}, nil
}
func (r *perfConfigRepo) CreateService(ctx context.Context, s *esb.Service) error { return nil }
func (r *perfConfigRepo) UpdateService(ctx context.Context, s *esb.Service) error { return nil }
func (r *perfConfigRepo) DeleteService(ctx context.Context, id int64) error       { return nil }

// perfAuditRepo is an in-memory AuditRepo stub counting every insert.
type perfAuditRepo struct {
	mu     sync.Mutex
	logs   []esb.CallLog
	insert atomic.Int64
}

func (r *perfAuditRepo) Insert(ctx context.Context, call *esb.CallLog) (int64, error) {
	r.insert.Add(1)
	r.mu.Lock()
	r.logs = append(r.logs, *call)
	id := int64(len(r.logs))
	r.mu.Unlock()
	return id, nil
}
func (r *perfAuditRepo) GetByID(ctx context.Context, id int64) (*esb.CallLog, error) {
	return nil, esb.ErrNotFound
}
func (r *perfAuditRepo) ExistsSuccessfulRequest(ctx context.Context, requestID string) (bool, error) {
	return false, nil
}
func (r *perfAuditRepo) Query(ctx context.Context, q esb.LogQuery) ([]esb.CallLog, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]esb.CallLog, len(r.logs))
	copy(out, r.logs)
	return out, int64(len(out)), nil
}

type perfSummary struct {
	Label       string  `json:"label"`
	Workers     int     `json:"workers"`
	Requests    int     `json:"requests"`
	QPS         float64 `json:"qps"`
	MeanMS      float64 `json:"mean_ms"`
	P50MS       float64 `json:"p50_ms"`
	P95MS       float64 `json:"p95_ms"`
	P99MS       float64 `json:"p99_ms"`
	MaxMS       float64 `json:"max_ms"`
	Errors      int64   `json:"errors"`
	AuditInsert int64   `json:"audit_inserts"`
}

func summarizePerf(label string, workers int, durations []time.Duration, wall time.Duration, errs int64, audits int64) perfSummary {
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	pct := func(p float64) float64 {
		if len(durations) == 0 {
			return 0
		}
		idx := int(math.Ceil(p/100*float64(len(durations)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(durations) {
			idx = len(durations) - 1
		}
		return float64(durations[idx].Nanoseconds()) / 1e6
	}
	var sum time.Duration
	for _, d := range durations {
		sum += d
	}
	mean := float64(0)
	if len(durations) > 0 {
		mean = float64(sum.Nanoseconds()) / 1e6 / float64(len(durations))
	}
	qps := float64(len(durations)) / wall.Seconds()
	maxMS := float64(0)
	if len(durations) > 0 {
		maxMS = float64(durations[len(durations)-1].Nanoseconds()) / 1e6
	}
	return perfSummary{
		Label: label, Workers: workers, Requests: len(durations), QPS: qps,
		MeanMS: mean, P50MS: pct(50), P95MS: pct(95), P99MS: pct(99), MaxMS: maxMS,
		Errors: errs, AuditInsert: audits,
	}
}

// runWorkerLoadTimed runs total requests across exactly workers concurrent
// workers synchronized on a start barrier. Latencies are recorded without locks.
func runWorkerLoadTimed(wallNS *atomic.Int64, workers, total int, fn func(workerID, seq int) error) ([]time.Duration, int64) {
	latencies := make([][]time.Duration, workers)
	for w := 0; w < workers; w++ {
		n := (total - w + workers - 1) / workers
		if n < 0 {
			n = 0
		}
		latencies[w] = make([]time.Duration, 0, n)
	}
	ready := sync.WaitGroup{}
	ready.Add(workers)
	gate := make(chan struct{})
	var errCount atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(workerID int) {
			defer wg.Done()
			ready.Done()
			<-gate
			out := latencies[workerID]
			for seq := workerID; seq < total; seq += workers {
				t0 := time.Now()
				if err := fn(workerID, seq); err != nil {
					errCount.Add(1)
				}
				out = append(out, time.Since(t0))
			}
			latencies[workerID] = out
		}(w)
	}
	ready.Wait()
	start := time.Now()
	close(gate)
	wg.Wait()
	wallNS.Store(int64(time.Since(start)))
	all := make([]time.Duration, 0, total)
	for _, part := range latencies {
		all = append(all, part...)
	}
	return all, errCount.Load()
}

func runLoadMeasured(label string, workers, total int, fn func(workerID, seq int) error) perfSummary {
	var wallNS atomic.Int64
	latencies, errs := runWorkerLoadTimed(&wallNS, workers, total, fn)
	return summarizePerf(label, workers, latencies, time.Duration(wallNS.Load()), errs, 0)
}

type perfHarness struct {
	mockB     *httptest.Server
	proxySrv  *httptest.Server
	handler   *Handler
	cfgRepo   *perfConfigRepo
	auditRepo *perfAuditRepo
	direct    *http.Client
	viaProxy  *http.Client
	payload   []byte
	errMu     sync.Mutex
	errSample map[string]int64
}

func newPerfHarness(tb testing.TB) *perfHarness {
	tb.Helper()
	mockB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"upstream":"ok","code":0}`))
	}))
	tb.Cleanup(mockB.Close)

	cfgRepo := &perfConfigRepo{
		system: esb.System{ID: 1, SystemCode: "BENCHSYS", Enabled: true},
		service: esb.Service{
			ID: 1, SystemID: 1, ServiceID: "BENCHSVC",
			TargetURL: mockB.URL + "/api/v1/echo", HTTPMethod: "POST",
			TimeoutMS: 5000, Enabled: true, AllowPrivateTarget: true,
		},
	}
	auditRepo := &perfAuditRepo{logs: make([]esb.CallLog, 0, 4096)}
	handler := NewHandler(HandlerConfig{
		StrictSSRF: false,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, cfgRepo, auditRepo)
	proxySrv := httptest.NewServer(handler)
	tb.Cleanup(proxySrv.Close)

	newClient := func() *http.Client {
		return &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        2048,
				MaxIdleConnsPerHost: 1024,
				IdleConnTimeout:     90 * time.Second,
			},
			Timeout: 15 * time.Second,
		}
	}
	return &perfHarness{
		mockB: mockB, proxySrv: proxySrv, handler: handler,
		cfgRepo: cfgRepo, auditRepo: auditRepo,
		direct: newClient(), viaProxy: newClient(),
		payload:   []byte(`{"order_id":"A12345","amount":128.50,"currency":"CNY","item":"part-01"}`),
		errSample: make(map[string]int64),
	}
}

func (h *perfHarness) recordErr(err error) {
	if err == nil {
		return
	}
	msg := err.Error()
	// Normalize ports to keep sample buckets compact.
	if idx := bytes.LastIndex([]byte(msg), []byte(":")); idx > 0 && len(msg)-idx < 10 {
		msg = msg[:idx] + ":*"
	}
	if len(msg) > 180 {
		msg = msg[:180]
	}
	h.errMu.Lock()
	h.errSample[msg]++
	h.errMu.Unlock()
}

func (h *perfHarness) doDirect(seq int) error {
	req, _ := http.NewRequest(http.MethodPost, h.mockB.URL+"/api/v1/echo", bytes.NewReader(h.payload))
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.direct.Do(req)
	if err != nil {
		h.recordErr(err)
		return err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("direct status %d", resp.StatusCode)
		h.recordErr(err)
		return err
	}
	return err
}

func (h *perfHarness) doProxyHTTP(seq int) error {
	req, _ := http.NewRequest(http.MethodPost, h.proxySrv.URL+"/Esb/Service/BENCHSYS", bytes.NewReader(h.payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-ESB-System-Name", "BENCHSYS")
	req.Header.Set("X-ESB-Service-Id", "BENCHSVC")
	req.Header.Set("X-ESB-Request-Id", fmt.Sprintf("perf-req-%d-%d", seq, time.Now().UnixNano()))
	resp, err := h.viaProxy.Do(req)
	if err != nil {
		h.recordErr(err)
		return err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("proxy status %d", resp.StatusCode)
		h.recordErr(err)
		return err
	}
	return err
}

func (h *perfHarness) doProxyInProcess(seq int) error {
	req := httptest.NewRequest(http.MethodPost, "/Esb/Service/BENCHSYS", bytes.NewReader(h.payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-ESB-System-Name", "BENCHSYS")
	req.Header.Set("X-ESB-Service-Id", "BENCHSVC")
	req.Header.Set("X-ESB-Request-Id", fmt.Sprintf("perf-inproc-%d-%d", seq, time.Now().UnixNano()))
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("inproc status %d", rec.Code)
	}
	return nil
}

func (h *perfHarness) formatErrSamples() string {
	h.errMu.Lock()
	defer h.errMu.Unlock()
	parts := make([]string, 0, len(h.errSample))
	for k, v := range h.errSample {
		parts = append(parts, fmt.Sprintf("%s => %d", k, v))
	}
	sort.Strings(parts)
	raw, _ := json.Marshal(parts)
	return string(raw)
}

func envIntOr(key string, fallback int) int {
	if raw := os.Getenv(key); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func (h *perfHarness) runScenario(label, mode string, workers, warmupReqs, total, rounds int) ([]perfSummary, string) {
	run := h.doProxyHTTP
	switch mode {
	case "direct":
		run = h.doDirect
	case "inproc":
		run = h.doProxyInProcess
	}
	h.errMu.Lock()
	h.errSample = make(map[string]int64)
	h.errMu.Unlock()
	if warmupReqs > 0 {
		s := runLoadMeasured("warmup", workers, warmupReqs, func(w, i int) error { return run(i) })
		fmt.Printf("[warmup %s] reqs=%d qps=%.1f p50=%.2fms errs=%d samples=%s\n", label, warmupReqs, s.QPS, s.P50MS, s.Errors, h.formatErrSamples())
	}
	summaries := make([]perfSummary, 0, rounds)
	beforeAudit := h.auditRepo.insert.Load()
	for r := 0; r < rounds; r++ {
		s := runLoadMeasured(fmt.Sprintf("%s/r%d", label, r+1), workers, total, func(w, i int) error {
			return run(r*total + i)
		})
		s.AuditInsert = h.auditRepo.insert.Load() - beforeAudit
		summaries = append(summaries, s)
		fmt.Printf("RESULT %s round=%d workers=%d reqs=%d qps=%.1f mean=%.3fms p50=%.3fms p95=%.3fms p99=%.3fms max=%.3fms errs=%d audit_total_delta=%d err_samples=%s\n",
			label, r+1, s.Workers, s.Requests, s.QPS, s.MeanMS, s.P50MS, s.P95MS, s.P99MS, s.MaxMS, s.Errors, s.AuditInsert, h.formatErrSamples())
	}
	return summaries, ""
}

// TestPerfBaseline500 runs the full 500x10000x3 baseline when ESB_PERF_FULL=1,
// otherwise a small smoke run so normal go test still exercises the harness.
func TestPerfBaseline500(t *testing.T) {
	full := os.Getenv("ESB_PERF_FULL") == "1"
	workers, total, rounds, warmup := 50, 500, 1, 100
	if full {
		workers = envIntOr("ESB_PERF_WORKERS", 500)
		total = envIntOr("ESB_PERF_REQUESTS", 10000)
		rounds = envIntOr("ESB_PERF_ROUNDS", 3)
		warmup = envIntOr("ESB_PERF_WARMUP", 5000)
	}
	h := newPerfHarness(t)
	type reportSet struct {
		Direct  []perfSummary `json:"direct"`
		InProc  []perfSummary `json:"proxy_inprocess"`
		HTTP    []perfSummary `json:"proxy_http"`
		SysCode string        `json:"system_code"`
	}
	d, _ := h.runScenario("direct", "direct", workers, warmup, total, rounds)
	in, _ := h.runScenario("proxy_inprocess", "inproc", workers, warmup, total, rounds)
	ph, _ := h.runScenario("proxy_http", "http", workers, warmup, total, rounds)
	out := reportSet{Direct: d, InProc: in, HTTP: ph, SysCode: "BENCHSYS"}
	outPath := filepath.Join(os.TempDir(), "esb_l2p1_perf_results_"+os.Getenv("ESB_PERF_LABEL")+".json")
	raw, _ := json.MarshalIndent(out, "", "  ")
	if err := os.WriteFile(outPath, raw, 0o600); err != nil {
		t.Fatalf("write results: %v", err)
	}
	fmt.Printf("PERF_JSON_PATH=%s\n", outPath)
	// Compute median-of-rounds P50 overhead for HTTP and in-process.
	median := func(s []perfSummary) float64 {
		vals := make([]float64, len(s))
		for i, v := range s {
			vals[i] = v.P50MS
		}
		sort.Float64s(vals)
		return vals[len(vals)/2]
	}
	dP50 := median(d)
	inP50 := median(in)
	httpP50 := median(ph)
	fmt.Printf("OVERHEAD_SUMMARY direct_p50=%.3fms inproc_p50=%.3fms inproc_extra=%.3fms http_p50=%.3fms http_extra=%.3fms\n",
		dP50, inP50, inP50-dP50, httpP50, httpP50-dP50)
	allowErrors := os.Getenv("ESB_PERF_ALLOW_ERRORS") == "1"
	for _, set := range [][]perfSummary{d, in, ph} {
		for _, s := range set {
			if s.Errors != 0 && !allowErrors {
				t.Errorf("scenario %s had %d request errors", s.Label, s.Errors)
			}
		}
	}
}

// TestPerfForwardCPUProfile captures a CPU profile of the proxy HTTP path.
// Enabled by setting ESB_PERF_PROFILE=<absolute output file path>.
func TestPerfForwardCPUProfile(t *testing.T) {
	out := os.Getenv("ESB_PERF_PROFILE")
	if out == "" {
		t.Skip("set ESB_PERF_PROFILE to capture a CPU profile")
	}
	h := newPerfHarness(t)
	fn := h.doProxyHTTP
	if os.Getenv("ESB_PERF_PROFILE_MODE") == "inproc" {
		fn = h.doProxyInProcess
	}
	// Warmup connections and handler caches outside the profile window.
	for i := 0; i < 2000; i++ {
		_ = fn(i)
	}
	f, err := os.Create(out)
	if err != nil {
		t.Fatalf("create profile file: %v", err)
	}
	defer f.Close()
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Fatalf("StartCPUProfile: %v", err)
	}
	workers := envIntOr("ESB_PERF_WORKERS", 500)
	total := envIntOr("ESB_PERF_PROFILE_REQUESTS", 60000)
	s := runLoadMeasured("profile_run", workers, total, func(w, i int) error { return fn(i) })
	pprof.StopCPUProfile()
	if err := f.Close(); err != nil {
		t.Fatalf("close profile: %v", err)
	}
	abs, _ := filepath.Abs(out)
	fmt.Printf("CPU_PROFILE_FILE=%s\n", abs)
	fmt.Printf("PROFILE_RUN qps=%.1f p50=%.3fms p95=%.3fms p99=%.3fms errs=%d\n", s.QPS, s.P50MS, s.P95MS, s.P99MS, s.Errors)
}

// BenchmarkForward500 provides a standard testing.B entry point with
// b.SetParallelism(500) usable via `go test -bench=BenchmarkForward500`.
func BenchmarkForward500(b *testing.B) {
	h := newPerfHarness(b)
	b.Run("direct", func(b *testing.B) {
		b.SetParallelism(500)
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				i++
				if err := h.doDirect(i); err != nil {
					b.Error(err)
				}
			}
		})
	})
	b.Run("proxy_http", func(b *testing.B) {
		b.SetParallelism(500)
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				i++
				if err := h.doProxyHTTP(i); err != nil {
					b.Error(err)
				}
			}
		})
	})
}
