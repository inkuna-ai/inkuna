package otel

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// The metric names ADR-020 defines.
const (
	metricRunDuration        = "inkuna.run.duration"
	metricStageDuration      = "inkuna.stage.duration"
	metricCheckDuration      = "inkuna.check.duration"
	metricCallDuration       = "inkuna.model_call.duration"
	metricCallTokens         = "inkuna.model_call.tokens"
	metricCallCost           = "inkuna.model_call.cost"
	metricCallPremium        = "inkuna.model_call.premium_requests"
	metricRecordsSkipped     = "inkuna.otel.records.skipped"
	recordKindEvent          = "event"
	recordKindUsage          = "usage"
	microsPerDollar          = 1_000_000
	thousandthsPerRequest    = 1_000
	millisecondsPerSecond    = 1_000
	optionalAttributeAgent   = "agent"
	optionalAttributeStage   = "stage"
	optionalAttributeProject = "project"
)

// durationBuckets are in seconds, from a quick check to a run that waited
// hours on a review.
var durationBuckets = []float64{0.1, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200, 14400, 28800, 86400}

// instruments are the metrics a meter records.
type instruments struct {
	runDuration, stageDuration, checkDuration, callDuration metric.Float64Histogram
	tokens                                                  metric.Int64Counter
	cost, premium                                           metric.Float64Counter
	skipped                                                 metric.Int64Counter
	// optional are the attributes metrics.attributes added.
	optional map[string]bool
}

func newInstruments(meter metric.Meter, optional map[string]bool) (*instruments, error) {
	made := &instruments{optional: optional}
	var err error
	histogram := func(name, description string) metric.Float64Histogram {
		if err != nil {
			return nil
		}
		var instrument metric.Float64Histogram
		instrument, err = meter.Float64Histogram(name, metric.WithUnit("s"), metric.WithDescription(description), metric.WithExplicitBucketBoundaries(durationBuckets...))
		return instrument
	}
	made.runDuration = histogram(metricRunDuration, "How long each run took, from its creation to its end.")
	made.stageDuration = histogram(metricStageDuration, "How long each stage attempt took.")
	made.checkDuration = histogram(metricCheckDuration, "How long each check took.")
	made.callDuration = histogram(metricCallDuration, "How long each model call took.")
	if err != nil {
		return nil, fmt.Errorf("make the duration metrics: %w", err)
	}
	if made.tokens, err = meter.Int64Counter(metricCallTokens, metric.WithUnit("{token}"), metric.WithDescription("Tokens model calls used, by type.")); err != nil {
		return nil, fmt.Errorf("make %s: %w", metricCallTokens, err)
	}
	if made.cost, err = meter.Float64Counter(metricCallCost, metric.WithUnit("USD"), metric.WithDescription("What model calls with a known cost cost, in US dollars.")); err != nil {
		return nil, fmt.Errorf("make %s: %w", metricCallCost, err)
	}
	if made.premium, err = meter.Float64Counter(metricCallPremium, metric.WithUnit("{request}"), metric.WithDescription("Premium requests model calls used, where a runtime bills in them.")); err != nil {
		return nil, fmt.Errorf("make %s: %w", metricCallPremium, err)
	}
	if made.skipped, err = meter.Int64Counter(metricRecordsSkipped, metric.WithUnit("{record}"), metric.WithDescription("Records taken without being exported, since they ended longer ago than maxAge.")); err != nil {
		return nil, fmt.Errorf("make %s: %w", metricRecordsSkipped, err)
	}
	return made, nil
}

// labels builds a metric's attributes. Every value is from a closed set or
// from configuration a person wrote; an empty one is left out.
type labels []attribute.KeyValue

func (list labels) with(key, value string) labels {
	if value == "" {
		return list
	}
	return append(list, attribute.String(key, value))
}

// opt adds an attribute metrics.attributes named, and only then.
func (made *instruments) opt(list labels, name, key, value string) labels {
	if !made.optional[name] {
		return list
	}
	return list.with(key, value)
}

func seconds(milliseconds int64) float64 { return float64(milliseconds) / millisecondsPerSecond }

// recordEvent records what a run event measures: a run's, an attempt's, or a
// check's duration.
func (made *instruments) recordEvent(ctx context.Context, record event.Event) {
	project := made.opt(nil, optionalAttributeProject, keyProject, record.Project)
	var code string
	if record.Error != nil {
		code = string(record.Error.Code)
	}
	switch {
	case record.Kind == event.KindRunFinished && record.DurationMs != nil:
		list := project.with(keyOutcome, string(record.Outcome))
		made.runDuration.Record(ctx, seconds(*record.DurationMs), metric.WithAttributes(list...))
	case record.Kind == event.KindStageFinished && record.DurationMs != nil:
		list := made.opt(project, optionalAttributeStage, keyStage, record.Stage).with(keyOutcome, string(record.Outcome)).with(keyRuntime, record.Runtime).with(keyErrorCode, code)
		made.stageDuration.Record(ctx, seconds(*record.DurationMs), metric.WithAttributes(list...))
	case record.Check != nil && (record.Kind == event.KindStageResult || record.Kind == event.KindStageError):
		outcome := checkPassed
		if record.Kind == event.KindStageError {
			outcome = checkFailed
		}
		list := made.opt(project, optionalAttributeStage, keyStage, record.Stage).with(keyOutcome, outcome)
		made.checkDuration.Record(ctx, seconds(record.Check.DurationMs), metric.WithAttributes(list...))
	}
}

// recordUsage records what a model call used and cost.
func (made *instruments) recordUsage(ctx context.Context, record extension.UsageRecord) {
	list := made.opt(nil, optionalAttributeProject, keyProject, record.Project)
	list = made.opt(list, optionalAttributeAgent, keyAgent, record.Agent)
	list = made.opt(list, optionalAttributeStage, keyStage, record.Step)
	list = list.with(keyCallKind, record.Kind).with(keyRuntime, record.Runtime).with(keyModel, modelOf(record)).with(keyOutcome, record.Outcome)
	list = list.with(keyCostSource, cmpOr(record.Cost.Source, "unknown"))
	took := max(record.FinishedAt.Sub(record.StartedAt).Seconds(), 0)
	made.callDuration.Record(ctx, took, metric.WithAttributes(list...))
	tokens := record.Tokens
	counts := []struct {
		kind  string
		count int
	}{{"input", tokens.Input}, {"cache_write", tokens.CacheWrite}, {"cache_read", tokens.CacheRead}, {"output", tokens.Output}}
	if tokens.Reasoning != nil {
		counts = append(counts, struct {
			kind  string
			count int
		}{"reasoning", *tokens.Reasoning})
	}
	for _, count := range counts {
		if count.count > 0 {
			made.tokens.Add(ctx, int64(count.count), metric.WithAttributes(append(list, attribute.String(keyTokenType, count.kind))...))
		}
	}
	if priced(record.Cost.Source) && record.Cost.Micros > 0 {
		made.cost.Add(ctx, float64(record.Cost.Micros)/microsPerDollar, metric.WithAttributes(list...))
	}
	if record.PremiumMilli > 0 {
		made.premium.Add(ctx, float64(record.PremiumMilli)/thousandthsPerRequest, metric.WithAttributes(list...))
	}
}
