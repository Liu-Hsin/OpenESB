package auditstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

type AsyncConfig struct {
	DSN                string
	QueueSize          int
	BatchSize          int
	FlushInterval      time.Duration
	DedupLookupTimeout time.Duration
	Workers            int
	ClaimReapInterval  time.Duration
	ClaimStaleAfter    time.Duration
}

const (
	defaultClaimReapInterval = time.Minute
	defaultClaimStaleAfter   = 15 * time.Minute
	claimReapTimeout         = 5 * time.Second
)

func (c AsyncConfig) withDefaults() AsyncConfig {
	if c.QueueSize <= 0 {
		c.QueueSize = 8192
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 64
	}
	if c.FlushInterval <= 0 {
		c.FlushInterval = 200 * time.Millisecond
	}
	if c.DedupLookupTimeout <= 0 {
		c.DedupLookupTimeout = 200 * time.Millisecond
	}
	if c.Workers <= 0 {
		c.Workers = 2
	}
	if c.ClaimReapInterval <= 0 {
		c.ClaimReapInterval = defaultClaimReapInterval
	}
	if c.ClaimStaleAfter <= 0 {
		c.ClaimStaleAfter = defaultClaimStaleAfter
	}
	return c
}

// AsyncStore keeps the synchronous forwarding path free of MySQL round trips.
// sql.Open is lazy: a missing or unreachable MySQL never blocks startup.
type AsyncStore struct {
	cfg           AsyncConfig
	mysql         *MySQLStore
	ch            chan *esb.CallLog
	dedupLookup   func(context.Context, string, string) (bool, error)
	dedupFallback atomic.Int64
	dropped       atomic.Int64
	written       atomic.Int64
	failed        atomic.Int64
	windowMu      sync.Mutex
	buckets       [failureBucketCount]failureBucket
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	once          sync.Once
}

const (
	// failureBucketCount fixed-width buckets cover failureBucketSpan, matching
	// syncproxy's 60s readiness window. Recording touches one bucket and
	// querying scans the fixed ring, so neither is O(number of failures).
	failureBucketCount = 60
	failureBucketWidth = time.Second
)

type failureBucket struct {
	start time.Time
	n     int64
}

var (
	_ esb.AuditRepo      = (*AsyncStore)(nil)
	_ esb.RequestClaimer = (*AsyncStore)(nil)
)

func NewAsync(cfg AsyncConfig) (*AsyncStore, error) {
	cfg = cfg.withDefaults()
	if strings.TrimSpace(cfg.DSN) == "" {
		return nil, errors.New("MySQL DSN is required")
	}
	db, err := sql.Open("mysql", cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("open MySQL audit database: %w", err)
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)
	applyFreshnessTuning(db)

	ctx, cancel := context.WithCancel(context.Background())
	s := &AsyncStore{
		cfg:    cfg,
		mysql:  &MySQLStore{db: db},
		ch:     make(chan *esb.CallLog, cfg.QueueSize),
		cancel: cancel,
	}
	for i := 0; i < cfg.Workers; i++ {
		s.wg.Add(1)
		go s.worker(ctx)
	}
	s.wg.Add(1)
	go s.reapClaimsLoop(ctx)
	// Prime the pool so the first forwarded request or admin query does not
	// race a cold (or OS-reaped) connection. Non-blocking, best-effort; the
	// warmup goroutine self-terminates via its own 10s timeout.
	s.mysql.Warmup(2, nil)
	return s, nil
}

// reapClaimsLoop periodically deletes stale CLAIMED rows so a process that
// crashed between ClaimRequest and Complete/Release cannot lock a
// (system_code, request_id) pair forever. It stops when the store ctx is
// canceled and is tracked by s.wg so Close waits for it.
func (s *AsyncStore) reapClaimsLoop(ctx context.Context) {
	defer s.wg.Done()
	interval := s.cfg.ClaimReapInterval
	if interval <= 0 {
		interval = defaultClaimReapInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.reapStaleClaims(ctx)
		}
	}
}

// reapStaleClaims deletes CLAIMED rows older than ClaimStaleAfter and returns
// the number removed. Reaper errors are not fatal: the next tick retries.
func (s *AsyncStore) reapStaleClaims(ctx context.Context) int64 {
	if s.mysql == nil || s.mysql.db == nil {
		return 0
	}
	staleAfter := s.cfg.ClaimStaleAfter
	if staleAfter <= 0 {
		staleAfter = defaultClaimStaleAfter
	}
	reapCtx, cancel := context.WithTimeout(ctx, claimReapTimeout)
	defer cancel()
	removed, err := s.mysql.ReapStaleClaims(reapCtx, time.Now().Add(-staleAfter).UnixMilli())
	if err != nil {
		return 0
	}
	return removed
}

func (s *AsyncStore) Insert(_ context.Context, call *esb.CallLog) (int64, error) {
	if call == nil {
		return 0, errors.New("call log is required")
	}
	copyCall := *call
	select {
	case s.ch <- &copyCall:
		return 0, nil
	default:
		// Drop silently and count: logging per request would turn a MySQL outage
		// into a stderr flood that slows down the forwarding path.
		s.dropped.Add(1)
		s.recordFailures(1)
		return 0, nil
	}
}

