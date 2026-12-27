package syncproxy

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

const defaultOTLPEndpoint = "http://127.0.0.1:4318"

var (
	exportFailures     atomic.Int64
	exportDroppedSpans atomic.Int64
)

// ExportFailureCount reports how many OTLP batch exports failed. Export errors
// are counted silently so a collector outage never blocks the forwarding path.
func ExportFailureCount() int64 { return exportFailures.Load() }

// DroppedSpanCount reports how many spans were lost to failed OTLP exports.
// ExportSpans never blocks the forwarding path and returns nil so the batch
// processor does not retry; the discarded spans are accounted for here.
func DroppedSpanCount() int64 { return exportDroppedSpans.Load() }

// TraceConfig holds the OTel trace settings read from ESB_OTEL_* variables.
type TraceConfig struct {
	Enabled     bool
	Endpoint    string
	ServiceName string
	SampleRate  float64
}

// TraceConfigFromEnv applies the documented defaults: disabled, local OTLP
// HTTP collector, process service name, full sampling.
func TraceConfigFromEnv(defaultServiceName string) TraceConfig {
	cfg := TraceConfig{
		Enabled:     parseEnvBool("ESB_OTEL_ENABLED", false),
		Endpoint:    defaultOTLPEndpoint,
		ServiceName: defaultServiceName,
		SampleRate:  1.0,
	}
	if value := strings.TrimSpace(os.Getenv("ESB_OTEL_ENDPOINT")); value != "" {
		cfg.Endpoint = value
	}
	if value := strings.TrimSpace(os.Getenv("ESB_OTEL_SERVICE_NAME")); value != "" {
		cfg.ServiceName = value
	}
	if value := strings.TrimSpace(os.Getenv("ESB_OTEL_SAMPLE_RATE")); value != "" {
		if rate, err := strconv.ParseFloat(value, 64); err == nil {
			if rate < 0 {
				rate = 0
			}
			if rate > 1 {
				rate = 1
			}
			cfg.SampleRate = rate
		}
	}
	return cfg
}

func parseEnvBool(key string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

type countingExporter struct {
	inner sdktrace.SpanExporter
}

func (e countingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.inner.ExportSpans(ctx, spans); err != nil {
		exportFailures.Add(1)
		exportDroppedSpans.Add(int64(len(spans)))
	}
	return nil
}

func (e countingExporter) Shutdown(ctx context.Context) error {
	return e.inner.Shutdown(ctx)
}

func normalizeOTLPEndpoint(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return raw
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/traces"
	}
	return u.String()
}

// InitTracer initializes the global OTel TracerProvider and W3C propagator
// only when ESB_OTEL_ENABLED=true. When disabled it returns (nil, nil) and
// leaves global providers untouched so the runtime behavior stays identical.
func InitTracer(cfg TraceConfig) (*sdktrace.TracerProvider, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	exporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(normalizeOTLPEndpoint(cfg.Endpoint)),
		otlptracehttp.WithTimeout(5*time.Second),
	)
	if err != nil {
		return nil, err
	}
	var sampler sdktrace.Sampler
	switch {
	case cfg.SampleRate <= 0:
		sampler = sdktrace.NeverSample()
	case cfg.SampleRate >= 1:
		sampler = sdktrace.AlwaysSample()
	default:
		sampler = sdktrace.TraceIDRatioBased(cfg.SampleRate)
	}
	res, err := resource.New(ctx, resource.WithAttributes(semconv.ServiceName(cfg.ServiceName)))
	if err != nil {
		return nil, err
	}
	// Remote sampled flags must not force full sampling (a cost/bandwidth
	// amplification vector when the data plane has no inbound auth). The local
	// sampler always decides; trace_id propagation still preserves correlation.
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(countingExporter{inner: exporter}),
		sdktrace.WithSampler(sdktrace.ParentBased(sampler,
			sdktrace.WithRemoteParentSampled(sampler),
			sdktrace.WithRemoteParentNotSampled(sampler),
		)),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(tp)
	// Only W3C TraceContext is propagated. Baggage would bypass the service
	// pass-through header allowlist and has no size/key bound.
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return tp, nil
}

