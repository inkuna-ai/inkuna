// Package event is the run event envelope: what happened in a run, as facts
// a reader on any machine can keep, without a transcript. It is decided in
// docs/adr/009-store-behind-an-interface.md, which restates ADR-007.
//
// An event names its run, the stage and attempt it belongs to, its kind,
// outcome, timing, usage, and references. It never carries message text, a
// prompt, tool arguments or output, an error's message, a person's answer,
// or a secret: no field can hold free text from a run.
//
// The package is a leaf. It imports nothing else from Inkuna, so the
// engine, the CLI, a benchmark, and an extension can all use it. A reader
// accepts a kind, a field, or a value in an open set that it does not know.
package event

// SchemaVersion is the envelope's version. Adding a kind, an optional
// field, or a value to an open set keeps it. Removing or renaming a field,
// changing a field's type, unit, or meaning, or adding a value to a closed
// set (Outcome, ErrorCode, GateKind, Verdict) changes it.
const SchemaVersion = 1

// Event is one thing that happened in a run. Fields without omitempty are
// always present. An optional field is left out when it does not apply,
// never sent as null or empty.
type Event struct {
	SchemaVersion int `json:"schemaVersion"`
	// Installation is the data directory's installation ID. With Run and
	// Sequence it names the event uniquely across machines.
	Installation string `json:"installation"`
	Run          string `json:"run"`
	// Sequence is the event's place in its run, from 1, across every stage,
	// attempt, and round. It only increases; a reader must not assume there
	// are no gaps.
	Sequence int64 `json:"sequence"`
	// Time is when it happened, RFC 3339 in UTC with nanoseconds.
	Time    string `json:"time"`
	Kind    Kind   `json:"kind"`
	Project string `json:"project"`
	Task    string `json:"task"`
	// Round is the run's round, from 1. A request for changes starts the
	// next.
	Round int `json:"round"`

	// Stage, Attempt, AttemptNumber, AttemptSequence, and Runtime are set
	// on events about a stage's attempt.
	Stage   string `json:"stage,omitempty"`
	Attempt string `json:"attempt,omitempty"`
	// AttemptNumber is which try at the stage this is in its round, from 1.
	AttemptNumber int `json:"attemptNumber,omitempty"`
	// AttemptSequence is the event's number within its attempt.
	AttemptSequence int64  `json:"attemptSequence,omitempty"`
	Runtime         string `json:"runtime,omitempty"`
	// Model is the model the runtime reported using, when known.
	Model string `json:"model,omitempty"`

	// Parent is the Sequence of the event this one follows from, when
	// there is one: a stage event's attempt's KindStageStarted.
	Parent int64 `json:"parent,omitempty"`
	// Outcome and DurationMs are set on KindStageFinished and
	// KindRunFinished. DurationMs is whole milliseconds from the matching
	// start, when that start is known.
	Outcome    Outcome `json:"outcome,omitempty"`
	DurationMs *int64  `json:"durationMs,omitempty"`
	// ActiveMs is set on KindRunFinished: the run's active time in whole
	// milliseconds, its working time without waits for a person or time
	// Inkuna was not running, across all its rounds. DurationMs is then the
	// elapsed time since KindRunCreated. Runs that finished before Inkuna
	// kept it have none.
	ActiveMs *int64 `json:"activeMs,omitempty"`
	// Error is set on failures and warnings: a code, never the message.
	Error *Error `json:"error,omitempty"`
	// Tool is the name of the tool a KindStageTool event used.
	Tool  string `json:"tool,omitempty"`
	Usage *Usage `json:"usage,omitempty"`
	Refs  *Refs  `json:"refs,omitempty"`
	// Gate is what the run waits on, set on KindRunWaiting and
	// KindRunDecided.
	Gate    *Gate    `json:"gate,omitempty"`
	Tracker *Tracker `json:"tracker,omitempty"`
	// Check is the check a KindStageResult or KindStageError of an
	// evaluation stage reports, set only on those.
	Check *Check `json:"check,omitempty"`
	// Cause is why the round started, set on KindRunStarted. Rounds that
	// started before Inkuna recorded it have none.
	Cause Cause `json:"cause,omitempty"`
	// Limit is the limit a KindRunLimited run reached, set only on it.
	Limit *Limit `json:"limit,omitempty"`
	// Correlation ties the event to other records, when there are any.
	Correlation *Correlation `json:"correlation,omitempty"`
}

