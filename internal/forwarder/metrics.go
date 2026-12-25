package forwarder

import (
	"expvar"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/openesb/forwardmq/pkg/contract"
)

var (
	metricsOnce  sync.Once
	metricsMu    sync.Mutex
	forwardTotal *expvar.Map
	forwardTime  *expvar.Map
	retryTotal   *expvar.Map
	dlqTotal     *expvar.Map
)

func initMetrics() {
	metricsOnce.Do(func() {
		forwardTotal = newMetricMap(contract.MetricForwardTotal)
		forwardTime = newMetricMap(contract.MetricForwardDuration)
		retryTotal = newMetricMap(contract.MetricRetryTotal)
		dlqTotal = newMetricMap(contract.MetricDLQTotal)
	})
}

func newMetricMap(name string) *expvar.Map {
	if existing := expvar.Get(name); existing != nil {
		if metric, ok := existing.(*expvar.Map); ok {
			return metric
		}
		panic("expvar metric name is already registered: " + name)
	}
	metric := new(expvar.Map)
	metric.Init()
	expvar.Publish(name, metric)
	return metric
}

func addMetric(metric *expvar.Map, key string, delta int64) {
	metricsMu.Lock()
	defer metricsMu.Unlock()
	value, ok := metric.Get(key).(*expvar.Int)
	if !ok {
		value = new(expvar.Int)
		metric.Set(key, value)
	}
	value.Add(delta)
}

func addDuration(target string, seconds float64) {
	metricsMu.Lock()
	defer metricsMu.Unlock()
	value, ok := forwardTime.Get(target).(*expvar.Float)
	if !ok {
		value = new(expvar.Float)
		forwardTime.Set(target, value)
	}
	value.Add(seconds)
}

func recordForward(target, code string, durationSeconds float64) {
	initMetrics()
	addMetric(forwardTotal, target+"|"+code, 1)
	addDuration(target, durationSeconds)
}

func recordRetry(target string) {
	initMetrics()
	addMetric(retryTotal, target, 1)
}

func recordDLQ(reason string) {
	initMetrics()
	addMetric(dlqTotal, reason, 1)
}

func WritePrometheus(w io.Writer) error {
	initMetrics()
	metricsMu.Lock()
	defer metricsMu.Unlock()

	if err := writeCounterMap(w, contract.MetricForwardTotal, "target", "code", forwardTotal, "|"); err != nil {
		return err
	}
	if err := writeDurationSummary(w); err != nil {
		return err
	}
	if err := writeCounterMap(w, contract.MetricRetryTotal, "target", "", retryTotal, ""); err != nil {
		return err
	}
	return writeCounterMap(w, contract.MetricDLQTotal, "reason", "", dlqTotal, "")
}

func writeDurationSummary(w io.Writer) error {
	if _, err := fmt.Fprintf(w, "# TYPE %s summary\n", contract.MetricForwardDuration); err != nil {
		return err
	}
	if err := writeFloatMap(w, contract.MetricForwardDuration+"_sum", "target", forwardTime); err != nil {
		return err
	}
	counts := make(map[string]int64)
	forwardTotal.Do(func(item expvar.KeyValue) {
		index := strings.LastIndex(item.Key, "|")
		if index < 0 {
			return
		}
		count, err := strconv.ParseInt(item.Value.String(), 10, 64)
		if err == nil {
			counts[item.Key[:index]] += count
		}
	})
	targets := make([]string, 0, len(counts))
	for target := range counts {
		targets = append(targets, target)
	}
	sort.Strings(targets)
	for _, target := range targets {
		if _, err := fmt.Fprintf(w, "%s_count{target=\"%s\"} %d\n",
			contract.MetricForwardDuration, escapeLabel(target), counts[target]); err != nil {
			return err
		}
	}
	return nil
}

func writeCounterMap(w io.Writer, name, firstLabel, secondLabel string, metric *expvar.Map, separator string) error {
	if _, err := fmt.Fprintf(w, "# TYPE %s counter\n", name); err != nil {
		return err
	}
	values := make(map[string]int64)
	metric.Do(func(item expvar.KeyValue) {
		count, err := strconv.ParseInt(item.Value.String(), 10, 64)
		if err == nil {
			values[item.Key] = count
		}
	})
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		labels := firstLabel + `="` + escapeLabel(key) + `"`
		if separator != "" {
			index := strings.LastIndex(key, separator)
			if index < 0 {
				continue
			}
			labels = firstLabel + `="` + escapeLabel(key[:index]) +
				`",` + secondLabel + `="` + escapeLabel(key[index+len(separator):]) + `"`
		}
		if _, err := fmt.Fprintf(w, "%s{%s} %d\n", name, labels, values[key]); err != nil {
			return err
		}
	}
	return nil
}

func writeFloatMap(w io.Writer, name, label string, metric *expvar.Map) error {
	values := make(map[string]float64)
	metric.Do(func(item expvar.KeyValue) {
		seconds, err := strconv.ParseFloat(item.Value.String(), 64)
		if err == nil {
			values[item.Key] = seconds
		}
	})
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, err := fmt.Fprintf(w, "%s{%s=\"%s\"} %g\n",
			name, label, escapeLabel(key), values[key]); err != nil {
			return err
		}
	}
	return nil
}

func escapeLabel(value string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`).Replace(value)
}

func attemptLabel(attempt int32) string {
	return strconv.FormatInt(int64(attempt)+1, 10)
}
