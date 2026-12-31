package syncproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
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
func (r *perfAuditRepo) ExistsSuccessfulRequest(ctx context.Context, systemCode, requestID string) (bool, error) {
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
func runWorkerLoadTimed(wallNS *atomic.Int64, workers, total int, stagger time.Duration, fn func(workerID, seq int) error) ([]time.Duration, int64) {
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
			if stagger > 0 {
				time.Sleep(time.Duration(workerID) * stagger)
			}
			out := latencies[workerID]
			for seq := workerID; seq < total; seq += workers {
				t0 := perfNowNS()
				if err := fn(workerID, seq); err != nil {
					errCount.Add(1)
				}
				out = append(out, time.Duration(perfNowNS()-t0))
			}
			latencies[workerID] = out
		}(w)
	}
	ready.Wait()
	start := perfNowNS()
	close(gate)
	wg.Wait()
	wallNS.Store(perfNowNS() - start)
	all := make([]time.Duration, 0, total)
	for _, part := range latencies {
		all = append(all, part...)
	}
	return all, errCount.Load()
}

func runLoadMeasured(label string, workers, total int, stagger time.Duration, fn func(workerID, seq int) error) perfSummary {
	var wallNS atomic.Int64
	latencies, errs := runWorkerLoadTimed(&wallNS, workers, total, stagger, fn)
	return summarizePerf(label, workers, latencies, time.Duration(wallNS.Load()), errs, 0)
}

type perfHarness struct {
	mockB        *httptest.Server
	proxySrv     *httptest.Server
	handler      *Handler
	cfgRepo      *perfConfigRepo
	auditRepo    *perfAuditRepo
	direct       *http.Client
	viaProxy     *http.Client
	payload      []byte
	errMu        sync.Mutex
	errSample    map[string]int64
	mockConnsPtr *atomic.Int64
}

