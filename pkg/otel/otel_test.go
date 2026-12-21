package otel

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gopkg.in/yaml.v3"

	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// now is the clock every test exporter reads, so records in the fixtures
// are always recent.
var now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// section is an extensions.otel section from YAML.
func section(t *testing.T, text string) yaml.Node {
	t.Helper()
	if strings.TrimSpace(text) == "" {
		return yaml.Node{}
	}
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(text), &document); err != nil {
		t.Fatal(err)
	}
	return *document.Content[0]
}

// harness is an exporter whose OTLP exporters are the SDK's in-memory ones.
type harness struct {
	x      *exporter
	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
	events extension.EventSink
	usage  extension.UsageSink
}

// newHarness configures an exporter from text, with an endpoint so traces
// and metrics are on, and the environment env.
func newHarness(t *testing.T, text string, env map[string]string) harness {
	t.Helper()
	h := harness{spans: tracetest.NewInMemoryExporter(), reader: sdkmetric.NewManualReader()}
	h.x = &exporter{
		now:             func() time.Time { return now },
		getenv:          func(name string) string { return env[name] },
		newSpanExporter: func(plan) (sdktrace.SpanExporter, error) { return h.spans, nil },
		newMetricReader: func(plan) (sdkmetric.Reader, error) { return h.reader, nil },
	}
	registrar := &fakeRegistrar{}
	if err := h.x.Register(registrar); err != nil {
		t.Fatal(err)
	}
	h.events, h.usage = registrar.events, registrar.usage
	if err := h.x.Configure(section(t, "endpoint: http://collector.invalid:4318\n"+text)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.x.Close(context.Background()) })
	return h
}

// metrics collects every data point, by metric name.
func (h harness) metrics(t *testing.T) map[string][]attribute.Set {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := h.reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	points := map[string][]attribute.Set{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					points[m.Name] = append(points[m.Name], point.Attributes)
				}
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					points[m.Name] = append(points[m.Name], point.Attributes)
				}
			case metricdata.Sum[float64]:
				for _, point := range data.DataPoints {
					points[m.Name] = append(points[m.Name], point.Attributes)
				}
			}
		}
	}
	return points
}

type fakeRegistrar struct {
	capabilities []extension.Capability
	events       extension.EventSink
	usage        extension.UsageSink
}

func (r *fakeRegistrar) Capability(capability extension.Capability) {
	r.capabilities = append(r.capabilities, capability)
}
func (r *fakeRegistrar) EventSink(sink extension.EventSink)        { r.events = sink }
func (r *fakeRegistrar) UsageSink(sink extension.UsageSink)        { r.usage = sink }
func (*fakeRegistrar) Identity(extension.IdentityProvider)         {}
func (*fakeRegistrar) AuditSink(extension.AuditSink)               {}
func (*fakeRegistrar) Policy(extension.Policy)                     {}
func (*fakeRegistrar) DefinitionSource(extension.DefinitionSource) {}
func (*fakeRegistrar) SecretStore(extension.SecretStore)           {}
func (*fakeRegistrar) Notifier(extension.Notifier)                 {}

func int64p(value int64) *int64 { return &value }

