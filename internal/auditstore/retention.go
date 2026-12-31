package auditstore

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

const (
	defaultRetentionInterval = 24 * time.Hour
	minRetentionInterval     = 5 * time.Minute
	defaultRetentionBatch    = 500
)

// RetentionConfig controls the esb_call_log retention/archive job.
// The zero value is disabled and never deletes data.
type RetentionConfig struct {
	// Days is the retention window in days. Values <= 0 disable the job.
	Days int
	// ClaimDays is the retention window in days for completed
	// (claim_status='OK') esb_request_claim rows. Values <= 0 keep claim
	// rows forever; PENDING/failed claims are handled by ReapStaleClaims.
	ClaimDays int
	// Interval between runs. Defaults to 24h and is clamped to >= 5m.
	Interval time.Duration
	// ArchiveDir receives JSONL export files. Empty disables archiving.
	ArchiveDir string
	// Delete removes rows only after a verified archive (or explicit opt-out).
	Delete bool
	// AllowNoArchive permits deletion without archiving when ArchiveDir is empty.
	// It only takes effect together with Delete=true.
	AllowNoArchive bool
	// BatchSize bounds rows selected/deleted per batch (default 500, max 5000).
	BatchSize int
}

// RetentionConfigFromEnv reads the ESB_AUDIT_RETENTION_* environment variables.
func RetentionConfigFromEnv() RetentionConfig {
	return RetentionConfig{
		Days:           envIntDefault("ESB_AUDIT_RETENTION_DAYS", 0),
		ClaimDays:      envIntDefault("ESB_CLAIM_RETENTION_DAYS", 0),
		Interval:       envDurationDefault("ESB_AUDIT_RETENTION_INTERVAL", defaultRetentionInterval),
		ArchiveDir:     strings.TrimSpace(os.Getenv("ESB_AUDIT_ARCHIVE_DIR")),
		Delete:         envBoolDefault("ESB_AUDIT_RETENTION_DELETE", false),
		AllowNoArchive: envBoolDefault("ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE", false),
		BatchSize:      defaultRetentionBatch,
	}
}

func envIntDefault(key string, fallback int) int {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			return v
		}
	}
	return fallback
}

func envBoolDefault(key string, fallback bool) bool {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if v, err := strconv.ParseBool(raw); err == nil {
			return v
		}
	}
	return fallback
}

func envDurationDefault(key string, fallback time.Duration) time.Duration {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if v, err := time.ParseDuration(raw); err == nil {
			return v
		}
	}
	return fallback
}

func (c RetentionConfig) withDefaults() RetentionConfig {
	if c.Interval <= 0 {
		c.Interval = defaultRetentionInterval
	}
	if c.Interval < minRetentionInterval {
		c.Interval = minRetentionInterval
	}
	if c.BatchSize <= 0 {
		c.BatchSize = defaultRetentionBatch
	}
	if c.BatchSize > 5000 {
		c.BatchSize = 5000
	}
	c.ArchiveDir = strings.TrimSpace(c.ArchiveDir)
	return c
}

// Enabled reports whether the retention job itself is enabled.
func (c RetentionConfig) Enabled() bool { return c.Days > 0 }

// ClaimEnabled reports whether completed-claim retention is enabled.
func (c RetentionConfig) ClaimEnabled() bool { return c.ClaimDays > 0 }

// RetentionStats summarizes one run of the retention job.
type RetentionStats struct {
	Skipped      bool // another run held the in-process lock
	Refused      bool // safety policy refused deletion/archiving
	ArchivedRows int
	DeletedRows  int
	Files        []string
	Duration     time.Duration
}

// RetentionJob archives (and optionally deletes) expired esb_call_log rows.
type RetentionJob struct {
	db     *sql.DB
	cfg    RetentionConfig
	logger *slog.Logger
	mu     sync.Mutex

	now           func() time.Time
	verifyArchive func(path string, expected int) error
}