// ExistsSuccessfulRequest delegates to the shared MySQL lookup so multiple
// proxy replicas share replay protection. Any MySQL error or timeout fails
// open: a missing audit database must never block forwarding.
//
// Repositories backed by AsyncStore claim the (system_code, request_id) key
// atomically through RequestClaimer before forwarding; this lookup remains for
// repositories that do not implement esb.RequestClaimer.
func (s *AsyncStore) ExistsSuccessfulRequest(ctx context.Context, systemCode, requestID string) (bool, error) {
	if requestID == "" {
		return false, nil
	}
	lookup := s.dedupLookup
	if lookup == nil && s.mysql != nil {
		lookup = s.mysql.ExistsSuccessfulRequest
	}
	if lookup == nil {
		return false, nil
	}

	lookupCtx, cancel := context.WithTimeout(ctx, s.dedupLookupTimeout())
	defer cancel()
	exists, err := lookup(lookupCtx, systemCode, requestID)
	if err != nil {
		// Fail open silently and count: per-request logging would turn a
		// MySQL outage into a stderr flood on the forwarding path.
		s.dedupFallback.Add(1)
		return false, nil
	}
	return exists, nil
}

// DedupFallbacks reports how many shared dedup lookups failed open.
func (s *AsyncStore) DedupFallbacks() int64 {
	return s.dedupFallback.Load()
}

// ClaimRequest delegates to the unique (system_code, request_id) claim table.
// Like ExistsSuccessfulRequest, any database error fails open and is counted as
// a dedup fallback so an audit outage never blocks the forwarding path.
func (s *AsyncStore) ClaimRequest(ctx context.Context, systemCode, requestID string) (bool, error) {
	if systemCode == "" || requestID == "" {
		return true, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, s.dedupLookupTimeout())
	defer cancel()
	claimed, err := s.mysql.ClaimRequest(lookupCtx, systemCode, requestID)
	if err != nil {
		s.dedupFallback.Add(1)
		return true, nil
	}
	return claimed, nil
}

func (s *AsyncStore) CompleteRequest(ctx context.Context, systemCode, requestID, status string) error {
	lookupCtx, cancel := context.WithTimeout(ctx, s.dedupLookupTimeout())
	defer cancel()
	if err := s.mysql.CompleteRequest(lookupCtx, systemCode, requestID, status); err != nil {
		s.dedupFallback.Add(1)
		return err
	}
	return nil
}

func (s *AsyncStore) ReleaseRequest(ctx context.Context, systemCode, requestID string) error {
	lookupCtx, cancel := context.WithTimeout(ctx, s.dedupLookupTimeout())
	defer cancel()
	if err := s.mysql.ReleaseRequest(lookupCtx, systemCode, requestID); err != nil {
		s.dedupFallback.Add(1)
		return err
	}
	return nil
}

func (s *AsyncStore) dedupLookupTimeout() time.Duration {
	if s.cfg.DedupLookupTimeout > 0 {
		return s.cfg.DedupLookupTimeout
	}
	return 200 * time.Millisecond
}

// recordFailures adds a failure sample to the fixed bucket ring used for
// readiness.
func (s *AsyncStore) recordFailures(n int64) {
	s.recordFailuresAt(time.Now(), n)
}

func (s *AsyncStore) recordFailuresAt(now time.Time, n int64) {
	if n <= 0 {
		return
	}
	start := now.Truncate(failureBucketWidth)
	s.windowMu.Lock()
	defer s.windowMu.Unlock()
	bucket := &s.buckets[failureBucketSlot(start)]
	if !bucket.start.Equal(start) {
		bucket.start = start
		bucket.n = 0
	}
	bucket.n += n
}

// RecentFailures returns the number of audit drops/failures within the given
// window. Readiness uses this sliding window instead of the monotonic totals
// so a transient MySQL outage cannot make a process permanently not_ready. The
// ring retains up to failureBucketCount*failureBucketWidth of history.
func (s *AsyncStore) RecentFailures(window time.Duration) int64 {
	return s.recentFailuresAt(time.Now(), window)
}

func (s *AsyncStore) recentFailuresAt(now time.Time, window time.Duration) int64 {
	if window <= 0 {
		return 0
	}
	cutoff := now.Add(-window)
	s.windowMu.Lock()
	defer s.windowMu.Unlock()
	var total int64
	for i := range s.buckets {
		bucket := s.buckets[i]
		if bucket.n > 0 && !bucket.start.Before(cutoff) {
			total += bucket.n
		}
	}
	return total
}

func failureBucketSlot(start time.Time) int {
	slot := start.UnixNano() / int64(failureBucketWidth)
	slot %= failureBucketCount
	if slot < 0 {
		slot += failureBucketCount
	}
	return int(slot)
}

func (s *AsyncStore) GetByID(ctx context.Context, id int64) (*esb.CallLog, error) {
	return s.mysql.GetByID(ctx, id)
}

func (s *AsyncStore) Query(ctx context.Context, q esb.LogQuery) ([]esb.CallLog, int64, error) {
	return s.mysql.Query(ctx, q)
}