// runOf is a run that a worker stage and a verify stage with two checks
// made, as the run event log sends them, and the worker's model call and a
// planning call, as the usage sink receives them.
func runOf() ([]event.Event, []extension.UsageRecord) {
	base := func(sequence int64, kind event.Kind, at time.Time) event.Event {
		return event.Event{SchemaVersion: event.SchemaVersion, Installation: "install", Run: "run-1", Sequence: sequence, Time: at.Format(time.RFC3339Nano),
			Kind: kind, Project: "project", Task: "task-1", Round: 1}
	}
	stage := func(sequence int64, kind event.Kind, at time.Time, name string) event.Event {
		e := base(sequence, kind, at)
		e.Stage, e.Attempt, e.AttemptNumber, e.Runtime = name, "run-1-"+name, 1, "claude"
		return e
	}
	start := now.Add(-time.Hour)
	worked := stage(5, event.KindStageFinished, start.Add(10*time.Minute), "implement")
	worked.Outcome, worked.DurationMs, worked.Parent, worked.Model = event.OutcomeSucceeded, int64p(9*60_000), 3, "claude-sonnet-5-5"
	zero, one := 0, 1
	passed := stage(8, event.KindStageResult, start.Add(11*time.Minute), "verify")
	passed.Runtime, passed.Check = "", &event.Check{Position: 1, DurationMs: 2_500, ExitCode: &zero}
	failed := stage(9, event.KindStageError, start.Add(12*time.Minute), "verify")
	failed.Runtime, failed.Error, failed.Check = "", &event.Error{Code: event.CodeUnknown}, &event.Check{Position: 2, DurationMs: 400, ExitCode: &one}
	verified := stage(10, event.KindStageFinished, start.Add(12*time.Minute), "verify")
	verified.Runtime, verified.Outcome, verified.DurationMs, verified.Error = "", event.OutcomeFailed, int64p(2*60_000), &event.Error{Code: event.CodeUnknown}
	finished := base(11, event.KindRunFinished, start.Add(13*time.Minute))
	finished.Outcome, finished.DurationMs = event.OutcomeFailed, int64p(13*60_000)
	tool := stage(4, event.KindStageTool, start.Add(5*time.Minute), "implement")
	tool.Tool, tool.Refs = "Read", &event.Refs{Paths: []string{"internal/secret.go"}}
	events := []event.Event{base(1, event.KindRunCreated, start), tool, worked, passed, failed, verified, finished}

	reasoning := 30
	worker := extension.UsageRecord{
		ID: "install/7", Installation: "install", Principal: "ada", Project: "project", Task: "task-1", Run: "run-1", Step: "implement", Attempt: "run-1-implement",
		Call: "run-1-implement", Turn: 1, Kind: "worker", Agent: "implementer", Runtime: "claude", Model: "sonnet", ModelUsed: "claude-sonnet-5-5", Outcome: "completed",
		StartedAt: start.Add(2 * time.Minute), FinishedAt: start.Add(9 * time.Minute),
		Tokens: extension.Tokens{Input: 100, CacheWrite: 2_000, CacheRead: 5_000, Output: 400, Reasoning: &reasoning},
		Cost:   extension.Cost{Source: "reported", Micros: 125_000}, Confidence: "exact",
	}
	planning := extension.UsageRecord{
		ID: "install/6", Installation: "install", Principal: "ada", Project: "project", Task: "task-1", Step: "staffing", Call: "orchestrator-task-1", Turn: 1,
		Kind: "orchestrator", Agent: "orchestrator", Runtime: "codex", Model: "gpt-5.6", Outcome: "timed-out", StartedAt: start.Add(-time.Minute), FinishedAt: start,
		Tokens: extension.Tokens{Input: 10, Output: 5}, Cost: extension.Cost{Source: "unknown"}, Confidence: "partial", PremiumMilli: 330,
	}
	return events, []extension.UsageRecord{planning, worker}
}

func (h harness) feed(t *testing.T, events []event.Event, calls []extension.UsageRecord) {
	t.Helper()
	ctx := context.Background()
	for _, e := range events {
		if err := h.events.Record(ctx, e); err != nil {
			t.Fatalf("record event %d: %v", e.Sequence, err)
		}
	}
	for _, call := range calls {
		if err := h.usage.Record(ctx, call); err != nil {
			t.Fatalf("record call %s: %v", call.ID, err)
		}
	}
}

func byName(spans tracetest.SpanStubs) map[string][]tracetest.SpanStub {
	named := map[string][]tracetest.SpanStub{}
	for _, span := range spans {
		named[span.Name] = append(named[span.Name], span)
	}
	return named
}

