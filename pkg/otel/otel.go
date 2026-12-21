// Package otel exports what Inkuna records to OpenTelemetry, as
// docs/adr/020-opentelemetry-export.md decides: a trace per task, with a
// span for each run, stage attempt, check, and model call, and metrics of
// their durations, tokens, and cost, over OTLP and, when asked, at a
// /metrics endpoint for Prometheus to scrape.
//
// It is an extension a module that embeds Inkuna adds to its build. It
// registers an event sink and a usage sink, so it receives records through
// the outbox, at least once and in order, and builds every span from the
// record alone: the same record always makes the same span, under the same
// IDs. Inkuna's own binaries never import it.
//
// Nothing it sends holds text from a run: the records carry facts and
// counts, and the export adds none. Header values, which usually hold a
// token, come only from the environment (OTEL_EXPORTER_OTLP_HEADERS).
package otel

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprometheus "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gopkg.in/yaml.v3"

	"github.com/inkuna-ai/inkuna/internal/version"
	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// Name is the extension's name, which names its section in inkuna.yaml
// (extensions.otel) and its sinks (otel/events, otel/usage).
const Name = "otel"

// scope is the instrumentation scope every span and metric is made under.
const scope = "github.com/inkuna-ai/inkuna/pkg/otel"

// New returns the extension. A module that embeds Inkuna adds it to
// pkg/inkuna.Options.Extensions or pkg/engine.Options.Extensions.
func New() extension.Extension {
	return &exporter{now: time.Now, getenv: os.Getenv}
}

// exporter is the extension. Configure builds its state from the section and
// the environment; the sinks read the state Configure last built.
type exporter struct {
	now    func() time.Time
	getenv func(string) string

	// newSpanExporter and newMetricReader stand in for the OTLP exporters
	// in tests. Nil outside them.
	newSpanExporter func(plan) (sdktrace.SpanExporter, error)
	newMetricReader func(plan) (sdkmetric.Reader, error)

	mu    sync.Mutex
	state *state
}

// Name is "otel".
func (*exporter) Name() string { return Name }

// Register declares the capability and the two sinks.
func (x *exporter) Register(registrar extension.Registrar) error {
	registrar.Capability(extension.Capability{ID: Name + ".export", Label: "OpenTelemetry export"})
	registrar.EventSink(eventSink{x})
	registrar.UsageSink(usageSink{x})
	return nil
}

// Configure decodes extensions.otel strictly, applies the environment, and
// builds the exporters. Configuring again, as a process that opens an engine
// a second time does, shuts down what the last configuration built.
func (x *exporter) Configure(section yaml.Node) error {
	var decoded settings
	if err := extension.DecodeConfig(section, &decoded); err != nil {
		return err
	}
	resolved, err := decoded.resolve(x.getenv)
	if err != nil {
		return err
	}
	// What the last configuration built goes first, so a /metrics address
	// it served is free to serve again.
	x.mu.Lock()
	previous := x.state
	x.state = nil
	x.mu.Unlock()
	if previous != nil {
		_ = previous.shutdown(context.Background())
	}
	built, err := x.build(resolved)
	if err != nil {
		return err
	}
	x.mu.Lock()
	x.state = built
	x.mu.Unlock()
	switch {
	case !resolved.exporting():
		log.Printf("inkuna: OpenTelemetry export is off: %v", errOff)
	case built.server != nil:
		log.Printf("inkuna: serving OpenTelemetry metrics for Prometheus at http://%s/metrics", built.listener.Addr())
	}
	return nil
}

// Close flushes pending metrics and closes the exporters and /metrics
// listener when Inkuna shuts down.
func (x *exporter) Close(ctx context.Context) error {
	x.mu.Lock()
	previous := x.state
	x.state = nil
	x.mu.Unlock()
	if previous == nil {
		return nil
	}
	return previous.shutdown(ctx)
}

// maxMeasuredRecords caps how many record keys one state remembers so
// redelivery within the same process does not double-count metrics while
// keeping memory bounded.
const maxMeasuredRecords = 100_000

