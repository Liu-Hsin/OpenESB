package forwarder

import (
	"bytes"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/contract"
)

func TestWritePrometheusIncludesDeliveryRetryAndDLQMetrics(t *testing.T) {
	recordForward(`worker"pool`, "2xx", 0.25)
	recordRetry("metrics-test-worker")
	recordDLQ("metrics_test_reason")

	var output bytes.Buffer
	if err := WritePrometheus(&output); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`fmq_forward_total{target="worker\"pool",code="2xx"} `,
		`fmq_forward_duration_seconds_sum{target="worker\"pool"} `,
		`fmq_forward_duration_seconds_count{target="worker\"pool"} `,
		`fmq_retry_total{target="metrics-test-worker"} `,
		`fmq_dlq_total{reason="metrics_test_reason"} `,
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("metrics output missing %q:\n%s", want, output.String())
		}
	}
	if !strings.Contains(output.String(), "# TYPE "+contract.MetricForwardTotal+" counter") ||
		!strings.Contains(output.String(), "# TYPE "+contract.MetricForwardDuration+" summary") {
		t.Errorf("Prometheus metric types are missing:\n%s", output.String())
	}
}
