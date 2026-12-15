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
	"math"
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
	// State is the attempt's state when its events are backfilled, which
	// says how an attempt stored before error codes existed ended. Empty
	// when an event is appended live.
	State string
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
// backend sets. last says that, when backfilled, the event is the last its
// attempt stored, so an error stored before codes existed ends the
// attempt if the attempt failed.
func Facts(stored domain.RunEvent, attempt Attempt, prior Prior, last bool) event.Event {
	facts := event.Event{
		SchemaVersion:   event.SchemaVersion,
		Run:             attempt.Run,
		Time:            stored.Timestamp.UTC().Format(TimeLayout),
		Project:         attempt.Project,
		Task:            attempt.Task,
		Round:           max(attempt.Round, 1),
		Stage:           attempt.Stage,
		Attempt:         attempt.ID,
		AttemptNumber:   max(attempt.Number, 1),
		AttemptSequence: stored.Sequence,
		Runtime:         attempt.Runtime,
		Model:           attempt.Model,
	}
	facts.Kind, facts.Outcome = kindOf(stored, attempt, prior, last)
	if facts.Kind != event.KindStageStarted {
		facts.Parent = prior.Started
	}
	switch facts.Kind {
	case event.KindStageWarning, event.KindStageError:
		facts.Error = &event.Error{Code: codeOf(stored)}
	case event.KindStageFinished:
		if facts.Outcome != event.OutcomeSucceeded {
			facts.Error = &event.Error{Code: codeOf(stored)}
		}
		if prior.Started > 0 {
			duration := max(stored.Timestamp.Sub(prior.StartedAt).Milliseconds(), 0)
			facts.DurationMs = &duration
		}
	case event.KindStageTool, event.KindStageFile:
		facts.Tool = toolOf(stored)
	case event.KindTrackerWrite:
		write, _ := TrackerWrite(stored)
		facts.Tracker = &event.Tracker{Tracker: write.Tracker, Action: write.Action, Issue: write.Issue, Outcome: write.Outcome}
	}
	if stored.Usage != nil && (facts.Kind == event.KindStageUsage || facts.Kind == event.KindStageFinished) {
		facts.Usage = usageOf(*stored.Usage)
	}
	if facts.Kind != event.KindStageOther {
		facts.Refs = refsOf(stored)
	}
	return facts
}

// finalCodes end the attempt they are reported in.
var finalCodes = map[event.ErrorCode]bool{
	event.CodeCancelled:    true,
	event.CodeWorkerExited: true,
	event.CodeWorkerFailed: true,
}

func kindOf(stored domain.RunEvent, attempt Attempt, prior Prior, last bool) (event.Kind, event.Outcome) {
	if _, ok := TrackerWrite(stored); ok {
		return event.KindTrackerWrite, ""
	}
	switch stored.Kind {
	case domain.EventLifecycle:
		if prior.Started == 0 {
			return event.KindStageStarted, ""
		}
		return event.KindStageOther, ""
	case domain.EventMessage:
		return event.KindStageMessage, ""
	case domain.EventTool:
		return event.KindStageTool, ""
	case domain.EventFile:
		return event.KindStageFile, ""
	case domain.EventUsage:
		return event.KindStageUsage, ""
	case domain.EventWarning:
		return event.KindStageWarning, ""
	case domain.EventComplete:
		return event.KindStageFinished, event.OutcomeSucceeded
	case domain.EventError:
		code := event.ErrorCode(stored.Code)
		if finalCodes[code] {
			if code == event.CodeCancelled {
				return event.KindStageFinished, event.OutcomeCancelled
			}
			return event.KindStageFinished, event.OutcomeFailed
		}
		// Stored before codes existed: the last event of an attempt that
		// did not succeed is what ended it.
		if stored.Code == "" && last {
			if outcome, ok := endedBy(attempt.State); ok {
				return event.KindStageFinished, outcome
			}
		}
		return event.KindStageError, ""
	}
	return event.KindStageOther, ""
}

// endedBy is the outcome of an attempt that ended in state without
// succeeding.
func endedBy(state string) (event.Outcome, bool) {
	switch state {
	case "failed":
		return event.OutcomeFailed, true
	case "cancelled":
		return event.OutcomeCancelled, true
	case "interrupted":
		return event.OutcomeInterrupted, true
	}
	return "", false
}

// codeOf is the event's code, or CodeUnknown for one stored before codes
// existed or one Inkuna does not define, so the closed set stays closed.
func codeOf(stored domain.RunEvent) event.ErrorCode {
	for _, code := range event.ErrorCodes() {
		if string(code) == stored.Code {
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
		InputTokens:      int64(usage.InputTokens),
		CacheWriteTokens: int64(usage.CacheWriteTokens + usage.LongCacheWriteTokens),
		CacheReadTokens:  int64(usage.CacheReadTokens),
		OutputTokens:     int64(usage.OutputTokens),
		Turns:            int64(usage.Turns),
		PremiumRequests:  usage.PremiumRequests,
	}
	if usage.ReportedCents > 0 {
		micros := int64(math.Round(usage.ReportedCents * 10_000))
		facts.CostMicros = &micros
		facts.CostSource = event.CostReported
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