func attr(span tracetest.SpanStub, key string) (attribute.Value, bool) {
	for _, kv := range span.Attributes {
		if string(kv.Key) == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

func TestARunMakesOneTraceOfItsRunStagesChecksAndCalls(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "", nil)
	events, calls := runOf()
	h.feed(t, events, calls)
	spans := byName(h.spans.GetSpans())
	if len(spans[spanRun]) != 1 || len(spans[spanStage]) != 2 || len(spans[spanCheck]) != 2 || len(spans[spanModelCall]) != 2 || len(h.spans.GetSpans()) != 7 {
		t.Fatalf("spans by name: run %d, stage %d, check %d, call %d of %d; want 1, 2, 2, 2 of 7: a tool event or a run's creation makes none",
			len(spans[spanRun]), len(spans[spanStage]), len(spans[spanCheck]), len(spans[spanModelCall]), len(h.spans.GetSpans()))
	}
	task := traceID("install", "task-1")
	for _, span := range h.spans.GetSpans() {
		if span.SpanContext.TraceID() != task {
			t.Errorf("%s is in trace %s, want the task's %s", span.Name, span.SpanContext.TraceID(), task)
		}
	}
	run := spans[spanRun][0]
	if run.Parent.IsValid() || run.SpanContext.SpanID() != spanID("install", spanRun, "run-1") {
		t.Errorf("the run span is %s under %s, want a root with its derived ID", run.SpanContext.SpanID(), run.Parent.SpanID())
	}
	if !run.StartTime.Equal(now.Add(-time.Hour)) || !run.EndTime.Equal(now.Add(-47*time.Minute)) || run.Status.Code != codes.Error {
		t.Errorf("the run span ran %v to %v with %+v, want its creation to its end, failed", run.StartTime, run.EndTime, run.Status)
	}
	stages := map[string]tracetest.SpanStub{}
	for _, span := range spans[spanStage] {
		value, _ := attr(span, keyStage)
		stages[value.AsString()] = span
		if span.Parent.SpanID() != run.SpanContext.SpanID() {
			t.Errorf("stage %s is under %s, want the run", value.AsString(), span.Parent.SpanID())
		}
	}
	implement, verify := stages["implement"], stages["verify"]
	if implement.SpanContext.SpanID() != spanID("install", spanStage, "run-1", "run-1-implement") || implement.Status.Code != codes.Ok ||
		!implement.StartTime.Equal(now.Add(-59*time.Minute)) {
		t.Errorf("the implement attempt: %+v", implement)
	}
	if verify.Status.Code != codes.Error || verify.Status.Description != "unknown" {
		t.Errorf("the failed verify attempt has status %+v, want an error named by its code", verify.Status)
	}
	for _, check := range spans[spanCheck] {
		position, _ := attr(check, keyCheckPosition)
		outcome, _ := attr(check, keyOutcome)
		exit, _ := attr(check, keyCheckExitCode)
		if check.Parent.SpanID() != verify.SpanContext.SpanID() {
			t.Errorf("check %d is under %s, want the verify attempt", position.AsInt64(), check.Parent.SpanID())
		}
		switch position.AsInt64() {
		case 1:
			if outcome.AsString() != checkPassed || exit.AsInt64() != 0 || check.Status.Code != codes.Ok || check.EndTime.Sub(check.StartTime) != 2500*time.Millisecond {
				t.Errorf("the passing check: %+v", check)
			}
		case 2:
			if outcome.AsString() != checkFailed || exit.AsInt64() != 1 || check.Status.Code != codes.Error {
				t.Errorf("the failing check: %+v", check)
			}
		}
	}
	callsByKind := map[string]tracetest.SpanStub{}
	for _, span := range spans[spanModelCall] {
		kind, _ := attr(span, keyCallKind)
		callsByKind[kind.AsString()] = span
	}
	worker, planning := callsByKind["worker"], callsByKind["orchestrator"]
	if worker.Parent.SpanID() != implement.SpanContext.SpanID() || !worker.StartTime.Equal(calls[1].StartedAt) || !worker.EndTime.Equal(calls[1].FinishedAt) {
		t.Errorf("the worker's call is under %s from %v to %v, want its attempt over its own times", worker.Parent.SpanID(), worker.StartTime, worker.EndTime)
	}
	if planning.Parent.IsValid() || planning.Status.Code != codes.Error || planning.Status.Description != "timed-out" {
		t.Errorf("the planning call is under %s with %+v, want a root of the task's trace that timed out", planning.Parent.SpanID(), planning.Status)
	}
	for key, want := range map[string]any{
		keyTokensPrefix + "input": int64(100), keyTokensPrefix + "cache_read": int64(5_000), keyTokensPrefix + "reasoning": int64(30),
		keyCostMicros: int64(125_000), keyCostSource: "reported", keyModel: "claude-sonnet-5-5", keyAttempt: "run-1-implement",
		"gen_ai.usage.input_tokens": int64(7_100), "gen_ai.request.model": "sonnet", "gen_ai.response.model": "claude-sonnet-5-5", "gen_ai.operation.name": "invoke_agent",
	} {
		value, ok := attr(worker, key)
		if !ok || value.AsInterface() != want {
			t.Errorf("the worker's call has %s = %v, want %v", key, value.AsInterface(), want)
		}
	}
	if _, ok := attr(planning, keyCostMicros); ok {
		t.Error("a call with an unknown cost carries a cost")
	}
}

// Nothing a span carries is the principal, a path, or a tool's name, which
// the records hold and the export leaves on the machine.
func TestNoSpanCarriesThePrincipalOrAPath(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "", nil)
	events, calls := runOf()
	h.feed(t, events, calls)
	for _, span := range h.spans.GetSpans() {
		for _, kv := range span.Attributes {
			if text := kv.Value.String(); text == "ada" || strings.Contains(text, "internal/secret.go") || text == "Read" {
				t.Errorf("%s carries %s = %q", span.Name, kv.Key, text)
			}
		}
	}
}

