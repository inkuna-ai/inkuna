package engine

import (
	"context"
	"encoding/json"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

// SchemaVersion is the version of every request and result this package
// defines. A request that leaves its SchemaVersion 0 means the engine's
// current one; an engine refuses one it does not know.
const SchemaVersion = 1

// Engine drives runs: it plans a task, lets a person revise the plan,
// starts it, follows it, answers what it waits on, and cancels or resumes
// it. A person approves a plan before it starts (docs/adr/011-approvals.md).
// It holds only operations that mean the same thing to an engine in
// this process and to a client of one in another
// (docs/adr/001-headless-engine-api.md); the rest are on *Local.
//
// A method that changes state or spends money takes a request with an
// OperationID: sending the same request with the same ID returns what the
// first one did, and does nothing twice. See docs/engine-api.md for how
// each caller uses it.
type Engine interface {
	// Plan plans a task, or a rerun of a stopped run (PlanRequest.From).
	Plan(ctx context.Context, request PlanRequest) (Plan, error)
	// Revise replaces a plan's document with an edited one, from the
	// digest the caller edited. It returns the plan under the same ID with
	// a new digest, or ErrPlanChanged when the plan moved on since.
	Revise(ctx context.Context, request ReviseRequest) (Plan, error)
	// Approve records a person's approval of the plan at the digest they
	// saw, after asking the policies. It starts nothing: Start does, from
	// the approval.
	Approve(ctx context.Context, request ApproveRequest) (Approval, error)
	// Start runs a plan from a pending approval, which it spends. It is
	// refused when the plan, or what governs it, changed since the approval
	// (ErrPlanChanged, or a Refusal with code approval), when the approval
	// was used or withdrawn, or when the caller may not start it.
	Start(ctx context.Context, request StartRequest) (Run, error)
	// Run reads one run.
	Run(ctx context.Context, id RunID) (Run, error)
	// Runs lists runs, newest first, a page at a time.
	Runs(ctx context.Context, query RunQuery) (RunPage, error)
	// RunEvents streams a run's events after the cursor: those stored,
	// then each as it happens, with no gap and no repeat. A cursor past
	// the run's last event is refused as invalid.
	RunEvents(ctx context.Context, id RunID, after Cursor) (EventStream, error)
	// Changes streams a notice of each change across the engine after the
	// cursor, or from now for the empty cursor. A reader reads what changed
	// again through Run or Decisions.
	Changes(ctx context.Context, query ChangeQuery, after Cursor) (ChangeStream, error)
	// Decisions lists what runs wait on a person for, and what was decided.
	Decisions(ctx context.Context, query DecisionQuery) ([]Decision, error)
	// Decide answers a pending decision with an answer of its kind.
	Decide(ctx context.Context, request DecideRequest) (Decision, error)
	// Cancel stops a run.
	Cancel(ctx context.Context, request CancelRequest) (Run, error)
	// Resume starts a stopped run again where it stopped.
	Resume(ctx context.Context, request ResumeRequest) (Run, error)
}

// PlanRequest asks for a plan of a task, or of a rerun of a stopped run.
type PlanRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Project       ProjectID   `json:"project"`
	// Task is what to do. It is left out for a rerun, which plans the
	// task of the run it is made from.
	Task *TaskRequest `json:"task,omitempty"`
	// From names the stopped run a rerun is planned from.
	From RunID `json:"from,omitempty"`
	// Rule, when set, names the rule that shapes the plan instead of the
	// one that matches the task.
	Rule string `json:"rule,omitempty"`
	// Restaff asks the orchestrator to staff the plan again even when an
	// identical plan's staffing is kept.
	Restaff bool `json:"restaff,omitempty"`
}

