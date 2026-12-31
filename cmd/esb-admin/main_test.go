package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAdminDefaultAddrIsLoopbackOnly(t *testing.T) {
	t.Setenv("ESB_ADMIN_ADDR", "")
	if got := loadConfig().Addr; got != "127.0.0.1:8081" {
		t.Fatalf("default admin addr = %q, want 127.0.0.1:8081", got)
	}
	t.Setenv("ESB_ADMIN_ADDR", ":8091")
	if got := loadConfig().Addr; got != ":8091" {
		t.Fatalf("explicit admin addr = %q, want :8091", got)
	}
}

func TestAdminTLSSettingsFromEnv(t *testing.T) {
	t.Setenv("ESB_ADMIN_TLS_CERT", "")
	t.Setenv("ESB_ADMIN_TLS_KEY", "")
	cfg, err := tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY")
	if err != nil || cfg.enabled() {
		t.Fatalf("no TLS vars: want disabled, got %+v err=%v", cfg, err)
	}

	t.Setenv("ESB_ADMIN_TLS_CERT", "/tmp/admin.crt")
	if _, err := tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY"); err == nil {
		t.Fatal("cert without key must be rejected")
	}
	t.Setenv("ESB_ADMIN_TLS_CERT", "")
	t.Setenv("ESB_ADMIN_TLS_KEY", "/tmp/admin.key")
	if _, err := tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY"); err == nil {
		t.Fatal("key without cert must be rejected")
	}

	t.Setenv("ESB_ADMIN_TLS_CERT", "/tmp/admin.crt")
	t.Setenv("ESB_ADMIN_TLS_KEY", "/tmp/admin.key")
	cfg, err = tlsSettingsFromEnv("ESB_ADMIN_TLS_CERT", "ESB_ADMIN_TLS_KEY")
	if err != nil || !cfg.enabled() || cfg.Config.MinVersion != tls.VersionTLS12 {
		t.Fatalf("configured TLS: got %+v err=%v", cfg, err)
	}
}

type fakeSessionPurger struct {
	mu    sync.Mutex
	calls []int64
	err   error
	sig   chan struct{}
}

func (f *fakeSessionPurger) PurgeExpiredSessions(_ context.Context, now int64) error {
	f.mu.Lock()
	f.calls = append(f.calls, now)
	err := f.err
	f.mu.Unlock()
	if f.sig != nil {
		select {
		case f.sig <- struct{}{}:
		default:
		}
	}
	return err
}

func (f *fakeSessionPurger) snapshot() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.calls...)
}

func TestRunSessionPurgerPurgesAtStartupAndOnInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeSessionPurger{sig: make(chan struct{}, 16)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSessionPurger(ctx, fake, 10*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	// The first purge happens immediately at startup, before any tick.
	select {
	case <-fake.sig:
	case <-time.After(2 * time.Second):
		t.Fatal("no initial session purge")
	}
	// A second purge follows on the ticker interval.
	select {
	case <-fake.sig:
	case <-time.After(2 * time.Second):
		t.Fatal("no periodic session purge")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session purger did not stop after context cancellation")
	}

	calls := fake.snapshot()
	if len(calls) < 2 {
		t.Fatalf("purge calls = %d, want at least 2", len(calls))
	}
	if calls[0] <= 0 {
		t.Fatalf("purge timestamp = %d, want current epoch millis", calls[0])
	}

	// After cancellation the loop exits and performs no further purges.
	time.Sleep(30 * time.Millisecond)
	if after := len(fake.snapshot()); after != len(calls) {
		t.Fatalf("purger kept running after cancel: calls %d -> %d", len(calls), after)
	}
}

func TestRunSessionPurgerLogsErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeSessionPurger{err: errors.New("database is locked"), sig: make(chan struct{}, 16)}
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSessionPurger(ctx, fake, time.Hour, slog.New(slog.NewTextHandler(&buf, nil)))
	}()

	select {
	case <-fake.sig:
	case <-time.After(2 * time.Second):
		t.Fatal("no initial session purge")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session purger did not stop")
	}
	if !strings.Contains(buf.String(), "purge expired sessions failed") ||
		!strings.Contains(buf.String(), "database is locked") {
		t.Fatalf("purge error was not logged: %s", buf.String())
	}
}

