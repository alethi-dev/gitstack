// Package telemetry owns the OpenTelemetry bootstrap for the gitstack server:
// tracer, meter, and logger providers, each with an OTLP/HTTP exporter aimed at
// PostHog, or, on a self-host with no PostHog key, at the operator's own
// OTLP collector. It mirrors analytics.Client: a nil or disabled *Telemetry is
// a safe no-op, so call sites never branch on whether telemetry is configured.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otlplog "go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	otlpmetric "go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otlptrace "go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
)

const serviceName = "gitstack-server"

// PostHog's OTLP ingest paths (bearer-token auth, standard OTLP/HTTP).
const (
	pathTraces  = "/i/v1/traces"
	pathMetrics = "/i/v1/metrics"
	pathLogs    = "/i/v1/logs"
)

// The standard OTLP/HTTP paths, under a self-host's collector URL.
const (
	collectorTraces  = "/v1/traces"
	collectorMetrics = "/v1/metrics"
	collectorLogs    = "/v1/logs"
)

// Telemetry holds the three providers and the request-duration histogram.
// The zero value / nil pointer is a disabled no-op.
type Telemetry struct {
	enabled    bool
	tp         *sdktrace.TracerProvider
	mp         *sdkmetric.MeterProvider
	lp         *sdklog.LoggerProvider
	tracer     trace.Tracer
	reqDur     metric.Float64Histogram
	logHandler slog.Handler
	target     string
}

// New builds the providers and exporters. A disabled config (Enabled false,
// or neither a Token nor a collector URL in Endpoint) returns an inert
// *Telemetry. Exporters connect lazily, so New never blocks on network and
// never fails on an unreachable endpoint.
//
// With a Token the exporters send to PostHog (Host, or Endpoint's host) with
// the token as a bearer. Without one, Endpoint is the self-host's collector,
// an http(s) URL, and they send to the standard OTLP/HTTP paths under it
// with the OpenTelemetry SDK's own environment headers
// (OTEL_EXPORTER_OTLP_HEADERS and its per-signal forms). An Endpoint that is
// no http(s) URL leaves telemetry off with a warning: observability is
// never a reason for the server not to start.
func New(ctx context.Context, cfg Config) (*Telemetry, error) {
	if !cfg.Enabled {
		return &Telemetry{}, nil
	}
	var traceOpts []otlptrace.Option
	var metricOpts []otlpmetric.Option
	var logOpts []otlplog.Option
	var target string
	if cfg.Token != "" {
		host := cfg.otlpHost()
		auth := map[string]string{"Authorization": "Bearer " + cfg.Token}
		target = host
		traceOpts = []otlptrace.Option{otlptrace.WithEndpoint(host), otlptrace.WithURLPath(pathTraces), otlptrace.WithHeaders(auth)}
		metricOpts = []otlpmetric.Option{otlpmetric.WithEndpoint(host), otlpmetric.WithURLPath(pathMetrics), otlpmetric.WithHeaders(auth)}
		logOpts = []otlplog.Option{otlplog.WithEndpoint(host), otlplog.WithURLPath(pathLogs), otlplog.WithHeaders(auth)}
	} else {
		base, err := cfg.collectorURL()
		if err != nil {
			log.Warn("opentelemetry off", "err", err)
			return &Telemetry{}, nil
		}
		if base == "" {
			return &Telemetry{}, nil
		}
		target = redacted(base)
		traceOpts = []otlptrace.Option{otlptrace.WithEndpointURL(base + collectorTraces)}
		metricOpts = []otlpmetric.Option{otlpmetric.WithEndpointURL(base + collectorMetrics)}
		logOpts = []otlplog.Option{otlplog.WithEndpointURL(base + collectorLogs)}
	}

	// Exporter failures must NOT flow through the global logger (that path
	// feeds PostHog error tracking and would recurse). Route them to a
	// dedicated stderr logger at Warn.
	stderrLog := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		stderrLog.Warn("otel exporter error", "err", err)
	}))

	// service.version is the build (buildinfo.Version), so a span or a
	// metric can be tied to the deploy that recorded it.
	res := resource.NewSchemaless(attribute.String("service.name", serviceName),
		attribute.String("service.version", buildinfo.Version))

	traceExp, err := otlptrace.New(ctx, traceOpts...)
	if err != nil {
		return nil, err
	}
	sample := cfg.SampleRate
	if sample <= 0 {
		sample = 1
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(traceExp),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(sample))),
	)

	metricExp, err := otlpmetric.New(ctx, metricOpts...)
	if err != nil {
		_ = tp.Shutdown(ctx)
		return nil, err
	}
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp,
			sdkmetric.WithInterval(60*time.Second))),
	)

	logExp, err := otlplog.New(ctx, logOpts...)
	if err != nil {
		_ = errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx))
		return nil, err
	}
	lp := sdklog.NewLoggerProvider(
		sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(logExp)),
	)

	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)

	reqDur, err := mp.Meter(serviceName).Float64Histogram(
		"http.server.request.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Duration of inbound HTTP requests, by route."),
	)
	if err != nil {
		_ = errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx), lp.Shutdown(ctx))
		return nil, err
	}

	logLevel := slog.LevelWarn
	if v, ok := log.ParseLevelStrict(cfg.LogLevel); ok {
		logLevel = v
	}

	return &Telemetry{
		enabled:    true,
		tp:         tp,
		mp:         mp,
		lp:         lp,
		tracer:     tp.Tracer(serviceName),
		reqDur:     reqDur,
		logHandler: log.MinLevel(otelslog.NewHandler(serviceName, otelslog.WithLoggerProvider(lp)), logLevel),
		target:     target,
	}, nil
}

// Enabled reports whether telemetry actually exports. Nil-safe.
func (t *Telemetry) Enabled() bool { return t != nil && t.enabled }

// Target is where the exporters send, for the log: PostHog's host[:port],
// or the self-host collector's URL with any password masked. Empty when
// disabled.
func (t *Telemetry) Target() string {
	if !t.Enabled() {
		return ""
	}
	return t.target
}

// Tracer returns the server tracer, or nil when disabled.
func (t *Telemetry) Tracer() trace.Tracer {
	if !t.Enabled() {
		return nil
	}
	return t.tracer
}

// LogHandler returns the otelslog bridge handler for the log fanout, or nil
// when disabled.
func (t *Telemetry) LogHandler() slog.Handler {
	if !t.Enabled() {
		return nil
	}
	return t.logHandler
}

// RecordServerRequest records one HTTP request's duration (seconds) tagged by
// route pattern, method, and status. No-op when disabled.
func (t *Telemetry) RecordServerRequest(ctx context.Context, route, method string, status int, secs float64) {
	if !t.Enabled() {
		return
	}
	t.reqDur.Record(ctx, secs, metric.WithAttributes(
		attribute.String("http.route", route),
		attribute.String("http.request.method", method),
		attribute.Int("http.response.status_code", status),
	))
}

// Span starts a child span named name and returns a func to end it. When
// disabled it returns ctx unchanged and a no-op ender. Used by deep-span
// instrumentation (git governor, outbound clients).
func (t *Telemetry) Span(ctx context.Context, name string) (context.Context, func()) {
	if !t.Enabled() {
		return ctx, func() {}
	}
	ctx, span := t.tracer.Start(ctx, name)
	return ctx, func() { span.End() }
}

// Shutdown flushes and stops all three providers. Call on server shutdown.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if !t.Enabled() {
		return nil
	}
	return errors.Join(
		t.tp.Shutdown(ctx),
		t.mp.Shutdown(ctx),
		t.lp.Shutdown(ctx),
	)
}