// NewRetentionJob builds a retention job on top of an existing *sql.DB.
func NewRetentionJob(db *sql.DB, cfg RetentionConfig, logger *slog.Logger) *RetentionJob {
	if logger == nil {
		logger = slog.Default()
	}
	return &RetentionJob{
		db: db, cfg: cfg.withDefaults(), logger: logger,
		now: time.Now, verifyArchive: verifyArchiveFile,
	}
}

// NewStoreRetentionJob builds a retention job backed by a MySQLStore.
func NewStoreRetentionJob(store *MySQLStore, cfg RetentionConfig, logger *slog.Logger) *RetentionJob {
	if store == nil {
		return NewRetentionJob(nil, cfg, logger)
	}
	return NewRetentionJob(store.db, cfg, logger)
}

// Run executes one run on startup and then on every interval tick until ctx
// is cancelled. It is safe to call on a disabled job (no-op).
func (j *RetentionJob) Run(ctx context.Context) {
	if j == nil || j.db == nil || (!j.cfg.Enabled() && !j.cfg.ClaimEnabled()) {
		return
	}
	j.logger.Info("audit retention job started",
		"days", j.cfg.Days, "interval", j.cfg.Interval.String(),
		"archive_dir", j.cfg.ArchiveDir, "delete", j.cfg.Delete,
		"allow_no_archive", j.cfg.AllowNoArchive, "claim_days", j.cfg.ClaimDays)
	if ctx.Err() != nil {
		return
	}
	j.RunOnce(ctx)
	j.runClaimRetention(ctx)
	ticker := time.NewTicker(j.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			j.logger.Info("audit retention job stopped")
			return
		case <-ticker.C:
			j.RunOnce(ctx)
			j.runClaimRetention(ctx)
		}
	}
}

// deleteAllowed enforces the default-safe deletion policy.
func (j *RetentionJob) deleteAllowed() bool {
	if !j.cfg.Delete {
		return false
	}
	if j.cfg.ArchiveDir != "" {
		return true
	}
	return j.cfg.AllowNoArchive
}

// RunOnce performs at most one retention pass, protected by TryLock so a
// slow previous run is never overlapped.
func (j *RetentionJob) RunOnce(ctx context.Context) RetentionStats {
	started := j.now()
	stats := RetentionStats{}
	if j == nil || j.db == nil || (!j.cfg.Enabled() && !j.cfg.ClaimEnabled()) {
		return stats
	}
	if !j.mu.TryLock() {
		stats.Skipped = true
		j.logger.Warn("audit retention run skipped: previous run still in progress")
		return stats
	}
	defer j.mu.Unlock()

	// The call-log pass only runs when call-log retention is enabled: with
	// Days <= 0 the cutoff would degenerate to "now" and treat every row as
	// expired. Claim-only deployments therefore skip straight to the claim
	// pass at the end of RunOnce.
	if j.cfg.Enabled() {
		stats = j.runCallLogRetention(ctx, started)
	}
	j.runClaimRetention(ctx)
	return stats
}