// recordKey uniquely identifies an outbox record within a process.
type recordKey struct {
	kind         string
	installation string
	id           string
	sequence     int64
}

// state is what one configuration built. The providers, and the metric
// readers, which report an error at each interval until a provider has
// them, wait for the first record, which names the installation the
// resource carries.
type state struct {
	plan     plan
	spans    sdktrace.SpanExporter // nil with traces off
	reader   func() (sdkmetric.Reader, error)
	registry *prometheus.Registry
	readers  []sdkmetric.Reader
	server   *http.Server
	listener net.Listener

	once      sync.Once
	ready     error
	tracer    trace.Tracer
	collector *collector
	tracing   *sdktrace.TracerProvider
	metering  *sdkmetric.MeterProvider
	measure   *instruments

	seenMu      sync.Mutex
	seen        map[recordKey]struct{}
	seenOrder   []recordKey
	seenNext    int
	maxMeasured int
}

func (x *exporter) build(resolved plan) (*state, error) {
	built := &state{plan: resolved}
	ctx := context.Background()
	if resolved.traces {
		var err error
		if x.newSpanExporter != nil {
			built.spans, err = x.newSpanExporter(resolved)
		} else {
			built.spans, err = newSpanExporter(ctx, resolved)
		}
		if err != nil {
			return nil, fmt.Errorf("make the trace exporter: %w", err)
		}
	}
	if resolved.metrics {
		built.reader = func() (sdkmetric.Reader, error) {
			if x.newMetricReader != nil {
				return x.newMetricReader(resolved)
			}
			return newMetricReader(ctx, resolved)
		}
	}
	if resolved.listen != "" {
		// Until the first record the registry is empty, and /metrics serves
		// nothing.
		built.registry = prometheus.NewRegistry()
		listener, err := net.Listen("tcp", resolved.listen)
		if err != nil {
			_ = built.shutdown(ctx)
			return nil, fmt.Errorf("metrics.prometheus.listen: serve %s: %w", resolved.listen, err)
		}
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.HandlerFor(built.registry, promhttp.HandlerOpts{}))
		built.listener = listener
		built.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := built.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("inkuna: OpenTelemetry metrics at %s stopped: %v", listener.Addr(), err)
			}
		}()
	}
	return built, nil
}

func newSpanExporter(ctx context.Context, resolved plan) (sdktrace.SpanExporter, error) {
	// The outbox retries a refused record, so the SDK does not.
	if resolved.protocol == protocolGRPC {
		options := []otlptracegrpc.Option{otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: false}), otlptracegrpc.WithTimeout(exportTimeout)}
		if resolved.traceEndpoint != "" {
			options = append(options, otlptracegrpc.WithEndpointURL(resolved.traceEndpoint))
		}
		return otlptrace.New(ctx, otlptracegrpc.NewClient(options...))
	}
	options := []otlptracehttp.Option{otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}), otlptracehttp.WithTimeout(exportTimeout)}
	if resolved.traceEndpoint != "" {
		options = append(options, otlptracehttp.WithEndpointURL(resolved.traceEndpoint))
	}
	return otlptrace.New(ctx, otlptracehttp.NewClient(options...))
}

func newMetricReader(ctx context.Context, resolved plan) (sdkmetric.Reader, error) {
	var exporter sdkmetric.Exporter
	var err error
	if resolved.protocol == protocolGRPC {
		options := []otlpmetricgrpc.Option{otlpmetricgrpc.WithTimeout(exportTimeout)}
		if resolved.metricEndpoint != "" {
			options = append(options, otlpmetricgrpc.WithEndpointURL(resolved.metricEndpoint))
		}
		exporter, err = otlpmetricgrpc.New(ctx, options...)
	} else {
		options := []otlpmetrichttp.Option{otlpmetrichttp.WithTimeout(exportTimeout)}
		if resolved.metricEndpoint != "" {
			options = append(options, otlpmetrichttp.WithEndpointURL(resolved.metricEndpoint))
		}
		exporter, err = otlpmetrichttp.New(ctx, options...)
	}
	if err != nil {
		return nil, err
	}
	options := []sdkmetric.PeriodicReaderOption{sdkmetric.WithTimeout(exportTimeout)}
	// OTEL_METRIC_EXPORT_INTERVAL, which the SDK reads, overrides the section.
	if !resolved.envInterval {
		options = append(options, sdkmetric.WithInterval(resolved.interval))
	}
	return sdkmetric.NewPeriodicReader(exporter, options...), nil
}