// The same record always makes the same span, so a record the outbox
// offers again is sent again under its IDs, while its metrics are only
// counted once.
func TestARedeliveredRecordSendsTheSameSpan(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "", nil)
	events, calls := runOf()
	h.feed(t, events, calls)
	first := h.spans.GetSpans()
	firstTotals := h.metricTotals(t)
	h.spans.Reset()
	h.feed(t, events, calls)
	again := h.spans.GetSpans()
	againTotals := h.metricTotals(t)
	if len(first) != len(again) {
		t.Fatalf("sent %d spans, then %d", len(first), len(again))
	}
	for index := range first {
		if first[index].SpanContext.SpanID() != again[index].SpanContext.SpanID() || first[index].SpanContext.TraceID() != again[index].SpanContext.TraceID() ||
			first[index].Parent.SpanID() != again[index].Parent.SpanID() || !first[index].StartTime.Equal(again[index].StartTime) {
			t.Errorf("span %d changed on redelivery: %+v, then %+v", index, first[index].SpanContext, again[index].SpanContext)
		}
	}
	for name, want := range firstTotals {
		if got := againTotals[name]; got != want {
			t.Errorf("metric %s changed on redelivery: got %v, want %v", name, got, want)
		}
	}
}

// metricTotals sums each counter's values and each histogram's sample counts
// across all attribute sets, so a test can verify redelivery does not inflate
// metrics.
func (h harness) metricTotals(t *testing.T) map[string]float64 {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := h.reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	totals := map[string]float64{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					totals[m.Name] += float64(point.Count)
				}
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					totals[m.Name] += float64(point.Value)
				}
			case metricdata.Sum[float64]:
				for _, point := range data.DataPoints {
					totals[m.Name] += point.Value
				}
			}
		}
	}
	return totals
}

func TestIDsAreDerivedFromTheRecordAndNeverZero(t *testing.T) {
	t.Parallel()
	firstTrace, firstSpan := traceID("a", "task"), spanID("a", spanRun, "run")
	if firstTrace != traceID("a", "task") || firstSpan != spanID("a", spanRun, "run") {
		t.Fatal("the same parts give other IDs")
	}
	distinct := map[string]bool{}
	for _, id := range []string{
		spanID("a", spanRun, "run").String(), spanID("b", spanRun, "run").String(), spanID("a", spanStage, "run").String(),
		spanID("a", spanStage, "run", "attempt").String(), spanID("a", spanStage, "runattempt").String(), spanID("a", spanCheck, "run", "attempt", "1").String(),
	} {
		if distinct[id] {
			t.Fatalf("two spans share ID %s", id)
		}
		distinct[id] = true
	}
	if !traceID("", "").IsValid() || !spanID("", "").IsValid() {
		t.Fatal("an ID is all zeros")
	}
}