// ShutdownTracer flushes any buffered spans before process exit.
func ShutdownTracer(ctx context.Context, tp *sdktrace.TracerProvider) error {
	if tp == nil {
		return nil
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return tp.Shutdown(shutdownCtx)
}

// ExtractTraceContext reads W3C traceparent/tracestate from inbound headers.
// With tracing disabled the global propagator is a no-op.
func ExtractTraceContext(ctx context.Context, headers http.Header) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(headers))
}

const (
	serviceSpanName  = "Esb/Service"
	maxSpanAttrRunes = 128
)

// StartServiceSpan creates the fixed-name "Esb/Service" server span, linking
// it to the extracted upstream trace context when present.
//
// The span name is deliberately constant and esb.system_code is only attached
// for codes restricted to the configured system-code charset, so unvalidated
// attacker-controlled path segments cannot explode span-name or attribute
// cardinality in the tracing backend. Request and service identifiers are
// truncated to 128 runes for the same reason.
func StartServiceSpan(ctx context.Context, systemCode, requestID, serviceID string) (context.Context, trace.Span) {
	tracer := otel.Tracer("github.com/openesb/forwardmq/internal/syncproxy")
	attributes := []attribute.KeyValue{
		attribute.String("esb.request_id", truncateRunes(requestID, maxSpanAttrRunes)),
		attribute.String("esb.service_id", truncateRunes(serviceID, maxSpanAttrRunes)),
	}
	if safeSpanSystemCode(systemCode) {
		attributes = append(attributes, attribute.String("esb.system_code", systemCode))
	}
	return tracer.Start(ctx, serviceSpanName,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attributes...),
	)
}

// safeSpanSystemCode reports whether an unvalidated system code is safe to
// record as a span attribute: non-empty, at most 128 characters and limited
// to ASCII letters, digits, '-', '_' and '.'.
func safeSpanSystemCode(code string) bool {
	if code == "" || len(code) > 128 {
		return false
	}
	for index := 0; index < len(code); index++ {
		char := code[index]
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9', char == '-', char == '_', char == '.':
		default:
			return false
		}
	}
	return true
}

// InjectTraceHeaders writes the active span context into outbound headers.
// It must be called after the outbound header filter so B receives traceparent
// even when traceparent is not on the pass-through allow list.
func InjectTraceHeaders(ctx context.Context, headers http.Header) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(headers))
}

// SetSpanResult records the business outcome and HTTP status on the span.
func SetSpanResult(span trace.Span, outcome string, statusCode int) {
	if span == nil {
		return
	}
	span.SetAttributes(
		attribute.String("esb.outcome", outcome),
		attribute.Int("http.status_code", statusCode),
	)
	if outcome == "OK" {
		span.SetStatus(codes.Ok, "")
		return
	}
	span.SetStatus(codes.Error, outcome)
}

// TraceIDFromContext returns the W3C trace ID for the active span, or an empty
// string when OTel is disabled or no valid span context exists.
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sc := trace.SpanFromContext(ctx).SpanContext()
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceID().String()
}

// TraceMiddleware creates a server span for admin/web HTTP requests and
// preserves inbound trace context for downstream calls.
func TraceMiddleware(next http.Handler, spanName string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := ExtractTraceContext(r.Context(), r.Header)
		tracer := otel.Tracer("github.com/openesb/forwardmq/internal/syncproxy")
		ctx, span := tracer.Start(ctx, spanName,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(attribute.String("esb.request_id", strings.TrimSpace(r.Header.Get("X-ESB-Request-Id")))),
		)
		defer span.End()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r.WithContext(ctx))
		outcome := "OK"
		if rec.status >= 400 {
			outcome = "HTTP_ERROR"
		}
		SetSpanResult(span, outcome, rec.status)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

// Unwrap exposes the wrapped ResponseWriter to http.ResponseController.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Flush implements http.Flusher by delegating to the wrapped ResponseWriter
// when it supports flushing.
func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
		return
	}
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

// Hijack implements http.Hijacker by delegating to the wrapped ResponseWriter
// when it supports hijacking.
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijack not supported by wrapped ResponseWriter")
	}
	return hijacker.Hijack()
}