// providers builds the tracer and meter providers once, for the
// installation the first record names.
func (built *state) providers(installation string) error {
	built.once.Do(func() {
		ctx := context.Background()
		described, err := resource.New(ctx,
			resource.WithSchemaURL(semconv.SchemaURL),
			resource.WithAttributes(semconv.ServiceName(built.plan.serviceName), semconv.ServiceVersion(inkunaVersion()), semconv.ServiceInstanceID(installation)),
			// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES override the
			// section, as the environment does everywhere.
			resource.WithFromEnv(),
			resource.WithTelemetrySDK(),
		)
		switch {
		case errors.Is(err, resource.ErrPartialResource):
			// A malformed OTEL_RESOURCE_ATTRIBUTES leaves out what it could
			// not read, and export goes on with the rest.
			log.Printf("inkuna: OpenTelemetry resource: %v", err)
		case err != nil:
			built.ready = fmt.Errorf("describe the resource: %w", err)
			return
		}
		if built.spans != nil {
			built.collector = &collector{ended: map[trace.SpanID]sdktrace.ReadOnlySpan{}}
			built.tracing = sdktrace.NewTracerProvider(sdktrace.WithResource(described), sdktrace.WithIDGenerator(idGenerator{}),
				sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(built.collector))
			built.tracer = built.tracing.Tracer(scope, trace.WithInstrumentationVersion(inkunaVersion()))
		}
		if built.plan.recording() {
			if built.reader != nil {
				reader, err := built.reader()
				if err != nil {
					built.ready = fmt.Errorf("make the metric exporter: %w", err)
					return
				}
				built.readers = append(built.readers, reader)
			}
			if built.registry != nil {
				reader, err := otelprometheus.New(otelprometheus.WithRegisterer(built.registry))
				if err != nil {
					built.ready = fmt.Errorf("make the Prometheus exporter: %w", err)
					return
				}
				built.readers = append(built.readers, reader)
			}
			options := []sdkmetric.Option{sdkmetric.WithResource(described)}
			for _, reader := range built.readers {
				options = append(options, sdkmetric.WithReader(reader))
			}
			built.metering = sdkmetric.NewMeterProvider(options...)
			built.measure, built.ready = newInstruments(built.metering.Meter(scope, metric.WithInstrumentationVersion(inkunaVersion())), built.plan.attributes)
		}
	})
	return built.ready
}

func (built *state) shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var errs []error
	if built.server != nil {
		errs = append(errs, built.server.Close())
	}
	if built.tracing != nil {
		errs = append(errs, built.tracing.Shutdown(ctx))
	}
	if built.spans != nil {
		errs = append(errs, built.spans.Shutdown(ctx))
	}
	if built.metering != nil {
		errs = append(errs, built.metering.Shutdown(ctx))
		return errors.Join(errs...)
	}
	for _, reader := range built.readers {
		errs = append(errs, reader.Shutdown(ctx))
	}
	return errors.Join(errs...)
}

