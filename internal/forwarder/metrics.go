package forwarder

import (
	"expvar"
	"strconv"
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

func attemptLabel(attempt int32) string {
	return strconv.FormatInt(int64(attempt)+1, 10)
}