// A record that ended longer ago than maxAge, as a usage sink's first
// backfill holds, is taken without being exported, and counted.
func TestARecordPastMaxAgeIsCountedNotExported(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "maxAge: 1h\n", nil)
	_, calls := runOf()
	old := calls[1]
	old.StartedAt, old.FinishedAt = now.Add(-3*time.Hour), now.Add(-2*time.Hour)
	if err := h.usage.Record(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	// Redelivering the same old record must not increment skipped a second time.
	if err := h.usage.Record(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if spans := h.spans.GetSpans(); len(spans) != 0 {
		t.Fatalf("an old record was exported: %+v", spans)
	}
	points := h.metrics(t)
	if len(points[metricCallDuration]) != 0 || len(points[metricRecordsSkipped]) != 1 {
		t.Fatalf("an old record was measured, or not counted as skipped: %v", points)
	}
	if got := h.metricTotals(t)[metricRecordsSkipped]; got != 1 {
		t.Fatalf("skipped count = %v, want 1", got)
	}
	if kind, _ := points[metricRecordsSkipped][0].Value(keyRecordKind); kind.AsString() != recordKindUsage {
		t.Fatalf("the skipped record is counted as %q", kind.AsString())
	}
}

// allowed are the attributes a default metric may carry.
var allowed = []string{keyOutcome, keyErrorCode, keyCallKind, keyCostSource, keyTokenType, keyRuntime, keyModel, keyRecordKind}

func TestDefaultMetricsCarryOnlyBoundedAttributes(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "", nil)
	events, calls := runOf()
	h.feed(t, events, calls)
	points := h.metrics(t)
	for _, name := range []string{metricRunDuration, metricStageDuration, metricCheckDuration, metricCallDuration, metricCallTokens, metricCallCost, metricCallPremium} {
		if len(points[name]) == 0 {
			t.Errorf("%s recorded nothing", name)
		}
		for _, set := range points[name] {
			for _, kv := range set.ToSlice() {
				if !slices.Contains(allowed, string(kv.Key)) {
					t.Errorf("%s carries %s by default", name, kv.Key)
				}
			}
		}
	}
}

func TestMetricAttributesAddOnlyWhatTheyName(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "metrics:\n  attributes: [project, agent]\n", nil)
	events, calls := runOf()
	h.feed(t, events, calls)
	points := h.metrics(t)
	for _, set := range points[metricCallDuration] {
		if project, ok := set.Value(keyProject); !ok || project.AsString() != "project" {
			t.Errorf("a call's duration has no project: %v", set.ToSlice())
		}
		if _, ok := set.Value(keyAgent); !ok {
			t.Errorf("a call's duration has no agent: %v", set.ToSlice())
		}
		if _, ok := set.Value(keyStage); ok {
			t.Errorf("a call's duration has the stage, which was not asked for: %v", set.ToSlice())
		}
	}
}

// A malformed OTEL_RESOURCE_ATTRIBUTES leaves out what it could not read:
// export goes on with the rest. It changes the process's environment, so
// the test is not parallel.
func TestAMalformedResourceVariableStillExports(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment=prod,malformed")
	h := newHarness(t, "", nil)
	_, calls := runOf()
	if err := h.usage.Record(context.Background(), calls[1]); err != nil {
		t.Fatalf("a malformed resource variable stopped export: %v", err)
	}
	if spans := h.spans.GetSpans(); len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
}

// A record taken while export is off is accepted, and nothing is built.
func TestWithNoEndpointEveryRecordIsTakenAndNothingSent(t *testing.T) {
	t.Parallel()
	x := &exporter{now: func() time.Time { return now }, getenv: func(string) string { return "" }}
	registrar := &fakeRegistrar{}
	if err := x.Register(registrar); err != nil {
		t.Fatal(err)
	}
	if err := x.Configure(yaml.Node{}); err != nil {
		t.Fatal(err)
	}
	events, calls := runOf()
	for _, e := range events {
		if err := registrar.events.Record(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	if err := registrar.usage.Record(context.Background(), calls[0]); err != nil {
		t.Fatal(err)
	}
	if built := x.current(); built.tracing != nil || built.metering != nil {
		t.Fatal("export is off, yet providers were built")
	}
	if len(registrar.capabilities) != 1 || registrar.capabilities[0].ID != "otel.export" {
		t.Fatalf("capabilities = %+v", registrar.capabilities)
	}
}