func newPerfHarness(tb testing.TB) *perfHarness {
	tb.Helper()
	var mockNewConns atomic.Int64
	mockB := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"upstream":"ok","code":0}`))
	}))
	mockB.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			mockNewConns.Add(1)
		}
	}
	mockB.Start()
	tb.Cleanup(func() { mockB.Close() })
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
		mockConnsPtr: &mockNewConns,
		cfgRepo:      cfgRepo, auditRepo: auditRepo,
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
	if idx := strings.Index(msg, `"request_id":"`); idx >= 0 {
		msg = msg[:idx] + `"request_id":"..."}`
	}
	if idx := strings.Index(msg, "perf-req-"); idx >= 0 {
		end := idx + 8
		for end < len(msg) && (msg[end] >= '0' && msg[end] <= '9' || msg[end] == '-') {
			end++
		}
		msg = msg[:idx] + "perf-req-<id>" + msg[end:]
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
		err := fmt.Errorf("inproc status %d body=%s", rec.Code, rec.Body.String())
		h.recordErr(err)
		return err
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
	if len(parts) > 8 {
		parts = parts[:8]
	}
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

func (h *perfHarness) runScenario(label, mode string, workers, warmupReqs, total, rounds int) []perfSummary {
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
	for w := 0; w < 2 && warmupReqs > 0; w++ {
		h.errMu.Lock()
		h.errSample = make(map[string]int64)
		h.errMu.Unlock()
		s := runLoadMeasured(fmt.Sprintf("warmup%d", w+1), workers, warmupReqs, 200*time.Microsecond, func(_, i int) error { return run(i) })
		fmt.Printf("[warmup %s/%d] planned=%d got=%d mean=%.3fms qps=%.1f p50=%.2fms errs=%d samples=%s\n", label, w+1, warmupReqs, s.Requests, s.MeanMS, s.QPS, s.P50MS, s.Errors, h.formatErrSamples())
		time.Sleep(100 * time.Millisecond)
	}
	h.errMu.Lock()
	h.errSample = make(map[string]int64)
	h.errMu.Unlock()
	summaries := make([]perfSummary, 0, rounds)
	beforeAudit := h.auditRepo.insert.Load()
	for r := 0; r < rounds; r++ {
		connStart := h.mockConnsPtr.Load()
		s := runLoadMeasured(fmt.Sprintf("%s/r%d", label, r+1), workers, total, 0, func(w, i int) error {
			return run(r*total + i)
		})
		s.AuditInsert = h.auditRepo.insert.Load() - beforeAudit
		summaries = append(summaries, s)
		fmt.Printf("RESULT %s round=%d workers=%d reqs=%d qps=%.1f mean=%.3fms p50=%.3fms p95=%.3fms p99=%.3fms max=%.3fms errs=%d audit_total_delta=%d mock_new_conns_delta=%d err_samples=%s\n",
			label, r+1, s.Workers, s.Requests, s.QPS, s.MeanMS, s.P50MS, s.P95MS, s.P99MS, s.MaxMS, s.Errors, s.AuditInsert, h.mockConnsPtr.Load()-connStart, h.formatErrSamples())
	}
	return summaries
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
	hDirect := newPerfHarness(t)
	hIn := newPerfHarness(t)
	hHTTP := newPerfHarness(t)
	d := hDirect.runScenario("direct", "direct", workers, warmup, total, rounds)
	in := hIn.runScenario("proxy_inprocess", "inproc", workers, warmup, total, rounds)
	ph := hHTTP.runScenario("proxy_http", "http", workers, warmup, total, rounds)
	type reportSet struct {
		Direct  []perfSummary `json:"direct"`
		InProc  []perfSummary `json:"proxy_inprocess"`
		HTTP    []perfSummary `json:"proxy_http"`
		Paired  any           `json:"paired,omitempty"`
		SysCode string        `json:"system_code"`
	}
	// Paired interleaved rounds on a single shared mock B to cancel host drift:
	// each pair runs direct immediately followed by proxy (inproc and HTTP).
	type pairedRow struct {
		Round          int     `json:"round"`
		DirectP50      float64 `json:"direct_p50_ms"`
		DirectQPS      float64 `json:"direct_qps"`
		InProcP50      float64 `json:"inproc_p50_ms"`
		InProcExtraP50 float64 `json:"inproc_extra_p50_ms"`
		InProcQPS      float64 `json:"inproc_qps"`
		HTTPP50        float64 `json:"http_p50_ms"`
		HTTPExtraP50   float64 `json:"http_extra_p50_ms"`
		HTTPQPS        float64 `json:"http_qps"`
		Errors         int64   `json:"errors"`
	}
	hPair := newPerfHarness(t)
	pairedRounds := rounds
	_ = runLoadMeasured("pair_warm_direct", workers, warmup, 200*time.Microsecond, func(_, i int) error { return hPair.doDirect(i) })
	_ = runLoadMeasured("pair_warm_inproc", workers, warmup, 200*time.Microsecond, func(_, i int) error { return hPair.doProxyInProcess(i) })
	_ = runLoadMeasured("pair_warm_http", workers, warmup, 200*time.Microsecond, func(_, i int) error { return hPair.doProxyHTTP(i) })
	time.Sleep(50 * time.Millisecond)
	pairs := make([]pairedRow, 0, pairedRounds)
	inExtraList := make([]float64, 0, pairedRounds)
	httpExtraList := make([]float64, 0, pairedRounds)
	inQPSList := make([]float64, 0, pairedRounds)
	httpQPSList := make([]float64, 0, pairedRounds)
	dirQPSList := make([]float64, 0, pairedRounds)
	for r := 0; r < pairedRounds; r++ {
		ds := runLoadMeasured("pair_direct", workers, total, 0, func(_, i int) error { return hPair.doDirect(r*total + i) })
		is := runLoadMeasured("pair_inproc", workers, total, 0, func(_, i int) error { return hPair.doProxyInProcess(r*total + i) })
		ps := runLoadMeasured("pair_http", workers, total, 0, func(_, i int) error { return hPair.doProxyHTTP(r*total + i) })
		row := pairedRow{
			Round: r + 1, DirectP50: ds.P50MS, DirectQPS: ds.QPS,
			InProcP50: is.P50MS, InProcExtraP50: is.P50MS - ds.P50MS, InProcQPS: is.QPS,
			HTTPP50: ps.P50MS, HTTPExtraP50: ps.P50MS - ds.P50MS, HTTPQPS: ps.QPS,
			Errors: ds.Errors + is.Errors + ps.Errors,
		}
		pairs = append(pairs, row)
		inExtraList = append(inExtraList, row.InProcExtraP50)
		httpExtraList = append(httpExtraList, row.HTTPExtraP50)
		inQPSList = append(inQPSList, is.QPS/ds.QPS)
		httpQPSList = append(httpQPSList, ps.QPS/ds.QPS)
		dirQPSList = append(dirQPSList, ds.QPS)
		fmt.Printf("PAIRED round=%d direct_p50=%.3fms(inproc_p50=%.3fms extra=%+.3fms) (http_p50=%.3fms extra=%+.3fms) qps_dir=%.0f qps_inproc=%.0f qps_http=%.0f errs=%d\n",
			r+1, ds.P50MS, is.P50MS, row.InProcExtraP50, ps.P50MS, row.HTTPExtraP50, ds.QPS, is.QPS, ps.QPS, row.Errors)
	}
	medF := func(v []float64) float64 {
		c := append([]float64(nil), v...)
		sort.Float64s(c)
		return c[len(c)/2]
	}
	fmt.Printf("PAIRED_SUMMARY median_inproc_extra_p50=%.3fms median_http_extra_p50=%.3fms median_inproc_qps_ratio=%.3f median_http_qps_ratio=%.3f median_direct_qps=%.0f median_direct_p50=%.3fms\n",
		medF(inExtraList), medF(httpExtraList), medF(inQPSList), medF(httpQPSList), medF(dirQPSList), medF([]float64{pairs[0].DirectP50}))
	out := reportSet{Direct: d, InProc: in, HTTP: ph, Paired: pairs, SysCode: "BENCHSYS"}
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
	workers := envIntOr("ESB_PERF_WORKERS", 500)
	_ = runLoadMeasured("profile_warmup", workers, 20000, 200*time.Microsecond, func(w, i int) error { return fn(i) })
	time.Sleep(100 * time.Millisecond)
	f, err := os.Create(out)
	if err != nil {
		t.Fatalf("create profile file: %v", err)
	}
	defer f.Close()
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Fatalf("StartCPUProfile: %v", err)
	}
	total := envIntOr("ESB_PERF_PROFILE_REQUESTS", 60000)
	s := runLoadMeasured("profile_run", workers, total, 0, func(w, i int) error { return fn(i) })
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
// BenchmarkForward500 runs a fixed 500-worker workload once per benchmark
// iteration and reports throughput and latency percentiles via ReportMetric.
// Fixed workload avoids testing.B calibration spawning multiple 500-worker waves.
// BenchmarkForward500 runs a fixed 500-worker workload once per benchmark
// iteration and reports throughput and latency percentiles via ReportMetric.
// Fixed workload avoids testing.B calibration spawning overlapping waves.
func BenchmarkForward500(b *testing.B) {
	total := envIntOr("ESB_PERF_BENCH_REQUESTS", 30000)
	for _, mode := range []string{"direct", "proxy_http", "inproc"} {
		b.Run(mode, func(b *testing.B) {
			h := newPerfHarness(b)
			fn := h.doProxyHTTP
			if mode == "direct" {
				fn = h.doDirect
			} else if mode == "inproc" {
				fn = h.doProxyInProcess
			}
			for w := 0; w < 2; w++ {
				_ = runLoadMeasured("bench_warmup", 500, 10000, 200*time.Microsecond, func(_, i int) error { return fn(i) })
			}
			b.ResetTimer()
			var wallNS atomic.Int64
			latencies, errs := runWorkerLoadTimed(&wallNS, 500, total, 0, func(_, i int) error { return fn(i) })
			wall := time.Duration(wallNS.Load())
			s := summarizePerf(mode, 500, latencies, wall, errs, 0)
			b.ReportMetric(s.QPS, "qps")
			b.ReportMetric(s.P50MS, "p50_ms")
			b.ReportMetric(s.P95MS, "p95_ms")
			b.ReportMetric(s.P99MS, "p99_ms")
			if errs != 0 {
				b.Errorf("%s reported %d errors", mode, errs)
			}
		})
	}
}

// countingSystemRepo wraps esb.ConfigRepo to count GetSystemByCode calls.
type countingSystemRepo struct {
	esb.ConfigRepo
	byCodeCalls int64
}

func (r *countingSystemRepo) GetSystemByCode(ctx context.Context, code string) (*esb.System, error) {
	r.byCodeCalls++
	return r.ConfigRepo.GetSystemByCode(ctx, code)
}

func TestOptimizationSkipsDuplicateSystemLookupOnlyWhenCodesMatch(t *testing.T) {
	mockB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mockB.Close()

	baseCfg := &perfConfigRepo{
		system:  esb.System{ID: 7, SystemCode: "SYSA", Enabled: true},
		service: esb.Service{ID: 3, SystemID: 7, ServiceID: "SVC1", TargetURL: mockB.URL, Enabled: true, AllowPrivateTarget: true},
	}
	// 1. Same header and path code -> exactly 1 repo lookup, 200 OK.
	cr := &countingSystemRepo{ConfigRepo: baseCfg}
	h := NewHandler(HandlerConfig{StrictSSRF: false, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		cr, &perfAuditRepo{})
	req := httptest.NewRequest(http.MethodPost, "/Esb/Service/SYSA", bytes.NewReader([]byte(`{"k":"v"}`)))
	req.Header.Set("X-ESB-System-Name", "SYSA")
	req.Header.Set("X-ESB-Service-Id", "SVC1")
	req.Header.Set("X-ESB-Request-Id", "opt-check-1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || cr.byCodeCalls != 1 {
		t.Fatalf("matching header: status=%d GetSystemByCode calls=%d, want 200 and 1", rec.Code, cr.byCodeCalls)
	}

	// 2. Mismatched header -> 2 lookups and original 403 ESB_40301 preserved.
	cr2 := &countingSystemRepo{ConfigRepo: &perfConfigRepo{
		system:  esb.System{ID: 7, SystemCode: "SYSA", Enabled: true},
		service: baseCfg.service,
	}}
	// Override GetSystemByCode to return a second system with different ID for OTHER.
	cr2.ConfigRepo = multiCodeRepo{first: esb.System{ID: 7, SystemCode: "SYSA", Enabled: true}, second: esb.System{ID: 8, SystemCode: "OTHER", Enabled: true}, svc: baseCfg.service}
	h2 := NewHandler(HandlerConfig{StrictSSRF: false, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		cr2, &perfAuditRepo{})
	req2 := httptest.NewRequest(http.MethodPost, "/Esb/Service/SYSA", bytes.NewReader(nil))
	req2.Header.Set("X-ESB-System-Name", "OTHER")
	req2.Header.Set("X-ESB-Service-Id", "SVC1")
	req2.Header.Set("X-ESB-Request-Id", "opt-check-2")
	rec2 := httptest.NewRecorder()
	h2.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden || cr2.byCodeCalls != 2 || !strings.Contains(rec2.Body.String(), "ESB_40301") {
		t.Fatalf("mismatched header: status=%d calls=%d body=%s, want 403 ESB_40301 and 2 calls", rec2.Code, cr2.byCodeCalls, rec2.Body.String())
	}
}

type multiCodeRepo struct {
	first, second esb.System
	svc           esb.Service
}

func (m multiCodeRepo) GetSystemByCode(ctx context.Context, code string) (*esb.System, error) {
	switch code {
	case m.first.SystemCode:
		c := m.first
		return &c, nil
	case m.second.SystemCode:
		c := m.second
		return &c, nil
	default:
		return nil, esb.ErrNotFound
	}
}
func (m multiCodeRepo) GetService(ctx context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	s := m.svc
	return &s, nil
}
func (m multiCodeRepo) GetServiceByID(ctx context.Context, id int64) (*esb.Service, error) {
	return nil, nil
}
func (m multiCodeRepo) ListSystems(ctx context.Context) ([]esb.System, error) { return nil, nil }
func (m multiCodeRepo) CreateSystem(ctx context.Context, s *esb.System) error { return nil }
func (m multiCodeRepo) UpdateSystem(ctx context.Context, s *esb.System) error { return nil }
func (m multiCodeRepo) DeleteSystem(ctx context.Context, id int64) error      { return nil }
func (m multiCodeRepo) ListServices(ctx context.Context, systemID int64) ([]esb.Service, error) {
	return nil, nil
}
func (m multiCodeRepo) CreateService(ctx context.Context, s *esb.Service) error { return nil }
func (m multiCodeRepo) UpdateService(ctx context.Context, s *esb.Service) error { return nil }
func (m multiCodeRepo) DeleteService(ctx context.Context, id int64) error       { return nil }

func TestMaskAuditBodyPrefilterPreservesBytesAndCaseInsensitiveMatch(t *testing.T) {
	fields := []string{"password"}
	in := []byte(`{ "order" : 1, "name" : "plain" }`)
	got := maskAuditBody(in, fields, "application/json")
	if string(got) != string(in) {
		t.Fatalf("non-sensitive JSON bytes changed: %s", got)
	}
	mixed := maskAuditBody([]byte(`{"PassWord":"s3cr3t"}`), fields, "application/json")
	if strings.Contains(string(mixed), "s3cr3t") || !strings.Contains(string(mixed), "***") {
		t.Fatalf("case-insensitive password not masked: %s", mixed)
	}
}

func TestRecordForwardCachedSeriesConcurrentAccurate(t *testing.T) {
	sys, svc, st := "perf-cache-unique-sys", "perf-cache-unique-svc", "OK"
	const goroutines = 40
	const perWorker = 250
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				recordForward(sys, svc, st, 0.01)
			}
		}()
	}
	wg.Wait()
	var buf bytes.Buffer
	if err := WritePrometheus(&buf); err != nil {
		t.Fatal(err)
	}
	wantCount := int64(goroutines * perWorker)
	expected := fmt.Sprintf(`esb_forward_total{system="%s",service="%s",status="%s"} %d`, sys, svc, st, wantCount)
	if !strings.Contains(buf.String(), expected) {
		t.Fatalf("missing exact counter line %q in prometheus output", expected)
	}
	// Check duration count summary line (integer exact).
	expectedDurCount := fmt.Sprintf(`esb_forward_duration_seconds_count{system="%s",service="%s"} %d`, sys, svc, wantCount)
	if !strings.Contains(buf.String(), expectedDurCount) {
		t.Fatalf("missing exact duration count line %q", expectedDurCount)
	}
}
