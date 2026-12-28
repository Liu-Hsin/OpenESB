package syncproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/openesb/forwardmq/pkg/esb"
)

const inboundTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"

// resetGlobalOTel restores the no-op global providers after a test.
//
// OTel v1.48+ uses a global delegate: GetTracerProvider/GetTextMapPropagator
// return the delegate itself, so passing that value back to Set* is a no-op
// ("No delegate will be configured"). Explicitly installing no-op providers
// is the only reliable way to keep tests independent of execution order.
func resetGlobalOTel() {
	otel.SetTracerProvider(noop.NewTracerProvider())
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
}

func useTestTracerProvider(t *testing.T, tp trace.TracerProvider) {
	t.Helper()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(resetGlobalOTel)
}

func attributeMap(attrs []attribute.KeyValue) map[string]string {
	out := make(map[string]string, len(attrs))
	for _, attr := range attrs {
		out[string(attr.Key)] = attr.Value.Emit()
	}
	return out
}

func TestTraceConfigFromEnv(t *testing.T) {
	for _, key := range []string{"ESB_OTEL_ENABLED", "ESB_OTEL_ENDPOINT", "ESB_OTEL_SERVICE_NAME", "ESB_OTEL_SAMPLE_RATE"} {
		t.Setenv(key, "")
	}
	def := TraceConfigFromEnv("esb-web")
	if def.Enabled || def.Endpoint != defaultOTLPEndpoint || def.ServiceName != "esb-web" || def.SampleRate != 1.0 {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	t.Setenv("ESB_OTEL_ENABLED", "true")
	t.Setenv("ESB_OTEL_ENDPOINT", "http://collector:4318")
	t.Setenv("ESB_OTEL_SERVICE_NAME", "custom-proxy")
	t.Setenv("ESB_OTEL_SAMPLE_RATE", "0.25")
	got := TraceConfigFromEnv("esb-proxy")
	if !got.Enabled || got.Endpoint != "http://collector:4318" || got.ServiceName != "custom-proxy" || got.SampleRate != 0.25 {
		t.Fatalf("unexpected overrides: %+v", got)
	}
	t.Setenv("ESB_OTEL_SAMPLE_RATE", "2.5")
	if rate := TraceConfigFromEnv("esb-proxy").SampleRate; rate != 1.0 {
		t.Fatalf("rate should clamp to 1.0, got %v", rate)
	}
	t.Setenv("ESB_OTEL_SAMPLE_RATE", "-1")
	if rate := TraceConfigFromEnv("esb-proxy").SampleRate; rate != 0 {
		t.Fatalf("rate should clamp to 0, got %v", rate)
	}
	if got := normalizeOTLPEndpoint("http://127.0.0.1:4318"); got != "http://127.0.0.1:4318/v1/traces" {
		t.Fatalf("normalized endpoint = %q", got)
	}
}

func TestDisabledTracerIsZeroOverheadBypass(t *testing.T) {
	defer resetGlobalOTel()

	t.Setenv("ESB_OTEL_ENABLED", "false")
	tp, err := InitTracer(TraceConfigFromEnv("esb-proxy"))
	if err != nil || tp != nil {
		t.Fatalf("disabled InitTracer = %v, %v; want nil, nil", tp, err)
	}
	inbound := http.Header{"Traceparent": {"00-" + inboundTraceID + "-00f067aa0ba902b7-01"}}
	ctx := ExtractTraceContext(context.Background(), inbound)
	ctx, span := StartServiceSpan(ctx, "A", "req-1", "SVC")
	defer span.End()
	if TraceIDFromContext(ctx) != "" {
		t.Fatalf("disabled trace should have empty trace ID, got %q", TraceIDFromContext(ctx))
	}
	outbound := make(http.Header)
	InjectTraceHeaders(ctx, outbound)
	if outbound.Get("Traceparent") != "" || outbound.Get("Tracestate") != "" {
		t.Fatalf("disabled bypass must not inject trace headers: %v", outbound)
	}
	if err := ShutdownTracer(context.Background(), tp); err != nil {
		t.Fatalf("nil provider shutdown: %v", err)
	}
}

func TestContextExtractInjectAndSpanAttributes(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	useTestTracerProvider(t, tp)

	inbound := http.Header{
		"Traceparent": {"00-" + inboundTraceID + "-00f067aa0ba902b7-01"},
		"Tracestate":  {"vendor=value"},
	}
	ctx := ExtractTraceContext(context.Background(), inbound)
	ctx, span := StartServiceSpan(ctx, "A", "req-corr-1", "SVC-1")
	SetSpanResult(span, "OK", http.StatusCreated)
	span.End()

	if got := TraceIDFromContext(ctx); got != inboundTraceID {
		t.Fatalf("trace id = %q, want %q", got, inboundTraceID)
	}
	outbound := make(http.Header)
	InjectTraceHeaders(ctx, outbound)
	if !strings.Contains(outbound.Get("Traceparent"), inboundTraceID) {
		t.Fatalf("outbound traceparent missing trace ID: %q", outbound.Get("Traceparent"))
	}
	if outbound.Get("Tracestate") != "vendor=value" {
		t.Fatalf("outbound tracestate = %q", outbound.Get("Tracestate"))
	}

	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("span count = %d, want 1", len(spans))
	}
	got := spans[0]
	if got.Name != "Esb/Service" {
		t.Fatalf("span name = %q", got.Name)
	}
	if got.SpanContext.TraceID().String() != inboundTraceID {
		t.Fatalf("span trace id = %q", got.SpanContext.TraceID().String())
	}
	attrs := attributeMap(got.Attributes)
	for key, want := range map[string]string{
		"esb.request_id":   "req-corr-1",
		"esb.system_code":  "A",
		"esb.service_id":   "SVC-1",
		"esb.outcome":      "OK",
		"http.status_code": "201",
	} {
		if attrs[key] != want {
			t.Fatalf("attribute %s = %q, want %q (all=%v)", key, attrs[key], want, attrs)
		}
	}
}

