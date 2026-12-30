package syncproxy

import (
	"encoding/json"
	"expvar"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var (
	metricOnce          sync.Once
	metricMu            sync.Mutex
	forwardCount        *expvar.Map
	forwardTime         *expvar.Map
	rejectCount         *expvar.Map
	auditErrors         *expvar.Int
	retryCount          *expvar.Int
	auditDisabled       *expvar.Int
	dedupFallbackSource func() int64
	forwardCountSeries  sync.Map
	forwardTimeSeries   sync.Map
)

func initMetrics() {
	metricOnce.Do(func() {
		forwardCount = metricMap("esb_forward_total")
		forwardTime = metricMap("esb_forward_duration_seconds")
		rejectCount = metricMap("esb_reject_total")
		auditErrors = metricInt("esb_audit_error_total")
		retryCount = metricInt("esb_retry_total")
		auditDisabled = metricInt("esb_audit_disabled")
	})
}

// SetAuditDisabled publishes whether this proxy instance is running with
// auditing explicitly degraded (1 = no async audit writer configured).
func SetAuditDisabled(disabled bool) {
	initMetrics()
	value := int64(0)
	if disabled {
		value = 1
	}
	metricMu.Lock()
	defer metricMu.Unlock()
	auditDisabled.Set(value)
}

// AuditDisabled reports the last published audit degradation state.
func AuditDisabled() bool {
	initMetrics()
	metricMu.Lock()
	defer metricMu.Unlock()
	return auditDisabled.Value() != 0
}

// SetDedupFallbackSource registers a provider for the number of shared dedup
// lookups that failed open, surfaced as esb_dedup_fallback_total in
// WritePrometheus. Passing nil stops emitting the metric. The provider is
// called while metrics are written, so it must not call back into the metric
// helpers of this package.
func SetDedupFallbackSource(fn func() int64) {
	initMetrics()
	metricMu.Lock()
	defer metricMu.Unlock()
	dedupFallbackSource = fn
}

func metricMap(name string) *expvar.Map {
	if existing := expvar.Get(name); existing != nil {
		if result, ok := existing.(*expvar.Map); ok {
			return result
		}
		panic("metric name already registered: " + name)
	}
	result := new(expvar.Map)
	result.Init()
	expvar.Publish(name, result)
	return result
}

func metricInt(name string) *expvar.Int {
	if existing := expvar.Get(name); existing != nil {
		if result, ok := existing.(*expvar.Int); ok {
			return result
		}
		panic("metric name already registered: " + name)
	}
	result := new(expvar.Int)
	expvar.Publish(name, result)
	return result
}

func addMetricValue(target *expvar.Map, key string, amount int64) {
	metricMu.Lock()
	defer metricMu.Unlock()
	addMetricValueLocked(target, key, amount)
}

func addMetricValueLocked(target *expvar.Map, key string, amount int64) {
	value, ok := target.Get(key).(*expvar.Int)
	if !ok {
		value = new(expvar.Int)
		target.Set(key, value)
	}
	value.Add(amount)
}

type forwardCountKey struct {
	system  string
	service string
	status  string
}

type forwardTimeKey struct {
	system  string
	service string
}

func recordForward(system, service, status string, seconds float64) {
	initMetrics()
	ck := forwardCountKey{system: system, service: service, status: status}
	tk := forwardTimeKey{system: system, service: service}
	countPtr, countOK := forwardCountSeries.Load(ck)
	timePtr, timeOK := forwardTimeSeries.Load(tk)
	if countOK && timeOK {
		countPtr.(*expvar.Int).Add(1)
		timePtr.(*expvar.Float).Add(seconds)
		return
	}

	metricMu.Lock()
	cVal, ok := forwardCountSeries.Load(ck)
	if !ok {
		key := metricKey(system, service, status)
		if existing, ok := forwardCount.Get(key).(*expvar.Int); ok {
			cVal = existing
		} else {
			created := new(expvar.Int)
			forwardCount.Set(key, created)
			cVal = created
		}
		forwardCountSeries.Store(ck, cVal)
	}
	tVal, ok := forwardTimeSeries.Load(tk)
	if !ok {
		durationKey := metricKey(system, service)
		if existing, ok := forwardTime.Get(durationKey).(*expvar.Float); ok {
			tVal = existing
		} else {
			created := new(expvar.Float)
			forwardTime.Set(durationKey, created)
			tVal = created
		}
		forwardTimeSeries.Store(tk, tVal)
	}
	metricMu.Unlock()

	cVal.(*expvar.Int).Add(1)
	tVal.(*expvar.Float).Add(seconds)
}

func recordReject(code string) {
	initMetrics()
	addMetricValue(rejectCount, code, 1)
}

func recordAuditError() {
	initMetrics()
	metricMu.Lock()
	defer metricMu.Unlock()
	auditErrors.Add(1)
}

func recordRetry() {
	initMetrics()
	metricMu.Lock()
	defer metricMu.Unlock()
	retryCount.Add(1)
}

func metricKey(labels ...string) string {
	encoded, _ := json.Marshal(labels)
	return string(encoded)
}

// WritePrometheus writes the syncproxy counters and forwarding duration summary
// in Prometheus text exposition format.
func WritePrometheus(w io.Writer) error {
	initMetrics()
	metricMu.Lock()
	defer metricMu.Unlock()

	forward := snapshotCounters(forwardCount)
	durations := snapshotDurations(forwardTime)
	rejects := snapshotCounters(rejectCount)
	counts := make(map[string]int64)
	for key, value := range forward {
		labels, err := decodeMetricKey(key, 3)
		if err != nil {
			continue
		}
		counts[metricKey(labels[0], labels[1])] += value
	}

	if _, err := fmt.Fprintln(w, "# TYPE esb_forward_total counter"); err != nil {
		return err
	}
	for _, key := range sortedKeys(forward) {
		labels, err := decodeMetricKey(key, 3)
		if err != nil {
			continue
		}
		if _, err := fmt.Fprintf(w, "esb_forward_total{system=\"%s\",service=\"%s\",status=\"%s\"} %d\n",
			escapePrometheusLabel(labels[0]), escapePrometheusLabel(labels[1]),
			escapePrometheusLabel(labels[2]), forward[key]); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintln(w, "# TYPE esb_forward_duration_seconds summary"); err != nil {
		return err
	}
	for _, key := range sortedKeys(durations) {
		labels, err := decodeMetricKey(key, 2)
		if err != nil {
			continue
		}
		labelSet := fmt.Sprintf("{system=\"%s\",service=\"%s\"}",
			escapePrometheusLabel(labels[0]), escapePrometheusLabel(labels[1]))
		if _, err := fmt.Fprintf(w, "esb_forward_duration_seconds_sum%s %s\n",
			labelSet, strconv.FormatFloat(durations[key], 'g', -1, 64)); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "esb_forward_duration_seconds_count%s %d\n",
			labelSet, counts[key]); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintln(w, "# TYPE esb_reject_total counter"); err != nil {
		return err
	}
	for _, code := range sortedKeys(rejects) {
		if _, err := fmt.Fprintf(w, "esb_reject_total{code=\"%s\"} %d\n",
			escapePrometheusLabel(code), rejects[code]); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(w, "# TYPE esb_audit_error_total counter"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "esb_audit_error_total %d\n", auditErrors.Value()); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "# TYPE esb_retry_total counter"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "esb_retry_total %d\n", retryCount.Value()); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "# TYPE esb_otel_export_failure_total counter"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "esb_otel_export_failure_total %d\n", ExportFailureCount()); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "# TYPE esb_otel_dropped_spans_total counter"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "esb_otel_dropped_spans_total %d\n", DroppedSpanCount()); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "# TYPE esb_audit_disabled gauge"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "esb_audit_disabled %d\n", auditDisabled.Value()); err != nil {
		return err
	}
	if dedupFallbackSource != nil {
		if _, err := fmt.Fprintln(w, "# TYPE esb_dedup_fallback_total counter"); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "esb_dedup_fallback_total %d\n", dedupFallbackSource()); err != nil {
			return err
		}
	}
	return nil
}

func snapshotCounters(metric *expvar.Map) map[string]int64 {
	values := make(map[string]int64)
	metric.Do(func(item expvar.KeyValue) {
		if value, ok := item.Value.(*expvar.Int); ok {
			values[item.Key] = value.Value()
		}
	})
	return values
}

func snapshotDurations(metric *expvar.Map) map[string]float64 {
	values := make(map[string]float64)
	metric.Do(func(item expvar.KeyValue) {
		if value, ok := item.Value.(*expvar.Float); ok {
			values[item.Key] = value.Value()
		}
	})
	return values
}

func decodeMetricKey(key string, expected int) ([]string, error) {
	var labels []string
	if err := json.Unmarshal([]byte(key), &labels); err != nil {
		return nil, err
	}
	if len(labels) != expected {
		return nil, fmt.Errorf("invalid metric key")
	}
	return labels, nil
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func escapePrometheusLabel(value string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`).Replace(value)
}