func (s *AsyncStore) Stats() (written, dropped, failed, queued int64) {
	return s.written.Load(), s.dropped.Load(), s.failed.Load(), int64(len(s.ch))
}

func (s *AsyncStore) Close() error {
	s.cancel()
	s.wg.Wait()
	return s.mysql.db.Close()
}

func (s *AsyncStore) worker(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(s.cfg.FlushInterval)
	defer ticker.Stop()
	batch := make([]*esb.CallLog, 0, s.cfg.BatchSize)
	flush := func(flushCtx context.Context) {
		if len(batch) == 0 {
			return
		}
		written, failed := s.flushBatch(flushCtx, batch)
		if written > 0 {
			s.written.Add(int64(written))
		}
		if failed > 0 {
			s.failed.Add(int64(failed))
			s.recordFailures(int64(failed))
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
		batch = batch[:0]
	}
	for {
		select {
		case <-ctx.Done():
			// Drain with a live context: ctx is already canceled at shutdown,
			// so flushing with it would fail every remaining record. flushBatch
			// applies its own timeout.
			for {
				select {
				case call := <-s.ch:
					batch = append(batch, call)
					if len(batch) >= s.cfg.BatchSize {
						flush(context.Background())
					}
				default:
					flush(context.Background())
					return
				}
			}
		case call := <-s.ch:
			batch = append(batch, call)
			if len(batch) >= s.cfg.BatchSize {
				flush(ctx)
			}
		case <-ticker.C:
			flush(ctx)
		}
	}
}

// batchFlushTimeout bounds one flush attempt, including the per-row fallback.
const batchFlushTimeout = 5 * time.Second

// flushBatch persists one batch of audit records. It first attempts a single
// multi-row INSERT; if that fails (for example because one row exceeds a
// column width) it falls back to one INSERT per row so a single poisoned row
// cannot drop the rest of the batch. It reports how many rows were written and
// how many failed.
func (s *AsyncStore) flushBatch(ctx context.Context, batch []*esb.CallLog) (written, failed int) {
	if len(batch) == 0 {
		return 0, 0
	}
	s.initSchema(ctx)
	if len(batch) == 1 {
		if _, err := s.mysql.Insert(ctx, batch[0]); err != nil {
			return 0, 1
		}
		return 1, 0
	}
	flushCtx, cancel := context.WithTimeout(ctx, batchFlushTimeout)
	defer cancel()
	if err := s.insertBatch(flushCtx, batch); err == nil {
		return len(batch), 0
	}
	for _, call := range batch {
		if _, err := s.mysql.Insert(flushCtx, call); err != nil {
			failed++
			continue
		}
		written++
	}
	return written, failed
}

func (s *AsyncStore) initSchema(ctx context.Context) {
	s.once.Do(func() {
		initCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, _ = s.mysql.db.ExecContext(initCtx, auditSchema)
		_, _ = s.mysql.db.ExecContext(initCtx, requestClaimSchema)
		// Best effort: mocks and restricted schemas must not block flushing.
		_ = ensureRequestClaimSystemCode(initCtx, s.mysql.db)
	})
}

func (s *AsyncStore) insertBatch(ctx context.Context, batch []*esb.CallLog) error {
	var sb strings.Builder
	sb.WriteString(`INSERT INTO esb_call_log
		(request_id, system_name, service_id, src_path, target_url, http_method,
		 req_headers_json, req_params_json, req_body, resp_headers_json, resp_body,
		 resp_status, esb_status, duration_ms, error_msg, retry_of_request_id,
		 attempt_no, created_at) VALUES `)
	args := make([]any, 0, len(batch)*18)
	for i, call := range batch {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		args = append(args, callInsertArgs(call)...)
	}
	_, err := s.mysql.db.ExecContext(ctx, sb.String(), args...)
	return err
}

func callInsertArgs(call *esb.CallLog) []any {
	reqHeaders, _ := json.Marshal(nonNilHeaders(call.ReqHeaders))
	reqParams, _ := json.Marshal(nonNilParams(call.ReqParams))
	var respHeaders any
	if call.RespHeaders != nil {
		if encoded, err := json.Marshal(call.RespHeaders); err == nil {
			respHeaders = string(encoded)
		}
	}
	createdAt := time.Now().UTC()
	if call.CreatedAt > 0 {
		createdAt = time.UnixMilli(call.CreatedAt).UTC()
	}
	var respStatus, retryOf any
	if call.RespStatus != 0 {
		respStatus = call.RespStatus
	}
	if call.RetryOfRequestID != "" {
		retryOf = call.RetryOfRequestID
	}
	attempt := call.AttemptNo
	if attempt < 1 {
		attempt = 1
	}
	return []any{
		call.RequestID, call.SystemCode, call.ServiceID, call.SrcPath, call.TargetURL,
		call.HTTPMethod, string(reqHeaders), string(reqParams), call.ReqBody,
		respHeaders, call.RespBody, respStatus, call.ESBStatus, call.DurationMS,
		nullableString(clampErrorMsg(call.ErrorMsg)), retryOf, attempt, createdAt,
	}
}