// markMeasured records key the first time this state measures it and reports
// whether metrics should be recorded. A bounded FIFO ring prevents unbounded
// memory growth in long-running processes.
func (built *state) markMeasured(key recordKey) bool {
	built.seenMu.Lock()
	defer built.seenMu.Unlock()
	if _, ok := built.seen[key]; ok {
		return false
	}
	if built.seen == nil {
		built.seen = map[recordKey]struct{}{}
	}
	limit := built.maxMeasured
	if limit <= 0 {
		limit = maxMeasuredRecords
	}
	if len(built.seenOrder) < limit {
		built.seenOrder = append(built.seenOrder, key)
	} else {
		delete(built.seen, built.seenOrder[built.seenNext])
		built.seenOrder[built.seenNext] = key
		built.seenNext = (built.seenNext + 1) % limit
	}
	built.seen[key] = struct{}{}
	return true
}

func (x *exporter) current() *state {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.state
}

// take is what a sink does with a record: nothing while export is off, a
// count when it ended too long ago, and otherwise its span, exported before
// its metrics are recorded, so a refused export the outbox offers again is
// not measured twice.
func (x *exporter) take(ctx context.Context, key recordKey, ended time.Time, span func() (spanSpec, bool, error), measure func(*instruments)) error {
	built := x.current()
	if built == nil || !built.plan.exporting() {
		return nil
	}
	if err := built.providers(key.installation); err != nil {
		return err
	}
	if x.now().Sub(ended) > built.plan.maxAge {
		if built.measure != nil && built.markMeasured(key) {
			built.measure.skipped.Add(ctx, 1, metric.WithAttributes(attribute.String(keyRecordKind, key.kind)))
		}
		return nil
	}
	if built.tracer != nil {
		spec, ok, err := span()
		if err != nil {
			// A record that cannot be read now never can.
			return extension.Permanent(err)
		}
		if ok {
			if err := built.export(ctx, spec); err != nil {
				return err
			}
		}
	}
	if built.measure != nil && measure != nil && built.markMeasured(key) {
		measure(built.measure)
	}
	return nil
}

// export builds the span with the SDK and exports it before returning, so a
// collector that refuses it makes the sink refuse the record.
func (built *state) export(ctx context.Context, spec spanSpec) error {
	start := withIDs(ctx, spec.trace, spec.span)
	options := []trace.SpanStartOption{trace.WithTimestamp(spec.start), trace.WithAttributes(spec.attrs...), trace.WithSpanKind(trace.SpanKindInternal)}
	if spec.parent.IsValid() {
		start = trace.ContextWithRemoteSpanContext(start, trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: spec.trace, SpanID: spec.parent, TraceFlags: trace.FlagsSampled, Remote: true,
		}))
	} else {
		options = append(options, trace.WithNewRoot())
	}
	_, span := built.tracer.Start(start, spec.name, options...)
	if spec.status != codes.Unset {
		span.SetStatus(spec.status, spec.description)
	}
	span.End(trace.WithTimestamp(spec.end))
	ended, ok := built.collector.take(span.SpanContext().SpanID())
	if !ok {
		return fmt.Errorf("span %s of %s was not ended", spec.span, spec.name)
	}
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	if err := built.spans.ExportSpans(ctx, []sdktrace.ReadOnlySpan{ended}); err != nil {
		if rejected, ok := partialSuccess(err); ok {
			if rejected == 0 {
				// The collector took the span and said something about it.
				return nil
			}
			// It took the request and rejected the span itself, as it
			// would again.
			return extension.Permanent(fmt.Errorf("export %s span %s: %w", spec.name, spec.span, err))
		}
		err = fmt.Errorf("export %s span %s: %w", spec.name, spec.span, err)
		if permanent(err) {
			return extension.Permanent(err)
		}
		return err
	}
	return nil
}

// collector keeps each span the SDK ended until the call that ended it
// takes it. The event and usage sinks export side by side, so it keys them
// by span ID.
type collector struct {
	mu    sync.Mutex
	ended map[trace.SpanID]sdktrace.ReadOnlySpan
}

func (c *collector) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (c *collector) OnEnd(span sdktrace.ReadOnlySpan) {
	c.mu.Lock()
	c.ended[span.SpanContext().SpanID()] = span
	c.mu.Unlock()
}

func (c *collector) take(id trace.SpanID) (sdktrace.ReadOnlySpan, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	span, ok := c.ended[id]
	delete(c.ended, id)
	return span, ok
}