// Kind is what happened, as scope.what. The scope is the run, a stage's
// attempt, or an outside system.
type Kind string

const (
	KindRunCreated Kind = "run.created"
	// KindRunQueued is the run beginning to wait for a task slot, and
	// KindRunDequeued the run getting one, each time it does: when it is
	// created, continued, or approved at a review.
	KindRunQueued     Kind = "run.queued"
	KindRunDequeued   Kind = "run.dequeued"
	KindRunStarted    Kind = "run.started"
	KindRunWaiting    Kind = "run.waiting"
	KindRunDecided    Kind = "run.decided"
	KindRunResumed    Kind = "run.resumed"
	KindRunCancelling Kind = "run.cancelling"
	// KindRunLimited is a run stopped at one of its limits, named by Limit.
	// It comes just before the run's KindRunFinished, whose outcome is
	// failed.
	KindRunLimited  Kind = "run.limited"
	KindRunFinished Kind = "run.finished"

	KindStageStarted Kind = "stage.started"
	KindStageMessage Kind = "stage.message"
	KindStageTool    Kind = "stage.tool"
	KindStageFile    Kind = "stage.file"
	KindStageUsage   Kind = "stage.usage"
	KindStageWarning Kind = "stage.warning"
	KindStageError   Kind = "stage.error"
	// KindStageResult is a result reported before the attempt ended, such
	// as a runtime's result or a passing check. It does not end the
	// attempt: only KindStageFinished does, once per attempt.
	KindStageResult Kind = "stage.result"
	// KindStageFinished is the attempt's end, with its outcome. Each
	// attempt has at most one.
	KindStageFinished Kind = "stage.finished"
	// KindStageOther is an event of a kind this version does not map. Only
	// its kind is published, so nothing is lost and nothing leaks.
	KindStageOther Kind = "stage.other"

	KindTrackerWrite Kind = "tracker.write"
)

// Kinds lists every Kind this version writes. Kind is an open set: a later
// version may add to it, and a reader accepts a kind it does not know.
func Kinds() []Kind {
	return []Kind{
		KindRunCreated, KindRunQueued, KindRunDequeued, KindRunStarted, KindRunWaiting, KindRunDecided, KindRunResumed, KindRunCancelling, KindRunLimited, KindRunFinished,
		KindStageStarted, KindStageMessage, KindStageTool, KindStageFile, KindStageUsage, KindStageWarning, KindStageError,
		KindStageResult, KindStageFinished, KindStageOther,
		KindTrackerWrite,
	}
}

// Cause is why a round of a run started. It is an open set: a later version
// may add to it, and a reader accepts a cause it does not know.
type Cause string

const (
	// CauseStart: the run started.
	CauseStart Cause = "start"
	// CauseChecks: checks failed and were sent back to a stage.
	CauseChecks Cause = "checks"
	// CauseChanges: a person requested changes.
	CauseChanges Cause = "changes"
	// CauseCheckRerun: a person asked for the checks to be run again.
	CauseCheckRerun Cause = "check-rerun"
	// CauseResume: a person resumed a stopped run.
	CauseResume Cause = "resume"
)

// Outcome is how an attempt or a run ended. It is a closed set.
type Outcome string

const (
	OutcomeSucceeded   Outcome = "succeeded"
	OutcomeFailed      Outcome = "failed"
	OutcomeCancelled   Outcome = "cancelled"
	OutcomeInterrupted Outcome = "interrupted"
)