func TestRunSessionPurgerNoOpsWithoutRepoOrInterval(t *testing.T) {
	runSessionPurger(context.Background(), nil, time.Millisecond, nil)
	fake := &fakeSessionPurger{}
	runSessionPurger(context.Background(), fake, 0, nil)
	if calls := fake.snapshot(); len(calls) != 0 {
		t.Fatalf("invalid interval still purged: %v", calls)
	}
}

type fakeAdminAuditPurger struct {
	mu       sync.Mutex
	cutoffs  []int64
	err      error
	sig      chan struct{}
	affected int64
}

func (f *fakeAdminAuditPurger) DeleteAdminAuditBefore(_ context.Context, cutoffMillis int64) (int64, error) {
	f.mu.Lock()
	f.cutoffs = append(f.cutoffs, cutoffMillis)
	err := f.err
	removed := f.affected
	f.mu.Unlock()
	if f.sig != nil {
		select {
		case f.sig <- struct{}{}:
		default:
		}
	}
	return removed, err
}

func TestRunAdminAuditPurgerPurgesAtStartupAndOnInterval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeAdminAuditPurger{sig: make(chan struct{}, 16)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runAdminAuditPurger(ctx, fake, 30, 10*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	select {
	case <-fake.sig:
	case <-time.After(2 * time.Second):
		t.Fatal("no initial admin audit purge")
	}
	select {
	case <-fake.sig:
	case <-time.After(2 * time.Second):
		t.Fatal("no periodic admin audit purge")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("admin audit purger did not stop after context cancellation")
	}
	fake.mu.Lock()
	cutoffs := append([]int64(nil), fake.cutoffs...)
	fake.mu.Unlock()
	if len(cutoffs) < 2 {
		t.Fatalf("purge calls = %d, want at least 2", len(cutoffs))
	}
	if cutoffs[0] <= 0 {
		t.Fatalf("cutoff = %d, want current epoch millis", cutoffs[0])
	}
}

func TestRunAdminAuditPurgerLogsErrorsAndNoOpsWhenDisabled(t *testing.T) {
	// days <= 0 or nil repo must be a no-op without touching the store.
	runAdminAuditPurger(context.Background(), nil, 30, time.Hour, nil)
	fake := &fakeAdminAuditPurger{}
	runAdminAuditPurger(context.Background(), fake, 0, time.Hour, nil)
	fake.mu.Lock()
	calls := len(fake.cutoffs)
	fake.mu.Unlock()
	if calls != 0 {
		t.Fatalf("disabled purger still ran: %d calls", calls)
	}

	// Errors are logged as warnings, not fatal.
	ctx, cancel := context.WithCancel(context.Background())
	failing := &fakeAdminAuditPurger{err: errors.New("database is locked"), sig: make(chan struct{}, 16)}
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		runAdminAuditPurger(ctx, failing, 7, time.Hour, slog.New(slog.NewTextHandler(&buf, nil)))
	}()
	select {
	case <-failing.sig:
	case <-time.After(2 * time.Second):
		t.Fatal("no initial admin audit purge")
	}
	cancel()
	<-done
	if !strings.Contains(buf.String(), "admin audit retention purge failed") {
		t.Fatalf("purge error was not logged: %s", buf.String())
	}
}

func TestAdminServerHasWriteTimeoutAboveRetryTimeout(t *testing.T) {
	server := newAdminServer("127.0.0.1:0", http.NotFoundHandler())
	if server.ReadTimeout != 10*time.Second {
		t.Fatalf("ReadTimeout = %v, want 10s", server.ReadTimeout)
	}
	if server.ReadHeaderTimeout <= 0 || server.IdleTimeout <= 0 {
		t.Fatalf("missing read header or idle timeout: %+v", server)
	}
	if server.WriteTimeout != adminWriteTimeout {
		t.Fatalf("WriteTimeout = %v, want %v", server.WriteTimeout, adminWriteTimeout)
	}
	// Must exceed the 30s HTTPRetryer client timeout.
	if server.WriteTimeout <= 30*time.Second {
		t.Fatalf("WriteTimeout = %v must exceed the 30s retry timeout", server.WriteTimeout)
	}
}