type failingExporter struct{}

func (failingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	return errors.New("collector unreachable")
}
func (failingExporter) Shutdown(context.Context) error { return nil }

func TestExportFailureIsCountedSilently(t *testing.T) {
	before := ExportFailureCount()
	e := countingExporter{inner: failingExporter{}}
	if err := e.ExportSpans(context.Background(), nil); err != nil {
		t.Fatalf("export error must be swallowed, got %v", err)
	}
	if got := ExportFailureCount(); got != before+1 {
		t.Fatalf("export failure count = %d, want %d", got, before+1)
	}
}

func TestInitTracerExportsToOTLPHTTPCollector(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var bodies []string
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	// Capture the global providers before InitTracer replaces them; restoring
	// afterwards must return to the pre-test no-op propagator, not the
	// TraceContext installed by InitTracer.
	defer resetGlobalOTel()

	cfg := TraceConfig{Enabled: true, Endpoint: collector.URL, ServiceName: "esb-proxy", SampleRate: 1.0}
	tp, err := InitTracer(cfg)
	if err != nil || tp == nil {
		t.Fatalf("InitTracer = %v, %v", tp, err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = ShutdownTracer(ctx, tp)
	}()

	_, span := StartServiceSpan(context.Background(), "A", "req-otlp-1", "SVC-1")
	SetSpanResult(span, "OK", http.StatusOK)
	span.End()
	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tp.ForceFlush(flushCtx); err != nil {
		t.Fatalf("ForceFlush: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) == 0 || paths[0] != "/v1/traces" {
		t.Fatalf("collector paths = %v, want /v1/traces", paths)
	}
	if len(bodies) == 0 || bodies[0] == "" {
		t.Fatal("collector received empty OTLP payload")
	}
	if !strings.Contains(bodies[0], inboundTraceID) && !strings.Contains(bodies[0], "Esb/Service") {
		t.Fatalf("OTLP payload missing span name/trace id")
	}
}

func TestServeHTTPInjectsOutboundTraceAfterHeaderFilter(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	useTestTracerProvider(t, tp)

	var gotUpstreamTraceparent, gotUpstreamRequestID string
	var gotLogBytes bytes.Buffer
	var logMu sync.Mutex
	logWriter := &lockedWriter{mu: &logMu, buf: &gotLogBytes}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUpstreamTraceparent = r.Header.Get("Traceparent")
		gotUpstreamRequestID = r.Header.Get("X-ESB-Request-Id")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfgRepo := &testConfigRepo{
		system: esb.System{ID: 11, SystemCode: "A", Enabled: true},
		service: esb.Service{
			ID: 12, SystemID: 11, ServiceID: "SVC", TargetURL: upstream.URL,
			HTTPMethod: http.MethodPost, TimeoutMS: 1000, Enabled: true,
			// Traceparent is intentionally excluded so injection must happen
			// after the outbound header filter.
			PassThroughHeaders: []string{"Content-Type"},
		},
	}
	h := NewHandler(HandlerConfig{Logger: slog.New(slog.NewJSONHandler(logWriter, nil))}, cfgRepo, &testAuditRepo{insertErr: errors.New("audit down")})

	req := requestFor(upstream.URL)
	req.Header.Set("Traceparent", "00-"+inboundTraceID+"-00f067aa0ba902b7-01")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("response = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotUpstreamRequestID != "req-1" {
		t.Fatalf("X-ESB-Request-Id = %q, want req-1", gotUpstreamRequestID)
	}
	if !strings.Contains(gotUpstreamTraceparent, inboundTraceID) {
		t.Fatalf("B did not receive injected traceparent: %q", gotUpstreamTraceparent)
	}
	if rec.Header().Get("X-ESB-Request-Id") != "req-1" {
		t.Fatalf("response X-ESB-Request-Id = %q", rec.Header().Get("X-ESB-Request-Id"))
	}

	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Name != "Esb/Service" {
		t.Fatalf("unexpected spans: %+v", spans)
	}
	attrs := attributeMap(spans[0].Attributes)
	if attrs["esb.request_id"] != "req-1" || attrs["esb.outcome"] != "OK" || attrs["http.status_code"] != "200" {
		t.Fatalf("unexpected span attributes: %v", attrs)
	}
	if spans[0].SpanContext.TraceID().String() != inboundTraceID {
		t.Fatalf("span trace ID = %q, want %q", spans[0].SpanContext.TraceID().String(), inboundTraceID)
	}

	// Log trace_id emitted by the A2 correlation field must match the span.
	found := false
	for _, line := range strings.Split(strings.TrimSpace(gotLogBytes.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("invalid log line %q: %v", line, err)
		}
		if entry["request_id"] == "req-1" {
			if entry["trace_id"] != inboundTraceID {
				t.Fatalf("log trace_id = %v, want %q", entry["trace_id"], inboundTraceID)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("no log entry with request_id=req-1: %s", gotLogBytes.String())
	}
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func TestOTLPExportFailuresAreVisibleInMetricsAndReady(t *testing.T) {
	base := ExportFailureCount()
	exporter := countingExporter{inner: failingExporter{}}
	if err := exporter.ExportSpans(context.Background(), nil); err != nil {
		t.Fatalf("countingExporter should swallow export errors: %v", err)
	}
	want := base + 1
	if got := ExportFailureCount(); got != want {
		t.Fatalf("export failures = %d, want %d", got, want)
	}

	var metrics bytes.Buffer
	if err := WritePrometheus(&metrics); err != nil {
		t.Fatal(err)
	}
	line := "esb_otel_export_failure_total " + strconv.FormatInt(want, 10) + "\n"
	if !strings.Contains(metrics.String(), line) {
		t.Fatalf("metrics missing %q", line)
	}

	code, body := callHealth(t, ReadyHandler("proxy", ProxyReadyCheck(pingConfigRepo{}, nil, 0)), "/healthz/ready")
	if code != http.StatusOK || body["otel_export_failures"] != float64(want) || body["degraded"] != true {
		t.Fatalf("ready code=%d body=%v, want degraded=true otel_export_failures=%d", code, body, want)
	}
}

func TestRemoteSampledFlagCannotAmplifyLocalSampling(t *testing.T) {
	defer resetGlobalOTel()

	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"partialSuccess":{}}`)
	}))
	defer collector.Close()

	for _, tc := range []struct {
		name        string
		rate        float64
		upstream    string
		wantSampled bool
	}{
		{"local never ignores remote sampled=1", 0, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", false},
		{"local always ignores remote sampled=0", 1, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tp, err := InitTracer(TraceConfig{
				Enabled: true, Endpoint: collector.URL,
				ServiceName: "test", SampleRate: tc.rate,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ShutdownTracer(context.Background(), tp) }()
			header := http.Header{}
			header.Set("traceparent", tc.upstream)
			ctx := ExtractTraceContext(context.Background(), header)
			_, span := StartServiceSpan(ctx, "A", "req-sample", "SVC")
			defer span.End()
			if got := span.SpanContext().IsSampled(); got != tc.wantSampled {
				t.Fatalf("sampled=%v want %v", got, tc.wantSampled)
			}
		})
	}
}

func TestBaggageIsNotPropagated(t *testing.T) {
	defer resetGlobalOTel()

	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"partialSuccess":{}}`)
	}))
	defer collector.Close()

	tp, err := InitTracer(TraceConfig{Enabled: true, Endpoint: collector.URL, ServiceName: "test", SampleRate: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ShutdownTracer(context.Background(), tp) }()

	inbound := http.Header{}
	inbound.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	inbound.Set("baggage", "secret=leak")
	ctx := ExtractTraceContext(context.Background(), inbound)
	outbound := http.Header{}
	InjectTraceHeaders(ctx, outbound)
	if outbound.Get("baggage") != "" {
		t.Fatalf("baggage leaked into outbound headers: %v", outbound)
	}
	if outbound.Get("traceparent") == "" {
		t.Fatalf("traceparent missing from outbound headers: %v", outbound)
	}
}

func TestSafeSpanSystemCode(t *testing.T) {
	cases := map[string]bool{
		"":                       false,
		"A":                      true,
		"Sys_1-a.b":              true,
		strings.Repeat("a", 128): true,
		strings.Repeat("a", 129): false,
		"bad/code":               false,
		"bad code":               false,
		"bad\ncode":              false,
	}
	for code, want := range cases {
		if got := safeSpanSystemCode(code); got != want {
			t.Errorf("safeSpanSystemCode(%q) = %v, want %v", code, got, want)
		}
	}
}

func TestStartServiceSpanUsesFixedNameAndSanitizesAttributes(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	useTestTracerProvider(t, tp)

	_, unsafeSpan := StartServiceSpan(context.Background(), "unsafe/code with spaces",
		strings.Repeat("r", 200), strings.Repeat("s", 200))
	unsafeSpan.End()
	_, safeSpan := StartServiceSpan(context.Background(), "Sys_1-a.b", "req-1", "SVC")
	safeSpan.End()

	spans := exporter.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("span count = %d, want 2", len(spans))
	}
	for _, got := range spans {
		if got.Name != "Esb/Service" {
			t.Errorf("span name = %q, want Esb/Service", got.Name)
		}
	}
	unsafeAttrs := attributeMap(spans[0].Attributes)
	if _, ok := unsafeAttrs["esb.system_code"]; ok {
		t.Fatalf("unsafe system code recorded as span attribute: %v", unsafeAttrs)
	}
	if got := unsafeAttrs["esb.request_id"]; len([]rune(got)) != maxSpanAttrRunes {
		t.Fatalf("request id runes = %d, want %d", len([]rune(got)), maxSpanAttrRunes)
	}
	if got := unsafeAttrs["esb.service_id"]; len([]rune(got)) != maxSpanAttrRunes {
		t.Fatalf("service id runes = %d, want %d", len([]rune(got)), maxSpanAttrRunes)
	}
	safeAttrs := attributeMap(spans[1].Attributes)
	if safeAttrs["esb.system_code"] != "Sys_1-a.b" {
		t.Fatalf("safe system code attribute = %q", safeAttrs["esb.system_code"])
	}
}