// TaskRequest is a task to plan.
type TaskRequest struct {
	Title              string   `json:"title,omitempty"`
	Objective          string   `json:"objective"`
	AcceptanceCriteria []string `json:"acceptanceCriteria,omitempty"`
	Constraints        []string `json:"constraints,omitempty"`
	Labels             []string `json:"labels,omitempty"`
	// Kind is the kind of task, such as implementation or review.
	Kind string `json:"kind,omitempty"`
	// Source is where the task came from, such as a tracker issue.
	Source *Source `json:"source,omitempty"`
}

// Source is where a task came from.
type Source struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference,omitempty"`
}

// Plan is a plan a person can look at, revise, and start: a typed summary,
// and the whole plan as a document.
type Plan struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            PlanID `json:"id"`
	// Digest names this version of the plan: the SHA-256, in hex, of the
	// document's canonical form. Revise changes it, and Start names it.
	Digest  string    `json:"digest"`
	Project ProjectID `json:"project"`
	Task    TaskID    `json:"task"`
	Title   string    `json:"title"`
	// From is the run a rerun is planned from.
	From   RunID   `json:"from,omitempty"`
	Rule   string  `json:"rule,omitempty"`
	Stages []Stage `json:"stages"`
	// Notes are Inkuna's own notes on the plan.
	Notes []string `json:"notes,omitempty"`
	// ConfigurationHash is the SHA-256, in hex, of the configuration the
	// plan was made under, as a run manifest computes it
	// (docs/adr/022-run-manifest.md). A run of the plan that carries
	// another ran under a configuration that changed since. It is empty for
	// a plan from before it was kept, or when it could not be read.
	ConfigurationHash string `json:"configurationHash,omitempty"`
	// Cost is what planning spent.
	Cost event.Usage `json:"cost"`
	// Document is the whole plan, the task and its workflow, as a JSON
	// object with its own documentVersion. A caller may edit any part of
	// it and send it to Revise; its fields are not promised one by one,
	// and the engine refuses a document it cannot read or validate.
	Document json.RawMessage `json:"document"`
}

// DryRun is a plan that was made and not saved: there is no plan or task to
// name, approve, or start.
type DryRun struct {
	SchemaVersion int       `json:"schemaVersion"`
	Project       ProjectID `json:"project"`
	Title         string    `json:"title"`
	Rule          string    `json:"rule,omitempty"`
	Stages        []Stage   `json:"stages"`
	// Notes are Inkuna's own notes on the plan.
	Notes []string `json:"notes,omitempty"`
	// ConfigurationHash is the configuration it was made under, as
	// Plan.ConfigurationHash.
	ConfigurationHash string `json:"configurationHash,omitempty"`
	// Cost is what planning spent: a dry run makes the real planning calls.
	Cost event.Usage `json:"cost"`
	// Document is the whole plan as Plan.Document holds one. Its IDs name
	// nothing stored, so Revise refuses it.
	Document json.RawMessage `json:"document"`
}

// Stage is one stage of a plan, as its summary shows it.
type Stage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Kind is what the stage does, such as agent, approval, or
	// evaluation.
	Kind       string   `json:"kind"`
	Agent      string   `json:"agent,omitempty"`
	Runtime    string   `json:"runtime,omitempty"`
	Model      string   `json:"model,omitempty"`
	Permission string   `json:"permission,omitempty"`
	DependsOn  []string `json:"dependsOn,omitempty"`
	// Commands are the argv of each check an evaluation stage runs, in
	// order: its rule's, or those found in the repository. One without any
	// checks nothing.
	Commands [][]string `json:"commands,omitempty"`
}

// ReviseRequest replaces a plan's document with an edited one.
type ReviseRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Plan          PlanID      `json:"plan"`
	// Digest is the plan's digest the edit was made from.
	Digest   string          `json:"digest"`
	Document json.RawMessage `json:"document"`
}

// ApproveRequest approves a plan at the digest the person saw.
type ApproveRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Plan          PlanID      `json:"plan"`
	Digest        string      `json:"digest"`
}

