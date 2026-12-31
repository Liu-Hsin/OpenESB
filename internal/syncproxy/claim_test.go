package syncproxy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

// memClaimRepo is an in-memory stand-in for the MySQL unique (system_code,
// request_id) claim table.
type memClaimRepo struct {
	mu       sync.Mutex
	claims   map[string]string
	failOpen bool
}

var (
	_ esb.AuditRepo      = (*memClaimRepo)(nil)
	_ esb.RequestClaimer = (*memClaimRepo)(nil)
)

func newMemClaimRepo() *memClaimRepo {
	return &memClaimRepo{claims: make(map[string]string)}
}

func claimKey(systemCode, requestID string) string {
	return systemCode + "\x00" + requestID
}

func (m *memClaimRepo) ClaimRequest(_ context.Context, systemCode, requestID string) (bool, error) {
	if m.failOpen {
		return true, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := claimKey(systemCode, requestID)
	if _, exists := m.claims[key]; exists {
		return false, nil
	}
	m.claims[key] = "CLAIMED"
	return true, nil
}

func (m *memClaimRepo) CompleteRequest(_ context.Context, systemCode, requestID, status string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claims[claimKey(systemCode, requestID)] = status
	return nil
}

func (m *memClaimRepo) ReleaseRequest(_ context.Context, systemCode, requestID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.claims, claimKey(systemCode, requestID))
	return nil
}

func (m *memClaimRepo) status(systemCode, requestID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.claims[claimKey(systemCode, requestID)]
	return value, ok
}

func (m *memClaimRepo) Insert(context.Context, *esb.CallLog) (int64, error) { return 1, nil }
func (m *memClaimRepo) GetByID(context.Context, int64) (*esb.CallLog, error) {
	return nil, esb.ErrNotFound
}
func (m *memClaimRepo) ExistsSuccessfulRequest(context.Context, string, string) (bool, error) {
	return false, nil
}
func (m *memClaimRepo) Query(context.Context, esb.LogQuery) ([]esb.CallLog, int64, error) {
	return nil, 0, nil
}

type multiSystemConfigRepo struct {
	systems  map[string]esb.System
	services map[int64]esb.Service
}

func newMultiSystemConfigRepo(target string) *multiSystemConfigRepo {
	return &multiSystemConfigRepo{
		systems: map[string]esb.System{
			"A": {ID: 11, SystemCode: "A", Enabled: true},
			"B": {ID: 21, SystemCode: "B", Enabled: true},
		},
		services: map[int64]esb.Service{
			11: {ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: target, HTTPMethod: http.MethodPost, Enabled: true},
			21: {ID: 22, SystemID: 21, ServiceID: "SVC", TargetURL: target, HTTPMethod: http.MethodPost, Enabled: true},
		},
	}
}

func (m *multiSystemConfigRepo) GetSystemByCode(_ context.Context, code string) (*esb.System, error) {
	s, ok := m.systems[code]
	if !ok {
		return nil, esb.ErrNotFound
	}
	return &s, nil
}
func (m *multiSystemConfigRepo) GetService(_ context.Context, systemID int64, serviceID string) (*esb.Service, error) {
	s, ok := m.services[systemID]
	if !ok || s.ServiceID != serviceID {
		return nil, esb.ErrNotFound
	}
	return &s, nil
}
func (m *multiSystemConfigRepo) GetServiceByID(context.Context, int64) (*esb.Service, error) {
	return nil, esb.ErrNotFound
}
func (m *multiSystemConfigRepo) ListSystems(context.Context) ([]esb.System, error) { return nil, nil }
func (m *multiSystemConfigRepo) CreateSystem(context.Context, *esb.System) error   { return nil }
func (m *multiSystemConfigRepo) UpdateSystem(context.Context, *esb.System) error   { return nil }
func (m *multiSystemConfigRepo) DeleteSystem(context.Context, int64) error         { return nil }
func (m *multiSystemConfigRepo) ListServices(context.Context, int64) ([]esb.Service, error) {
	return nil, nil
}
func (m *multiSystemConfigRepo) CreateService(context.Context, *esb.Service) error { return nil }
func (m *multiSystemConfigRepo) UpdateService(context.Context, *esb.Service) error { return nil }
func (m *multiSystemConfigRepo) DeleteService(context.Context, int64) error        { return nil }