func TestServeHTTPSpanIgnoresUnsafePathSystemCode(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	useTestTracerProvider(t, tp)

	handler := newTestHandler("http://127.0.0.1:1", &testAuditRepo{})
	request := httptest.NewRequest(http.MethodPost, "/Esb/Service/bad%20code", strings.NewReader(`{}`))
	request.Header.Set("X-ESB-System-Name", "bad code")
	request.Header.Set("X-ESB-Service-Id", "SVC")
	request.Header.Set("X-ESB-Request-Id", strings.Repeat("q", 300))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request)

	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("span count = %d, want 1", len(spans))
	}
	if spans[0].Name != "Esb/Service" {
		t.Fatalf("span name = %q, want Esb/Service", spans[0].Name)
	}
	attrs := attributeMap(spans[0].Attributes)
	if _, ok := attrs["esb.system_code"]; ok {
		t.Fatalf("unsafe path system code recorded in span: %v", attrs)
	}
	if got := attrs["esb.request_id"]; len([]rune(got)) != maxSpanAttrRunes {
		t.Fatalf("request id runes = %d, want %d", len([]rune(got)), maxSpanAttrRunes)
	}
}

type stubHijacker struct {
	http.ResponseWriter
	err      error
	hijacked bool
}

func (s *stubHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	s.hijacked = true
	return nil, nil, s.err
}