// runCallLogRetention performs one archive/delete pass over expired
// esb_call_log rows. Caller must hold j.mu.
func (j *RetentionJob) runCallLogRetention(ctx context.Context, started time.Time) RetentionStats {
	stats := RetentionStats{}
	if j.cfg.Delete && j.cfg.ArchiveDir == "" && !j.cfg.AllowNoArchive {
		stats.Refused = true
		stats.Duration = j.now().Sub(started)
		j.logger.Error("audit retention refused to delete: ESB_AUDIT_ARCHIVE_DIR is empty and ESB_AUDIT_RETENTION_ALLOW_NO_ARCHIVE is not true; no data deleted",
			"delete", j.cfg.Delete, "allow_no_archive", j.cfg.AllowNoArchive)
		return stats
	}
	if j.cfg.ArchiveDir == "" && !j.cfg.Delete {
		stats.Refused = true
		stats.Duration = j.now().Sub(started)
		j.logger.Warn("audit retention idle: ESB_AUDIT_ARCHIVE_DIR is empty and delete is disabled; configure an archive directory to export expired rows")
		return stats
	}

	cutoff := j.now().UTC().AddDate(0, 0, -j.cfg.Days)
	lastID := int64(0)
	archiveSeq := 0
	var archivedTotal, deletedTotal int64
	files := make([]string, 0)

	for ctx.Err() == nil {
		items, err := j.selectBatch(ctx, cutoff, lastID)
		if err != nil {
			j.logger.Error("audit retention select batch failed", "error", err, "last_id", lastID)
			break
		}
		if len(items) == 0 {
			break
		}
		batchMaxID := items[len(items)-1].ID

		var archivePath string
		if j.cfg.ArchiveDir != "" {
			archiveSeq++
			archivePath, err = j.writeArchive(items, cutoff, archiveSeq)
			if err != nil {
				j.logger.Error("audit retention archive write failed; batch kept in database",
					"archive_file", archivePath, "batch_rows", len(items), "error", err)
				break
			}
			if err := j.verifyArchive(archivePath, len(items)); err != nil {
				j.logger.Error("audit retention archive verification failed; batch kept in database",
					"archive_file", archivePath, "expected_rows", len(items), "error", err)
				break
			}
			archivedTotal += int64(len(items))
			files = append(files, archivePath)
		}

		batchDeleted := int64(0)
		if j.deleteAllowed() {
			deleted, err := j.deleteByIDs(ctx, items)
			if err != nil {
				j.logger.Error("audit retention delete failed; remaining rows kept",
					"archive_file", archivePath, "batch_rows", len(items), "deleted", deleted, "error", err)
				break
			}
			batchDeleted = deleted
			deletedTotal += batchDeleted
			if batchDeleted != int64(len(items)) {
				j.logger.Warn("audit retention delete affected fewer rows than exported",
					"archive_file", archivePath, "exported_rows", len(items), "deleted_rows", batchDeleted)
			}
		}
		lastID = batchMaxID
		j.logger.Info("audit retention batch processed",
			"archive_file", archivePath, "exported", len(items), "archived_total", archivedTotal,
			"deleted", batchDeleted, "deleted_total", deletedTotal)
		if len(items) < j.cfg.BatchSize {
			break
		}
	}

	stats.ArchivedRows = int(archivedTotal)
	stats.DeletedRows = int(deletedTotal)
	stats.Files = files
	stats.Duration = j.now().Sub(started)
	j.logger.Info("audit retention run finished",
		"archive_dir", j.cfg.ArchiveDir, "archive_files", len(files), "last_archive_file", lastString(files),
		"exported", stats.ArchivedRows, "deleted", stats.DeletedRows, "duration_ms", stats.Duration.Milliseconds())
	return stats
}

func lastString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}

func (j *RetentionJob) selectBatch(ctx context.Context, cutoff time.Time, afterID int64) ([]esb.CallLog, error) {
	rows, err := j.db.QueryContext(ctx,
		callLogSelect+" WHERE created_at < ? AND id > ? ORDER BY id ASC LIMIT ?",
		cutoff, afterID, j.cfg.BatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]esb.CallLog, 0, j.cfg.BatchSize)
	for rows.Next() {
		call, err := scanCallLog(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *call)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// writeArchive writes one JSONL batch, flushes and fsyncs before closing.
func (j *RetentionJob) writeArchive(items []esb.CallLog, cutoff time.Time, seq int) (string, error) {
	if err := os.MkdirAll(j.cfg.ArchiveDir, 0o700); err != nil {
		return "", fmt.Errorf("create archive dir: %w", err)
	}
	stamp := cutoff.Format("20060102")
	var path string
	var file *os.File
	for attempt := 0; attempt < 10000; attempt++ {
		name := fmt.Sprintf("esb_call_log-%s-%06d.jsonl", stamp, seq+attempt)
		candidate := filepath.Join(j.cfg.ArchiveDir, name)
		f, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return candidate, err
		}
		path, file = candidate, f
		break
	}
	if file == nil {
		return "", errors.New("could not allocate unique archive file name")
	}

	buf := bufio.NewWriterSize(file, 64*1024)
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	var writeErr error
	for i := range items {
		if err := enc.Encode(&items[i]); err != nil {
			writeErr = err
			break
		}
	}
	if writeErr == nil {
		writeErr = buf.Flush()
	}
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if closeErr := file.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		_ = os.Remove(path)
		return path, writeErr
	}
	return path, nil
}