// Approval is a person's approval of one version of a plan, bound to that
// version, to a digest of what else governs a run of it, and to the person.
// It starts one run.
type Approval struct {
	SchemaVersion int        `json:"schemaVersion"`
	ID            ApprovalID `json:"id"`
	Plan          PlanID     `json:"plan"`
	Digest        string     `json:"digest"`
	// PolicyDigest digests what else governed a run of the plan when it was
	// approved: the repository's rules and tracker settings, the declared
	// runtimes and MCP servers, the plan's stage and server digests, and
	// the registered policies.
	PolicyDigest string `json:"policyDigest"`
	// Approver is the approving person's principal ID.
	Approver   string        `json:"approver"`
	ApprovedAt time.Time     `json:"approvedAt"`
	State      ApprovalState `json:"state"`
	// Run is the run the approval started, once used.
	Run RunID `json:"run,omitempty"`
}

// ApprovalState is where an approval is. It is a closed set.
type ApprovalState string

const (
	ApprovalPending   ApprovalState = "pending"
	ApprovalUsed      ApprovalState = "used"
	ApprovalWithdrawn ApprovalState = "withdrawn"
)

// StartRequest starts a run from a pending approval. Only its approver, or
// a caller the engine's configuration names, may.
type StartRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Approval      ApprovalID  `json:"approval"`
	// Resume says how a plan made from a stopped run goes on. It is left
	// out for any other plan.
	Resume *ResumeFrom `json:"resume,omitempty"`
}

// ResumeFrom is how a rerun goes on from the run it was planned from.
type ResumeFrom struct {
	// Round is the round the person saw the run stop in.
	Round int `json:"round"`
	// StartOver runs every stage again rather than going on where the run
	// stopped.
	StartOver bool `json:"startOver,omitempty"`
	// Discard throws away what is uncommitted in the run's workspace first.
	// Changes are the paths the person saw, and a discard is refused when
	// the workspace no longer holds exactly those.
	Discard bool     `json:"discard,omitempty"`
	Changes []string `json:"changes,omitempty"`
}

// Run is a run of a plan.
type Run struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            RunID  `json:"id"`
	Plan          PlanID `json:"plan"`
	// Digest is the digest of the plan the run runs. It is empty for a run
	// from before plans were kept whose task was planned again since.
	Digest string `json:"digest"`
	// ConfigurationHash is the SHA-256, in hex, of the configuration the
	// run last started or was continued under (docs/adr/022-run-manifest.md),
	// empty for a run from before it was kept, or when it could not be read.
	ConfigurationHash string    `json:"configurationHash,omitempty"`
	Project           ProjectID `json:"project"`
	Task              TaskID    `json:"task"`
	Title             string    `json:"title"`
	State             RunState  `json:"state"`
	Round             int       `json:"round"`
	// NothingChecked are the evaluation stages of the run's plan that have
	// no commands. They complete, and say nothing of the work.
	NothingChecked []string `json:"nothingChecked,omitempty"`
	// Waiting are the decisions the run waits on.
	Waiting    []DecisionID `json:"waiting,omitempty"`
	Branch     string       `json:"branch,omitempty"`
	StartedAt  time.Time    `json:"startedAt"`
	FinishedAt time.Time    `json:"finishedAt,omitzero"`
	Cost       event.Usage  `json:"cost"`
	// ElapsedMs is how long the run has taken since it started, waits
	// included: to FinishedAt, or to now while it has not finished.
	ElapsedMs int64 `json:"elapsedMs"`
	// ActiveMs is the run's working time so far, without waits for a person
	// or time Inkuna was not running, across all its rounds.
	ActiveMs int64 `json:"activeMs"`
	// Limits are the limits the run took when it last started or resumed.
	Limits RunLimits `json:"limits,omitzero"`
	// Used is what the run has used of its limits so far, whether or not
	// it has any. Its active time is ActiveMs.
	Used RunUse `json:"used"`
	// Limited is the limit the run stopped at in its last round, as its
	// run.limited event names it; absent when it stopped at none.
	Limited *event.Limit `json:"limited,omitempty"`
	// LastEvent is the cursor of the run's last event, where RunEvents is
	// up to.
	LastEvent Cursor `json:"lastEvent,omitempty"`
}