type plainResponseWriter struct {
	header http.Header
	status int
}

func (w *plainResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *plainResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *plainResponseWriter) WriteHeader(code int)        { w.status = code }

func TestStatusRecorderSupportsUnwrapFlushAndHijack(t *testing.T) {
	underlying := httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: underlying, status: http.StatusOK}
	if rec.Unwrap() != underlying {
		t.Fatal("Unwrap must return the wrapped ResponseWriter")
	}
	rec.WriteHeader(http.StatusAccepted)
	if rec.status != http.StatusAccepted || underlying.Code != http.StatusAccepted {
		t.Fatalf("status=%d underlying=%d, want 202", rec.status, underlying.Code)
	}
	rec.Flush()
	if !underlying.Flushed {
		t.Fatal("Flush was not forwarded to the wrapped http.Flusher")
	}
	if _, _, err := rec.Hijack(); err == nil {
		t.Fatal("Hijack on a non-hijackable writer must return an error")
	}

	// Flushing a wrapped writer without http.Flusher must not panic.
	(&statusRecorder{ResponseWriter: &plainResponseWriter{}, status: http.StatusOK}).Flush()

	sentinel := errors.New("test hijack")
	hijacker := &stubHijacker{ResponseWriter: underlying, err: sentinel}
	rec = &statusRecorder{ResponseWriter: hijacker, status: http.StatusOK}
	if _, _, err := rec.Hijack(); !errors.Is(err, sentinel) {
		t.Fatalf("Hijack err = %v, want %v", err, sentinel)
	}
	if !hijacker.hijacked {
		t.Fatal("Hijack was not delegated to the wrapped http.Hijacker")
	}
}

