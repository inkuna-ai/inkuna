package otel

import (
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	genai "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// The attribute keys ADR-020 defines, in Inkuna's namespace. They are the
// contract; the gen_ai.* keys follow the semantic conventions the SDK pins.
// Those conventions are in development, and the newest the SDK has
// (v1.45.0) no longer define them, so genai is the last version that did.
const (
	keyInstallation  = "inkuna.installation"
	keyProject       = "inkuna.project"
	keyTask          = "inkuna.task"
	keyRun           = "inkuna.run"
	keyRound         = "inkuna.round"
	keyOutcome       = "inkuna.outcome"
	keyErrorCode     = "inkuna.error.code"
	keyStage         = "inkuna.stage"
	keyAttempt       = "inkuna.attempt"
	keyAttemptNumber = "inkuna.attempt.number"
	keyRuntime       = "inkuna.runtime"
	keyModel         = "inkuna.model"
	keyCheckPosition = "inkuna.check.position"
	keyCheckExitCode = "inkuna.check.exit_code"
	keyCall          = "inkuna.call"
	keyCallKind      = "inkuna.call.kind"
	keyCallTurn      = "inkuna.call.turn"
	keyAgent         = "inkuna.agent"
	keyCostMicros    = "inkuna.cost.micros"
	keyCostSource    = "inkuna.cost.source"
	keyConfidence    = "inkuna.usage.confidence"
	keyTokenType     = "inkuna.token.type"
	keyRecordKind    = "inkuna.record.kind"
	keyTokensPrefix  = "inkuna.tokens."
)

// The outcomes of a check, which the envelope says by the event's kind.
const (
	checkPassed = "passed"
	checkFailed = "failed"
)

// spanSpec is one span a record makes, before the SDK builds it.
type spanSpec struct {
	name   string
	trace  trace.TraceID
	span   trace.SpanID
	parent trace.SpanID // zero for a span at the root of its trace
	start  time.Time
	end    time.Time
	attrs  []attribute.KeyValue
	status codes.Code
	// description is the status's, an error code or an outcome, never a
	// message.
	description string
}

// attributes builds a list of attributes, leaving out empty strings, so a
// span carries only what its record has.
type attributes []attribute.KeyValue

func (list attributes) text(key, value string) attributes {
	if value == "" {
		return list
	}
	return append(list, attribute.String(key, value))
}

func (list attributes) number(key string, value int64) attributes {
	return append(list, attribute.Int64(key, value))
}

// spanOfEvent is the span a run event makes: a run's or an attempt's end,
// or a check's report. Any other kind makes none.
func spanOfEvent(record event.Event) (spanSpec, bool, error) {
	end, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return spanSpec{}, false, fmt.Errorf("event %d of run %s has time %q: %w", record.Sequence, record.Run, record.Time, err)
	}
	spec := spanSpec{trace: traceID(record.Installation, record.Task), end: end, start: end}
	common := attributes{}.text(keyInstallation, record.Installation).text(keyProject, record.Project).text(keyTask, record.Task).
		text(keyRun, record.Run).number(keyRound, int64(record.Round))
	attempt := func(list attributes) attributes {
		list = list.text(keyStage, record.Stage).text(keyAttempt, record.Attempt).text(keyRuntime, record.Runtime).text(keyModel, record.Model)
		if record.AttemptNumber > 0 {
			list = list.number(keyAttemptNumber, int64(record.AttemptNumber))
		}
		return list
	}
	var code string
	if record.Error != nil {
		code = string(record.Error.Code)
	}
	switch {
	case record.Kind == event.KindRunFinished:
		spec.name, spec.span = spanRun, spanID(record.Installation, spanRun, record.Run)
		spec.start = startOf(end, record.DurationMs)
		spec.attrs = common.text(keyOutcome, string(record.Outcome))
		spec.status, spec.description = statusOfOutcome(record.Outcome, code)
	case record.Kind == event.KindStageFinished && record.Attempt != "":
		spec.name, spec.span = spanStage, spanID(record.Installation, spanStage, record.Run, record.Attempt)
		spec.parent = spanID(record.Installation, spanRun, record.Run)
		spec.start = startOf(end, record.DurationMs)
		spec.attrs = attempt(common).text(keyOutcome, string(record.Outcome)).text(keyErrorCode, code)
		spec.status, spec.description = statusOfOutcome(record.Outcome, code)
	case record.Check != nil && record.Attempt != "" && (record.Kind == event.KindStageResult || record.Kind == event.KindStageError):
		position := fmt.Sprint(record.Check.Position)
		spec.name, spec.span = spanCheck, spanID(record.Installation, spanCheck, record.Run, record.Attempt, position)
		spec.parent = spanID(record.Installation, spanStage, record.Run, record.Attempt)
		spec.start = startOf(end, &record.Check.DurationMs)
		outcome := checkPassed
		if record.Kind == event.KindStageError {
			outcome = checkFailed
		}
		list := attempt(common).text(keyOutcome, outcome).text(keyErrorCode, code).number(keyCheckPosition, int64(record.Check.Position))
		if record.Check.ExitCode != nil {
			list = list.number(keyCheckExitCode, int64(*record.Check.ExitCode))
		}
		spec.attrs = list
		spec.status = codes.Ok
		if outcome == checkFailed {
			spec.status, spec.description = codes.Error, cmpOr(code, checkFailed)
		}
	default:
		return spanSpec{}, false, nil
	}
	return spec, true, nil
}

