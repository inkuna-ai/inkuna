// Package eventlog is the run event log's side of the store's interface
// (docs/adr/009-store-behind-an-interface.md): what a backend must do to
// keep a run's events, and the mapping from an event as the engine records
// it to the facts the log publishes. The mapping is the same for every
// backend; a backend supplies the attempt an event belongs to and stores
// the result.
package eventlog

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// Log keeps a run's events: each with its content, for the view, and its
// facts, for every other reader.
type Log interface {
	// AppendEvent stores an event of an attempt, with its content, and its
	// facts in the log, in one transaction: both are kept or neither is.
	// The event's Sequence is its number within its attempt. An event of an
	// attempt outside any run, such as a planning call's, is kept for the
	// view and not logged.
	AppendEvent(ctx context.Context, stored domain.RunEvent) error
	// FinishRun records how an attempt ended, with its handoff, and logs
	// its stage.finished in the same transaction. An attempt's first
	// finish is logged; a later one changes its state but logs nothing.
	FinishRun(ctx context.Context, attempt, state string, handoff domain.HandoffResult) error
	// RunEvents returns up to limit of a run's logged events whose Sequence
	// is after after, in order. A run the log does not hold is an error
	// wrapping domain.ErrNotFound.
	RunEvents(ctx context.Context, run string, after int64, limit int) ([]event.Event, error)
}

// Attempt is what an event's facts take from the attempt it belongs to and
// that attempt's run.
type Attempt struct {
	Run     string
	Project string
	Task    string
	Round   int
	Stage   string
	ID      string
	// Number is which try at the stage this attempt is in its round, from
	// 1.
	Number  int
	Runtime string
	// Model is the model the runtime reported using, when known.
	Model string
}

// Prior is what the log already holds for the attempt.
type Prior struct {
	// Started is the Sequence of the attempt's stage.started, or 0 when it
	// has none, and StartedAt its time.
	Started   int64
	StartedAt time.Time
}

// TimeLayout is how an event's time is written: RFC 3339 in UTC, always
// with nine digits of nanoseconds, so equal times are equal strings.
const TimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// Facts maps an event as the engine records it to the facts the log keeps:
// everything but the installation and the run-wide sequence, which the
// backend sets. No stored event ends an attempt: a runtime reports results
// and errors along the way, and so do a step's checks. The attempt ends
// when its state is finished (Finished).
func Facts(stored domain.RunEvent, attempt Attempt, prior Prior) event.Event {
	facts := base(attempt, stored.Timestamp)
	facts.AttemptSequence = stored.Sequence
	facts.Kind = kindOf(stored, prior)
	if facts.Kind != event.KindStageStarted {
		facts.Parent = prior.Started
	}
	switch facts.Kind {
	case event.KindStageWarning, event.KindStageError:
		facts.Error = &event.Error{Code: codeOf(stored.Code)}
	case event.KindStageTool, event.KindStageFile:
		facts.Tool = toolOf(stored)
	case event.KindTrackerWrite:
		write, _ := TrackerWrite(stored)
		facts.Tracker = &event.Tracker{Tracker: write.Tracker, Action: write.Action, Issue: write.Issue, Outcome: write.Outcome}
	}
	if stored.Check != nil && (facts.Kind == event.KindStageResult || facts.Kind == event.KindStageError) {
		facts.Check = checkOf(*stored.Check)
	}
	if stored.Usage != nil && facts.Kind == event.KindStageUsage {
		facts.Usage = usageOf(*stored.Usage)
	}
	if facts.Kind != event.KindStageOther {
		facts.Refs = refsOf(stored)
	}
	return facts
}

// Finished is the stage.finished of an attempt that ended in state at the
// given time, or false for a state that is not an end. code is the code of
// the last error the attempt logged, which a failure carries; without one
// a failure's code is unknown.
func Finished(attempt Attempt, prior Prior, state string, code event.ErrorCode, at time.Time) (event.Event, bool) {
	outcome, ok := outcomes[state]
	if !ok {
		return event.Event{}, false
	}
	facts := base(attempt, at)
	facts.Kind, facts.Outcome, facts.Parent = event.KindStageFinished, outcome, prior.Started
	if prior.Started > 0 {
		duration := max(at.Sub(prior.StartedAt).Milliseconds(), 0)
		facts.DurationMs = &duration
	}
	switch {
	case outcome == event.OutcomeSucceeded:
	case outcome == event.OutcomeCancelled && code == "":
		facts.Error = &event.Error{Code: event.CodeCancelled}
	default:
		facts.Error = &event.Error{Code: codeOf(string(code))}
	}
	return facts, true
}

// outcomes are the attempt states that end an attempt, and how.
var outcomes = map[string]event.Outcome{
	"completed":   event.OutcomeSucceeded,
	"failed":      event.OutcomeFailed,
	"cancelled":   event.OutcomeCancelled,
	"interrupted": event.OutcomeInterrupted,
}