func (*collector) Shutdown(context.Context) error   { return nil }
func (*collector) ForceFlush(context.Context) error { return nil }

// httpStatus finds the status in the error the OTLP HTTP exporter returns
// for a response it will not retry: "failed to send to URL: 400 Bad Request
// (body: ...)". The exporter has no typed error for it.
var httpStatus = regexp.MustCompile(`failed to send to \S+: (\d{3}) `)

// partialSuccessText is how the OTLP exporters report a response that took
// the request and rejected part of it: "OTLP partial success: MESSAGE (N
// spans rejected)". (?s) lets MESSAGE span multiple lines.
var partialSuccessText = regexp.MustCompile(`(?s)OTLP partial success: .*\((\d+) spans rejected\)`)

// partialSuccess is how many spans a partial success rejected, or false for
// any other error.
func partialSuccess(err error) (int64, bool) {
	match := partialSuccessText.FindStringSubmatch(err.Error())
	if match == nil {
		return 0, false
	}
	rejected, _ := strconv.ParseInt(match[1], 10, 64)
	return rejected, true
}

// permanent is whether a collector refused what no retry can change: an
// HTTP 4xx other than a timeout, a rate limit, or a sign-in to fix, or a
// gRPC InvalidArgument. A refused credential is retried, since fixing it
// lets the same record through.
func permanent(err error) bool {
	if code := status.Code(err); code == grpccodes.InvalidArgument {
		return true
	}
	match := httpStatus.FindStringSubmatch(err.Error())
	if match == nil {
		return false
	}
	code, _ := strconv.Atoi(match[1])
	switch code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden:
		return false
	}
	return code >= 400 && code < 500
}

// inkunaVersion is the version of Inkuna in the build: the main module's
// when it is Inkuna, else the version the embedding module requires.
func inkunaVersion() string {
	build, ok := debug.ReadBuildInfo()
	if !ok || build.Main.Path == "github.com/inkuna-ai/inkuna" {
		return version.Current().Version
	}
	for _, module := range build.Deps {
		if module.Path == "github.com/inkuna-ai/inkuna" {
			return module.Version
		}
	}
	return version.Current().Version
}

// eventMeasured reports whether record produces a metric, so unmeasured event
// kinds do not consume entries in the deduplication ring.
func eventMeasured(record event.Event) bool {
	switch {
	case record.Kind == event.KindRunFinished && record.DurationMs != nil:
		return true
	case record.Kind == event.KindStageFinished && record.DurationMs != nil:
		return true
	case record.Check != nil && (record.Kind == event.KindStageResult || record.Kind == event.KindStageError):
		return true
	default:
		return false
	}
}

// eventSink receives the run event envelope.
type eventSink struct{ x *exporter }

// Record exports the span a run event makes, if any, and records its
// metrics.
func (sink eventSink) Record(ctx context.Context, record event.Event) error {
	ended, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return extension.Permanent(fmt.Errorf("event %d of run %s has time %q: %w", record.Sequence, record.Run, record.Time, err))
	}
	var measure func(*instruments)
	if eventMeasured(record) {
		measure = func(made *instruments) { made.recordEvent(ctx, record) }
	}
	key := recordKey{kind: recordKindEvent, installation: record.Installation, id: record.Run, sequence: record.Sequence}
	return sink.x.take(ctx, key, ended,
		func() (spanSpec, bool, error) { return spanOfEvent(record) },
		measure)
}

// usageSink receives each model call.
type usageSink struct{ x *exporter }

// Record exports the call's span and records its metrics.
func (sink usageSink) Record(ctx context.Context, record extension.UsageRecord) error {
	key := recordKey{kind: recordKindUsage, installation: record.Installation, id: record.ID}
	return sink.x.take(ctx, key, record.FinishedAt,
		func() (spanSpec, bool, error) { return spanOfUsage(record), true, nil },
		func(made *instruments) { made.recordUsage(ctx, record) })
}