// Outcomes lists every Outcome this version defines.
func Outcomes() []Outcome {
	return []Outcome{OutcomeSucceeded, OutcomeFailed, OutcomeCancelled, OutcomeInterrupted}
}

// Gate is something a run waits on a person for: a question, a permission,
// a sign-in, a check that failed, or a review. Never what was asked or
// answered.
type Gate struct {
	Kind GateKind `json:"kind"`
	// Stage is the stage the gate belongs to.
	Stage string `json:"stage,omitempty"`
	// ID names the decision: the inbox item that asks it.
	ID string `json:"id"`
	// Verdict is set on KindRunDecided.
	Verdict Verdict `json:"verdict,omitempty"`
}

// GateKind is what a gate asks for. It is a closed set.
type GateKind string

const (
	// GateInput is a question for a person, from a worker or a stage.
	GateInput GateKind = "input"
	// GatePermission asks to allow a command or a tool for the run.
	GatePermission GateKind = "permission"
	// GateSignIn asks a person to sign in to an MCP server of their own.
	GateSignIn GateKind = "sign-in"
	// GateCheck is a run paused because its checks failed in a way the
	// worker cannot fix.
	GateCheck GateKind = "check"
	// GateReview is a review gate.
	GateReview GateKind = "review"
)

// GateKinds lists every GateKind this version defines.
func GateKinds() []GateKind {
	return []GateKind{GateInput, GatePermission, GateSignIn, GateCheck, GateReview}
}

// Verdict is how a person answered a gate, never what they wrote. It is a
// closed set.
type Verdict string

const (
	// VerdictAnswered: a question or a paused check was answered.
	VerdictAnswered Verdict = "answered"
	// VerdictGranted: a permission or a sign-in was allowed.
	VerdictGranted Verdict = "granted"
	// VerdictRefused: a permission was denied or a sign-in skipped.
	VerdictRefused Verdict = "refused"
	// VerdictApproved: a review was approved.
	VerdictApproved Verdict = "approved"
	// VerdictChangesRequested: a review sent changes back.
	VerdictChangesRequested Verdict = "changes-requested"
)

// Verdicts lists every Verdict this version defines.
func Verdicts() []Verdict {
	return []Verdict{VerdictAnswered, VerdictGranted, VerdictRefused, VerdictApproved, VerdictChangesRequested}
}

// Error names what went wrong by a code, never by its message.
type Error struct {
	Code ErrorCode `json:"code"`
}

// ErrorCode is a closed set of what can go wrong in an attempt.
type ErrorCode string

const (
	// CodeCancelled: the attempt was cancelled.
	CodeCancelled ErrorCode = "cancelled"
	// CodeWorkerExited: the runtime's CLI exited with an error.
	CodeWorkerExited ErrorCode = "worker-exited"
	// CodeWorkerFailed: the CLI finished and reported a failure.
	CodeWorkerFailed ErrorCode = "worker-failed"
	// CodeRuntimeError: the CLI's own event stream reported an error.
	CodeRuntimeError ErrorCode = "runtime-error"
	// CodeMCPServer: an MCP server the stage was granted failed.
	CodeMCPServer ErrorCode = "mcp-server"
	// CodeOutputUnreadable: reading the CLI's output failed.
	CodeOutputUnreadable ErrorCode = "output-unreadable"
	// CodeMalformedOutput: a line of the CLI's output was not an event.
	CodeMalformedOutput ErrorCode = "malformed-output"
	// CodeOutputBudget: the CLI's output passed its budget.
	CodeOutputBudget ErrorCode = "output-budget"
	// CodeStderrBudget: the CLI's standard error passed its budget.
	CodeStderrBudget ErrorCode = "stderr-budget"
	// CodeLongLines: lines of output over the length limit were skipped.
	CodeLongLines ErrorCode = "long-lines"
	// CodeWorkerStderr: the CLI wrote a line to its standard error.
	CodeWorkerStderr ErrorCode = "worker-stderr"
	// CodeToolFailed: a tool the worker called reported a failure.
	CodeToolFailed ErrorCode = "tool-failed"
	// CodePermissionDenied: the runtime refused a tool the worker asked
	// for.
	CodePermissionDenied ErrorCode = "permission-denied"
	// CodeUnknown: an event stored before codes existed, or one whose
	// cause has no code.
	CodeUnknown ErrorCode = "unknown"
)