// base is the facts every event of the attempt shares.
func base(attempt Attempt, at time.Time) event.Event {
	return event.Event{
		SchemaVersion: event.SchemaVersion,
		Run:           attempt.Run,
		Time:          at.UTC().Format(TimeLayout),
		Project:       attempt.Project,
		Task:          attempt.Task,
		Round:         max(attempt.Round, 1),
		Stage:         attempt.Stage,
		Attempt:       attempt.ID,
		AttemptNumber: max(attempt.Number, 1),
		Runtime:       attempt.Runtime,
		Model:         attempt.Model,
	}
}

func kindOf(stored domain.RunEvent, prior Prior) event.Kind {
	if _, ok := TrackerWrite(stored); ok {
		return event.KindTrackerWrite
	}
	switch stored.Kind {
	case domain.EventLifecycle:
		if prior.Started == 0 {
			return event.KindStageStarted
		}
		return event.KindStageOther
	case domain.EventMessage:
		return event.KindStageMessage
	case domain.EventTool:
		return event.KindStageTool
	case domain.EventFile:
		return event.KindStageFile
	case domain.EventUsage:
		return event.KindStageUsage
	case domain.EventWarning:
		return event.KindStageWarning
	case domain.EventComplete:
		return event.KindStageResult
	case domain.EventError:
		return event.KindStageError
	}
	return event.KindStageOther
}

// codeOf is code from the closed set, or CodeUnknown for an event stored
// before codes existed or a code Inkuna does not define, so the set stays
// closed.
func codeOf(stored string) event.ErrorCode {
	for _, code := range event.ErrorCodes() {
		if string(code) == stored {
			return code
		}
	}
	return event.CodeUnknown
}

// toolOf is the tool's name, when the runtime named it.
func toolOf(stored domain.RunEvent) string {
	if stored.Tool != "" {
		return stored.Tool
	}
	for _, read := range stored.Reads {
		if read.Tool != "" {
			return read.Tool
		}
	}
	return ""
}

func usageOf(usage domain.Usage) *event.Usage {
	facts := &event.Usage{
		InputTokens: int64(usage.InputTokens),
		// LongCacheWriteTokens are part of CacheWriteTokens already.
		CacheWriteTokens: int64(usage.CacheWriteTokens),
		CacheReadTokens:  int64(usage.CacheReadTokens),
		OutputTokens:     int64(usage.OutputTokens),
		Turns:            int64(usage.Turns),
		PremiumRequests:  domain.RequestsOf(usage.PremiumMilli),
	}
	if usage.ReportedMicros > 0 {
		micros := usage.ReportedMicros
		facts.CostMicros = &micros
		facts.CostSource = event.CostReported
	}
	return facts
}

func checkOf(check domain.CheckFacts) *event.Check {
	facts := &event.Check{Position: check.Position, DurationMs: max(check.Duration.Milliseconds(), 0)}
	if check.ExitCode != nil {
		code := *check.ExitCode
		facts.ExitCode = &code
	}
	return facts
}

func refsOf(stored domain.RunEvent) *event.Refs {
	var refs event.Refs
	if stored.Artifact != nil && stored.Artifact.Digest != "" {
		refs.Artifacts = []string{stored.Artifact.Digest}
	}
	seen := map[string]bool{}
	for _, read := range stored.Reads {
		for _, name := range read.Paths {
			if relative, ok := RelativePath(name); ok && !seen[relative] {
				seen[relative] = true
				refs.Paths = append(refs.Paths, relative)
			}
		}
	}
	if len(refs.Artifacts) == 0 && len(refs.Paths) == 0 {
		return nil
	}
	return &refs
}

// RelativePath is name as a path relative to the run's working directory,
// with / as the separator, or false when it is absolute or leaves the
// directory: such a path can name a person's home directory or another
// project, so the log never keeps it.
func RelativePath(name string) (string, bool) {
	name = strings.TrimSpace(strings.ReplaceAll(name, `\`, "/"))
	if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "~") || (len(name) >= 2 && name[1] == ':') {
		return "", false
	}
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

// TrackerWrite is the tracker write an event reports, which the engine puts
// in its payload as it was made, or as JSON once read back.
func TrackerWrite(stored domain.RunEvent) (domain.TrackerWrite, bool) {
	value, ok := stored.Payload["trackerWrite"]
	if !ok {
		return domain.TrackerWrite{}, false
	}
	if write, ok := value.(domain.TrackerWrite); ok {
		return write, true
	}
	data, err := json.Marshal(value)
	if err != nil {
		return domain.TrackerWrite{}, false
	}
	var write domain.TrackerWrite
	if err := json.Unmarshal(data, &write); err != nil {
		return domain.TrackerWrite{}, false
	}
	return write, true
}