// RunLimits are the limits on one run as a whole, from inkuna.yaml's
// limits.run and the run's project's own. A zero field is no limit.
type RunLimits struct {
	// ActiveTimeMs bounds ActiveMs.
	ActiveTimeMs int64 `json:"activeTimeMs,omitempty"`
	// Calls bounds the model calls started for the run.
	Calls int `json:"calls,omitempty"`
	// CostMicros bounds the run's reported and estimated cost, in
	// millionths of a US dollar.
	CostMicros int64 `json:"costMicros,omitempty"`
}

// RunUse is what a run has used of its limits.
type RunUse struct {
	// Calls is how many model calls were started for the run, those that
	// failed or were made again included.
	Calls int `json:"calls"`
	// CostMicros is what its calls that ended and were priced cost,
	// reported or estimated, in millionths of a US dollar.
	CostMicros int64 `json:"costMicros"`
	// Unpriced is how many of its calls have no known cost. With any,
	// CostMicros is a floor, not the run's cost.
	Unpriced int `json:"unpriced,omitempty"`
}

// RunState is where a run is. It is a closed set: a state a build does not
// know changes SchemaVersion, since a reader acts on it.
type RunState string

const (
	RunQueued      RunState = "queued"
	RunRunning     RunState = "running"
	RunWaiting     RunState = "waiting"
	RunReviewing   RunState = "reviewing"
	RunCancelling  RunState = "cancelling"
	RunCompleted   RunState = "completed"
	RunFailed      RunState = "failed"
	RunCancelled   RunState = "cancelled"
	RunInterrupted RunState = "interrupted"
)

// RunStates lists every RunState.
func RunStates() []RunState {
	return []RunState{RunQueued, RunRunning, RunWaiting, RunReviewing, RunCancelling, RunCompleted, RunFailed, RunCancelled, RunInterrupted}
}

// RunQuery chooses runs. Empty fields choose all.
type RunQuery struct {
	Project ProjectID  `json:"project,omitempty"`
	Task    TaskID     `json:"task,omitempty"`
	States  []RunState `json:"states,omitempty"`
	// Limit is how many runs a page holds at most; 0 is the engine's
	// default.
	Limit int `json:"limit,omitempty"`
	// After is the Next of the page before.
	After Cursor `json:"after,omitempty"`
}

// RunPage is a page of runs, newest first.
type RunPage struct {
	SchemaVersion int   `json:"schemaVersion"`
	Runs          []Run `json:"runs"`
	// Next is the cursor of the next page, empty after the last.
	Next Cursor `json:"next,omitempty"`
}

// EventStream is a run's events. Next returns io.EOF once the run has ended
// and every event is sent. Cancelling the context given RunEvents, or
// Close, ends the stream and frees it.
type EventStream interface {
	Next(ctx context.Context) (event.Event, error)
	// Cursor is the cursor of the last event Next returned.
	Cursor() Cursor
	Close() error
}

// ChangeQuery chooses notices. Empty fields choose all.
type ChangeQuery struct {
	Kinds   []ChangeKind `json:"kinds,omitempty"`
	Project ProjectID    `json:"project,omitempty"`
}

// Change is a notice that something changed. It says what and names it,
// never what it became: the reader reads it again.
type Change struct {
	SchemaVersion int        `json:"schemaVersion"`
	Cursor        Cursor     `json:"cursor"`
	Kind          ChangeKind `json:"kind"`
	Project       ProjectID  `json:"project,omitempty"`
	Run           RunID      `json:"run,omitempty"`
	Decision      DecisionID `json:"decision,omitempty"`
	Time          time.Time  `json:"time"`
}

// ChangeKind is what changed. It is an open set: a reader skips a kind it
// does not know.
type ChangeKind string

