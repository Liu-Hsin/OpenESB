package syncproxy

import (
	"bytes"
	"strings"
	"testing"
)

func TestWritePrometheusEmitsDeterministicEscapedMetrics(t *testing.T) {
	recordForward("system\\name\"\nline", "service", "OK", 1.25)
	recordReject("bad\"\\\ncode")
	recordAuditError()
	recordRetry()

	var first, second bytes.Buffer
	if err := WritePrometheus(&first); err != nil {
		t.Fatal(err)
	}
	if err := WritePrometheus(&second); err != nil {
		t.Fatal(err)
	}
	if first.String() != second.String() {
		t.Fatal("metrics output is not deterministic")
	}
	output := first.String()
	for _, expected := range []string{
		`# TYPE esb_forward_total counter`,
		`esb_forward_total{system="system\\name\"\nline",service="service",status="OK"} 1`,
		`# TYPE esb_forward_duration_seconds summary`,
		`esb_forward_duration_seconds_sum{system="system\\name\"\nline",service="service"} 1.25`,
		`esb_forward_duration_seconds_count{system="system\\name\"\nline",service="service"} 1`,
		`# TYPE esb_reject_total counter`,
		`esb_reject_total{code="bad\"\\\ncode"} 1`,
		`# TYPE esb_audit_error_total counter`,
		`esb_audit_error_total `,
		`# TYPE esb_retry_total counter`,
		`esb_retry_total `,
		`# TYPE esb_audit_disabled gauge`,
		`esb_audit_disabled `,
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("metrics output missing %q:\n%s", expected, output)
		}
	}
}

func TestWritePrometheusEmitsDedupFallbackTotalWhenSourceSet(t *testing.T) {
	t.Cleanup(func() { SetDedupFallbackSource(nil) })

	SetDedupFallbackSource(func() int64 { return 0 })
	var out bytes.Buffer
	if err := WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "# TYPE esb_dedup_fallback_total counter\nesb_dedup_fallback_total 0\n") {
		t.Fatalf("metrics output missing zero dedup fallback counter:\n%s", out.String())
	}

	SetDedupFallbackSource(func() int64 { return 7 })
	out.Reset()
	if err := WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "esb_dedup_fallback_total 7\n") {
		t.Fatalf("metrics output missing dedup fallback counter:\n%s", out.String())
	}

	SetDedupFallbackSource(nil)
	out.Reset()
	if err := WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "esb_dedup_fallback_total") {
		t.Fatalf("unset source must not emit dedup fallback counter:\n%s", out.String())
	}
}