func TestTraceMiddlewareMarksHTTPErrors(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	useTestTracerProvider(t, tp)

	cases := []struct {
		status    int
		outcome   string
		wantError bool
	}{
		{http.StatusOK, "OK", false},
		{http.StatusNoContent, "OK", false},
		{http.StatusBadRequest, "HTTP_ERROR", true},
		{http.StatusInternalServerError, "HTTP_ERROR", true},
	}
	for _, tc := range cases {
		handler := TraceMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
		}), "Admin/Test")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/test", nil))
		if rec.Code != tc.status {
			t.Fatalf("response status=%d, want %d", rec.Code, tc.status)
		}
	}

	spans := exporter.GetSpans()
	if len(spans) != len(cases) {
		t.Fatalf("span count=%d, want %d", len(spans), len(cases))
	}
	for i, tc := range cases {
		attrs := attributeMap(spans[i].Attributes)
		if attrs["esb.outcome"] != tc.outcome {
			t.Errorf("status %d: esb.outcome = %q, want %q", tc.status, attrs["esb.outcome"], tc.outcome)
		}
		if attrs["http.status_code"] != strconv.Itoa(tc.status) {
			t.Errorf("status %d: http.status_code = %q", tc.status, attrs["http.status_code"])
		}
		if gotError := spans[i].Status.Code == codes.Error; gotError != tc.wantError {
			t.Errorf("status %d: span error=%v, want %v", tc.status, gotError, tc.wantError)
		}
	}
}

type succeedingExporter struct{}

func (succeedingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return nil }
func (succeedingExporter) Shutdown(context.Context) error                             { return nil }

func TestDroppedSpansAreCountedOnExportFailure(t *testing.T) {
	failuresBefore := ExportFailureCount()
	droppedBefore := DroppedSpanCount()
	batch := make([]sdktrace.ReadOnlySpan, 3)

	if err := (countingExporter{inner: succeedingExporter{}}).ExportSpans(context.Background(), batch); err != nil {
		t.Fatalf("successful export returned error: %v", err)
	}
	if got := DroppedSpanCount(); got != droppedBefore {
		t.Fatalf("successful export changed dropped spans: %d, want %d", got, droppedBefore)
	}

	e := countingExporter{inner: failingExporter{}}
	if err := e.ExportSpans(context.Background(), batch); err != nil {
		t.Fatalf("export error must be swallowed, got %v", err)
	}
	if got := ExportFailureCount(); got != failuresBefore+1 {
		t.Fatalf("export failures = %d, want %d", got, failuresBefore+1)
	}
	if got := DroppedSpanCount(); got != droppedBefore+3 {
		t.Fatalf("dropped spans = %d, want %d", got, droppedBefore+3)
	}
}