func claimRequest(systemCode, requestID string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/Esb/Service/"+systemCode+"?x=1", strings.NewReader(`{"hello":"world"}`))
	req.Header.Set("X-ESB-System-Name", systemCode)
	req.Header.Set("X-ESB-Service-Id", "SVC")
	req.Header.Set("X-ESB-Request-Id", requestID)
	req.Header.Set("Content-Type", "application/json")
	return req
}

func newClaimHandler(target string, repo *memClaimRepo) *Handler {
	return NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))},
		newMultiSystemConfigRepo(target), repo)
}

func TestConcurrentSameRequestIDOnlyOneClaimAndForward(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"created":true}`)
	}))
	defer upstream.Close()

	repo := newMemClaimRepo()
	handler := newClaimHandler(upstream.URL, repo)
	const workers = 24
	var wg sync.WaitGroup
	results := make([]int, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, claimRequest("A", "req-concurrent"))
			results[index] = rec.Code
		}(i)
	}
	wg.Wait()

	created, conflicts := 0, 0
	for _, code := range results {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
		default:
			t.Errorf("unexpected status %d", code)
		}
	}
	if created != 1 || conflicts != workers-1 || upstreamCalls.Load() != 1 {
		t.Fatalf("created=%d conflicts=%d upstreamCalls=%d", created, conflicts, upstreamCalls.Load())
	}
	if status, ok := repo.status("A", "req-concurrent"); !ok || status != "OK" {
		t.Fatalf("claim status = %q, %v; want OK", status, ok)
	}
}

func TestSameRequestIDIsolatedBySystemCode(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	repo := newMemClaimRepo()
	handler := newClaimHandler(upstream.URL, repo)
	for _, system := range []string{"A", "B"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, claimRequest(system, "shared-id"))
		if rec.Code != http.StatusOK {
			t.Fatalf("system %s: want 200, got %d %s", system, rec.Code, rec.Body.String())
		}
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("upstreamCalls=%d want 2", upstreamCalls.Load())
	}
	for _, system := range []string{"A", "B"} {
		if status, ok := repo.status(system, "shared-id"); !ok || status != "OK" {
			t.Fatalf("system %s claim = %q, %v", system, status, ok)
		}
	}
}

func TestFailedForwardReleasesClaimForRetry(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "upstream failure")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	repo := newMemClaimRepo()
	handler := newClaimHandler(upstream.URL, repo)
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, claimRequest("A", "req-retry"))
	if first.Code != http.StatusInternalServerError {
		t.Fatalf("first call = %d %s", first.Code, first.Body.String())
	}
	if _, ok := repo.status("A", "req-retry"); ok {
		t.Fatal("failed forward must release its claim")
	}
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, claimRequest("A", "req-retry"))
	if second.Code != http.StatusOK || second.Body.String() != `{"ok":true}` {
		t.Fatalf("retry = %d %s", second.Code, second.Body.String())
	}
	if status, ok := repo.status("A", "req-retry"); !ok || status != "OK" {
		t.Fatalf("retry claim = %q, %v", status, ok)
	}
}

func TestClaimFailOpenDoesNotBlockForwarding(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	repo := newMemClaimRepo()
	repo.failOpen = true
	handler := newClaimHandler(upstream.URL, repo)
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, claimRequest("A", "req-failopen"))
		if rec.Code != http.StatusOK {
			t.Fatalf("fail-open call %d = %d %s", i, rec.Code, rec.Body.String())
		}
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("upstreamCalls=%d want 2", upstreamCalls.Load())
	}
}

func TestLegacyRepoFallsBackToExistsSuccessfulRequest(t *testing.T) {
	audit := &testAuditRepo{exists: true}
	handler := newTestHandler("http://127.0.0.1:1", audit)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, requestFor(""))
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || body["code"] != "ESB_40901" {
		t.Fatalf("legacy fallback = %d %s", rec.Code, rec.Body.String())
	}
}