// spanOfUsage is the span of one model call. A worker's or a peer's sits
// under its attempt, or its run for a call stored before attempts were
// kept; a planning call is at the root of its task's trace.
func spanOfUsage(record extension.UsageRecord) spanSpec {
	trace := traceID(record.Installation, record.Task)
	if record.Task == "" {
		trace = traceID(record.Installation, "call/"+record.ID)
	}
	spec := spanSpec{name: spanModelCall, trace: trace, span: spanID(record.Installation, spanModelCall, record.ID), start: record.StartedAt, end: record.FinishedAt}
	switch {
	case record.Run != "" && record.Attempt != "":
		spec.parent = spanID(record.Installation, spanStage, record.Run, record.Attempt)
	case record.Run != "":
		spec.parent = spanID(record.Installation, spanRun, record.Run)
	}
	if spec.end.Before(spec.start) {
		spec.end = spec.start
	}
	tokens := record.Tokens
	list := attributes{}.text(keyInstallation, record.Installation).text(keyProject, record.Project).text(keyTask, record.Task).text(keyRun, record.Run).
		text(keyStage, record.Step).text(keyAttempt, record.Attempt).text(keyRuntime, record.Runtime).text(keyModel, modelOf(record)).
		text(keyCall, record.Call).text(keyCallKind, record.Kind).number(keyCallTurn, int64(record.Turn)).text(keyAgent, record.Agent).
		text(keyOutcome, record.Outcome).
		number(keyTokensPrefix+"input", int64(tokens.Input)).number(keyTokensPrefix+"cache_write", int64(tokens.CacheWrite)).
		number(keyTokensPrefix+"cache_read", int64(tokens.CacheRead)).number(keyTokensPrefix+"output", int64(tokens.Output))
	if tokens.Reasoning != nil {
		list = list.number(keyTokensPrefix+"reasoning", int64(*tokens.Reasoning))
	}
	list = list.text(keyCostSource, record.Cost.Source).text(keyConfidence, record.Confidence)
	if priced(record.Cost.Source) {
		list = list.number(keyCostMicros, record.Cost.Micros)
	}
	list = append(list, genai.GenAIOperationNameInvokeAgent,
		genai.GenAIUsageInputTokens(tokens.Input+tokens.CacheWrite+tokens.CacheRead), genai.GenAIUsageOutputTokens(tokens.Output),
		genai.GenAIUsageCacheReadInputTokens(tokens.CacheRead), genai.GenAIUsageCacheCreationInputTokens(tokens.CacheWrite))
	list = list.text(string(genai.GenAIRequestModelKey), record.Model).text(string(genai.GenAIResponseModelKey), record.ModelUsed).
		text(string(genai.GenAIAgentNameKey), record.Agent)
	spec.attrs = list
	switch record.Outcome {
	case "completed":
		spec.status = codes.Ok
	case "cancelled":
	default:
		spec.status, spec.description = codes.Error, record.Outcome
	}
	return spec
}

// modelOf is the model the stream named, else the one asked for: the one
// that priced the call.
func modelOf(record extension.UsageRecord) string {
	return cmpOr(record.ModelUsed, record.Model)
}

// priced is whether a cost source carries a figure.
func priced(source string) bool { return source == "reported" || source == "estimated" }

// startOf is an end less a duration, or the end itself when the start is not
// known.
func startOf(end time.Time, durationMs *int64) time.Time {
	if durationMs == nil || *durationMs <= 0 {
		return end
	}
	return end.Add(-time.Duration(*durationMs) * time.Millisecond)
}

// statusOfOutcome is a run's or an attempt's status: a failure or an
// interruption is an error named by its code, a cancellation is left unset.
func statusOfOutcome(outcome event.Outcome, code string) (codes.Code, string) {
	switch outcome {
	case event.OutcomeSucceeded:
		return codes.Ok, ""
	case event.OutcomeFailed, event.OutcomeInterrupted:
		return codes.Error, cmpOr(code, string(outcome))
	}
	return codes.Unset, ""
}