// verifyArchiveFile reopens a closed archive, parses every JSONL line and
// checks the record count. Deletion is only permitted after this succeeds.
func verifyArchiveFile(path string, expected int) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	count := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry esb.CallLog
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return fmt.Errorf("line %d is not valid CallLog JSON: %w", count+1, err)
		}
		count++
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if count != expected {
		return fmt.Errorf("archive row count %d does not match exported %d", count, expected)
	}
	return nil
}

func (j *RetentionJob) deleteByIDs(ctx context.Context, items []esb.CallLog) (int64, error) {
	placeholders := make([]string, len(items))
	args := make([]any, len(items))
	for i, item := range items {
		placeholders[i] = "?"
		args[i] = item.ID
	}
	result, err := j.db.ExecContext(ctx,
		"DELETE FROM esb_call_log WHERE id IN ("+strings.Join(placeholders, ", ")+")", args...)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// runClaimRetention deletes completed esb_request_claim rows (the successful
// idempotency records with claim_status='OK') older than the configured
// claim retention window. Unlike the esb_call_log pipeline it never archives:
// a successful claim carries no payload worth re-exporting, so the rows are
// batch-deleted directly by their composite (system_code, request_id) key.
// PENDING and failed claims are intentionally untouched; ReapStaleClaims
// already reclaims rows leaked by crashed workers. Failures log and keep the
// remaining rows for the next run.
func (j *RetentionJob) runClaimRetention(ctx context.Context) {
	if j == nil || j.db == nil || !j.cfg.ClaimEnabled() {
		return
	}
	started := j.now()
	cutoffMillis := j.now().UTC().AddDate(0, 0, -j.cfg.ClaimDays).UnixMilli()
	var total int64
	for ctx.Err() == nil {
		batch, err := j.selectClaimBatch(ctx, cutoffMillis)
		if err != nil {
			j.logger.Error("claim retention select batch failed", "error", err)
			break
		}
		if len(batch) == 0 {
			break
		}
		deleted, err := j.deleteClaimBatch(ctx, batch)
		if err != nil {
			j.logger.Error("claim retention delete failed; remaining rows kept",
				"batch_rows", len(batch), "deleted", deleted, "error", err)
			break
		}
		total += deleted
		if len(batch) < j.cfg.BatchSize {
			break
		}
	}
	j.logger.Info("claim retention run finished",
		"claim_days", j.cfg.ClaimDays, "deleted", total,
		"duration_ms", j.now().Sub(started).Milliseconds())
}

// selectClaimBatch returns one page of expired completed claims ordered by
// their composite primary key.
func (j *RetentionJob) selectClaimBatch(ctx context.Context, cutoffMillis int64) ([][2]string, error) {
	rows, err := j.db.QueryContext(ctx,
		`SELECT system_code, request_id FROM esb_request_claim
		 WHERE claim_status = 'OK' AND updated_at < ?
		 ORDER BY system_code ASC, request_id ASC LIMIT ?`,
		cutoffMillis, j.cfg.BatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batch := make([][2]string, 0, j.cfg.BatchSize)
	for rows.Next() {
		var systemCode, requestID string
		if err := rows.Scan(&systemCode, &requestID); err != nil {
			return nil, fmt.Errorf("scan claim retention row: %w", err)
		}
		batch = append(batch, [2]string{systemCode, requestID})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return batch, nil
}

// deleteClaimBatch removes one batch of claims via a composite-key IN clause;
// MySQL row constructors keep the (system_code, request_id) pairs exact.
func (j *RetentionJob) deleteClaimBatch(ctx context.Context, batch [][2]string) (int64, error) {
	placeholders := make([]string, len(batch))
	args := make([]any, 0, len(batch)*2)
	for i, key := range batch {
		placeholders[i] = "(?, ?)"
		args = append(args, key[0], key[1])
	}
	result, err := j.db.ExecContext(ctx,
		"DELETE FROM esb_request_claim WHERE (system_code, request_id) IN ("+strings.Join(placeholders, ", ")+")",
		args...)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}