const (
	ChangeRunCreated       ChangeKind = "run.created"
	ChangeRunChanged       ChangeKind = "run.changed"
	ChangeRunDeleted       ChangeKind = "run.deleted"
	ChangeDecisionWaiting  ChangeKind = "decision.waiting"
	ChangeDecisionAnswered ChangeKind = "decision.answered"
	ChangeConfigSaved      ChangeKind = "config.saved"
)

// ChangeStream is the engine's notices. It does not end on its own;
// cancelling the context given Changes, or Close, ends it.
type ChangeStream interface {
	Next(ctx context.Context) (Change, error)
	Cursor() Cursor
	Close() error
}

// DecisionQuery chooses decisions. Empty fields choose all.
type DecisionQuery struct {
	Run     RunID           `json:"run,omitempty"`
	Project ProjectID       `json:"project,omitempty"`
	States  []DecisionState `json:"states,omitempty"`
}

// Decision is something a run waits on a person for: an inbox item, with
// its question, for the trusted caller who answers it.
type Decision struct {
	SchemaVersion int            `json:"schemaVersion"`
	ID            DecisionID     `json:"id"`
	Run           RunID          `json:"run"`
	Stage         string         `json:"stage"`
	Round         int            `json:"round"`
	Kind          event.GateKind `json:"kind"`
	State         DecisionState  `json:"state"`
	// AskedBy names who asked: an agent, or a rule.
	AskedBy  string   `json:"askedBy,omitempty"`
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
	// Asks are the commands or tools a permission asks to allow.
	Asks []string `json:"asks,omitempty"`
	// Target is, for a review, the stage its changes go to when a reply
	// names no other: the stage before the gate that writes. It is empty
	// for a review that can only be approved, and for every other kind.
	Target string `json:"target,omitempty"`
	// Verdict is set once the decision is answered, and AnsweredBy names
	// the principal who answered it.
	Verdict    event.Verdict `json:"verdict,omitempty"`
	AnsweredBy string        `json:"answeredBy,omitempty"`
}

// DecisionState is where a decision is. It is a closed set.
type DecisionState string

const (
	DecisionPending   DecisionState = "pending"
	DecisionAnswered  DecisionState = "answered"
	DecisionCancelled DecisionState = "cancelled"
)

// DecideRequest answers a decision. Exactly the field for the decision's
// kind is set: Text for an input, or for a check, one of its Options;
// Allow for a permission or a sign-in; Review for a review. Any other
// answer is refused.
//
// It names the decision as the person saw it: its run, its stage, and the
// round it was asked in (docs/adr/011-approvals.md). It is refused unless
// the decision is still pending for that run and stage, in that round, and
// the run is still in it.
type DecideRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Decision      DecisionID  `json:"decision"`
	Run           RunID       `json:"run"`
	Stage         string      `json:"stage"`
	Round         int         `json:"round"`
	Text          string      `json:"text,omitempty"`
	Allow         *bool       `json:"allow,omitempty"`
	Review        *Review     `json:"review,omitempty"`
}

// Review answers a review: it approves, or names the changes to make.
type Review struct {
	Approve bool           `json:"approve,omitempty"`
	Changes []ReviewChange `json:"changes,omitempty"`
}

// ReviewChange is one thing a review sends back, and the stage to make it.
type ReviewChange struct {
	Stage string `json:"stage"`
	Text  string `json:"text"`
}

// CancelRequest stops a run.
type CancelRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Run           RunID       `json:"run"`
}

// ResumeRequest starts a stopped run again where it stopped.
type ResumeRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Run           RunID       `json:"run"`
	// Round is the round the person saw the run stop in, so a second
	// resume of it is refused rather than starting another.
	Round int `json:"round"`
	// Discard throws away what is uncommitted in the run's workspace first.
	// Changes are the paths the person saw, and a discard is refused when
	// the workspace no longer holds exactly those.
	Discard bool     `json:"discard,omitempty"`
	Changes []string `json:"changes,omitempty"`
}
