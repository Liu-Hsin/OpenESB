package syncproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

// AuditStatsProvider exposes the asynchronous MySQL audit writer counters.
type AuditStatsProvider interface {
	Stats() (written, dropped, failed, queued int64)
}

// ReadyResult carries the readiness decision and the diagnostic body fields.
type ReadyResult struct {
	Ready bool
	Body  map[string]any
}

// ReadyCheck evaluates whether the process can accept traffic.
type ReadyCheck func(context.Context) ReadyResult

func writeHealthJSON(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// LiveHandler reports process liveness with no IO; it always answers 200.
func LiveHandler(role string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeHealthJSON(w, http.StatusOK, map[string]any{"status": "alive", "role": role})
	})
}

// ReadyHandler answers /healthz/ready with 200 when the check passes and 503
// with "status":"not_ready" otherwise.
func ReadyHandler(role string, check ReadyCheck) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		result := check(ctx)
		body := result.Body
		if body == nil {
			body = make(map[string]any)
		}
		body["role"] = role
		code := http.StatusServiceUnavailable
		status := "not_ready"
		if result.Ready {
			code = http.StatusOK
			status = "ready"
		}
		body["status"] = status
		writeHealthJSON(w, code, body)
	})
}

// HealthRoutes mounts /healthz/live and /healthz/ready in front of next,
// leaving all other routes (including the legacy /healthz) untouched.
func HealthRoutes(next http.Handler, role string, check ReadyCheck) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/healthz/live", LiveHandler(role))
	mux.Handle("/healthz/ready", ReadyHandler(role, check))
	if next != nil {
		mux.Handle("/", next)
	}
	return mux
}

// PingRepository reports whether repo implements Ping(ctx) and succeeds.
func PingRepository(ctx context.Context, repo any) bool {
	if repo == nil {
		return false
	}
	pinger, ok := repo.(interface{ Ping(context.Context) error })
	if !ok {
		return true
	}
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return pinger.Ping(pingCtx) == nil
}

// readyFailureWindow bounds the audit failure predicate so a transient MySQL
// outage cannot make a process permanently not_ready.
const readyFailureWindow = 60 * time.Second

// ProxyReadyCheck implements the esb-proxy readiness contract: SQLite must be
// reachable and audit queue failures must stay within the configured threshold.
// Running with no async audit writer is an explicit degraded state (audit
// disabled). MySQL reachability is intentionally not probed so an audit
// database outage never takes the forwarding path out of service.
//
// When the stats provider exposes RecentFailures, readiness compares against a
// sliding window rather than monotonic cumulative counters; providers without
// that capability fall back to cumulative totals for compatibility.
func ProxyReadyCheck(cfgRepo esb.ConfigRepo, stats AuditStatsProvider, maxAuditFailures int64) ReadyCheck {
	return func(ctx context.Context) ReadyResult {
		sqliteOK := PingRepository(ctx, cfgRepo)
		mysqlConfigured := stats != nil
		var written, dropped, failed, queued int64
		body := map[string]any{
			"sqlite": sqliteOK,
			"mysql":  mysqlConfigured,
		}
		windowed, hasWindow := stats.(interface{ RecentFailures(time.Duration) int64 })
		var recent int64
		if mysqlConfigured {
			written, dropped, failed, queued = stats.Stats()
			if hasWindow {
				recent = windowed.RecentFailures(readyFailureWindow)
				body["audit_failures_window"] = recent
			}
			body["audit_async"] = map[string]any{
				"written": written, "dropped": dropped, "failed": failed, "queued": queued,
			}
			body["degraded"] = (dropped + failed) > 0
			if dedupStats, ok := stats.(interface{ DedupFallbacks() int64 }); ok {
				fallbacks := dedupStats.DedupFallbacks()
				body["dedup_fallbacks"] = fallbacks
				if fallbacks > 0 {
					body["degraded"] = true
				}
			}
			body["audit_disabled"] = false
			SetAuditDisabled(false)
		} else {
			// No async audit writer means full auditing and request_id replay
			// protection are off; never report that state as fully healthy.
			body["degraded"] = true
			body["audit_disabled"] = true
			body["audit_async"] = "disabled"
			SetAuditDisabled(true)
		}
		failures := dropped + failed
		if hasWindow {
			failures = recent
		}
		ready := sqliteOK
		if maxAuditFailures > 0 && mysqlConfigured && failures > maxAuditFailures {
			ready = false
		}
		otelFailures := ExportFailureCount()
		otelDropped := DroppedSpanCount()
		body["otel_export_failures"] = otelFailures
		body["otel_dropped_spans"] = otelDropped
		if otelFailures > 0 || otelDropped > 0 {
			body["degraded"] = true
		}
		return ReadyResult{Ready: ready, Body: body}
	}
}

// AdminReadyCheck implements the esb-admin readiness contract: SQLite is
// required, while an unreachable MySQL only sets degraded=true.
func AdminReadyCheck(cfgRepo esb.ConfigRepo, auditRepo esb.AuditRepo) ReadyCheck {
	return func(ctx context.Context) ReadyResult {
		sqliteOK := PingRepository(ctx, cfgRepo)
		mysqlOK := PingRepository(ctx, auditRepo)
		return ReadyResult{
			Ready: sqliteOK,
			Body: map[string]any{
				"sqlite":   sqliteOK,
				"mysql":    mysqlOK,
				"degraded": sqliteOK && !mysqlOK,
			},
		}
	}
}

// WebReadyCheck implements the esb-web readiness contract: the built SPA
// index.html must exist; admin reachability is intentionally excluded.
func WebReadyCheck(dir string) ReadyCheck {
	return func(context.Context) ReadyResult {
		info, err := os.Stat(filepath.Join(dir, "index.html"))
		ready := err == nil && !info.IsDir()
		return ReadyResult{
			Ready: ready,
			Body:  map[string]any{"static": ready, "degraded": false},
		}
	}
}