// ErrorCodes lists every ErrorCode this version defines.
func ErrorCodes() []ErrorCode {
	return []ErrorCode{
		CodeCancelled, CodeWorkerExited, CodeWorkerFailed, CodeRuntimeError, CodeMCPServer,
		CodeOutputUnreadable, CodeMalformedOutput, CodeOutputBudget, CodeStderrBudget, CodeLongLines,
		CodeWorkerStderr, CodeToolFailed, CodePermissionDenied, CodeUnknown,
	}
}

// Usage is what a model call or an attempt used. The counts are always
// present when Usage is.
type Usage struct {
	InputTokens      int64 `json:"inputTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	Turns            int64 `json:"turns"`
	// CostMicros is whole millionths of a US dollar, when the cost is
	// known, and CostSource says where it came from.
	CostMicros *int64     `json:"costMicros,omitempty"`
	CostSource CostSource `json:"costSource,omitempty"`
	// PremiumRequests is a runtime's own billing unit, where it bills in
	// one.
	PremiumRequests float64 `json:"premiumRequests,omitempty"`
}

// CostSource says where a cost came from.
type CostSource string

const (
	// CostReported is a cost the runtime reported.
	CostReported CostSource = "reported"
	// CostEstimated is a cost Inkuna priced from the tokens.
	CostEstimated CostSource = "estimated"
)

// Refs are references a reader can follow on the machine that ran the
// work, or match against another record. Never what they point at.
type Refs struct {
	// Artifacts are digests of artifacts the event produced or read.
	Artifacts []string `json:"artifacts,omitempty"`
	// Paths are files a tool read or changed, relative to the run's working
	// directory, with / as the separator. A path outside it, or an
	// absolute one, is left out.
	Paths []string `json:"paths,omitempty"`
}

// Tracker is a write to an issue tracker, as the audit tracker.write
// carries it.
type Tracker struct {
	Tracker string `json:"tracker,omitempty"`
	Action  string `json:"action,omitempty"`
	Issue   string `json:"issue,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

// Check is a command an evaluation stage ran as a check, by its place and
// how it ended. Never its command, its label, or its log, which can hold
// what a repository or a person wrote.
type Check struct {
	// Position is the check's place among its stage's commands, from 1.
	Position int `json:"position"`
	// DurationMs is whole milliseconds from its start to its end.
	DurationMs int64 `json:"durationMs"`
	// ExitCode is set when the command exited. One that could not start, or
	// that a signal stopped, has none.
	ExitCode *int `json:"exitCode,omitempty"`
}

// Limit is a limit a run reached, by its name and figures. Never a
// message.
type Limit struct {
	// Name is an open set: activeTime, calls, and cost, which a later
	// version may add to.
	Name string `json:"name"`
	// Max and Used are in the limit's unit: milliseconds for activeTime,
	// calls for calls, and millionths of a US dollar for cost.
	Max  int64 `json:"max"`
	Used int64 `json:"used"`
	// Unpriced is set only for cost: how many of the run's calls had no
	// known cost, so Used is a floor.
	Unpriced int `json:"unpriced,omitempty"`
}

// Correlation holds IDs that tie an event to other records. Each is set
// only when it exists.
type Correlation struct {
	// Operation is the operation ID of the request that caused the event.
	Operation  string `json:"operation,omitempty"`
	A2ATask    string `json:"a2aTask,omitempty"`
	A2AContext string `json:"a2aContext,omitempty"`
	// Call is the model call, which a usage record for the same call names
	// too.
	Call string `json:"call,omitempty"`
}
