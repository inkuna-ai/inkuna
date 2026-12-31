package engine

import (
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

// ManifestVersion is the version of the Manifest document. A new field, or
// a new value in an open set, keeps it. Removing or renaming a field, or
// changing what one means, changes it.
const ManifestVersion = 1

// Manifest ties what a run took and produced to the configuration it ran
// under (docs/adr/022-run-manifest.md). It holds facts only: IDs, names of
// stages, agents, runtimes, and models, versions, digests, counts, times,
// and codes. It never holds a title, a prompt, an answer, an error's
// message, a branch, or a path.
//
// Every key is always present. A measurement Inkuna does not have is null,
// never zero.
type Manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	Run           RunID        `json:"run"`
	Task          TaskID       `json:"task"`
	Plan          ManifestPlan `json:"plan"`
	// Final is false for a run that has not ended, whose figures are up to
	// now. A run that ended can still be continued, and its manifest then
	// changes.
	Final bool     `json:"final"`
	State RunState `json:"state"`
	// InkunaVersion is the build that ran the run last. Configuration's
	// rounds have the build of each.
	InkunaVersion *string               `json:"inkunaVersion"`
	Configuration ManifestConfiguration `json:"configuration"`
	// RoutingPolicyVersion is the routing policy the plan was made with,
	// and PricingVersion the pricing table that priced the calls, null when
	// none was priced by one, or when more than one did.
	RoutingPolicyVersion *int `json:"routingPolicyVersion"`
	PricingVersion       *int `json:"pricingVersion"`
	// Runtimes are the runtimes the plan uses, as they answered when the
	// run last took its configuration.
	Runtimes []ManifestRuntime `json:"runtimes"`
	Time     ManifestTime      `json:"time"`
	// Limited is the limit the run stopped at in its last round.
	Limited *ManifestLimit  `json:"limited"`
	Rounds  []ManifestRound `json:"rounds"`
	// Stages are the plan's stages in its order, then any that were
	// attempted under a plan the run no longer has.
	Stages    []ManifestStage    `json:"stages"`
	Decisions []ManifestDecision `json:"decisions"`
	Usage     ManifestUsage      `json:"usage"`
	// Patch is null for a run that never had a workspace.
	Patch *ManifestPatch `json:"patch"`
	// Record is the benchmark's run record.
	Record RunRecord `json:"record"`
}

// ManifestPlan is the plan the run runs.
type ManifestPlan struct {
	ID PlanID `json:"id"`
	// Digest is null for a run from before plans were kept.
	Digest *string `json:"digest"`
	// Revised is whether a person edited the plan, for this run or for one
	// it reruns; null when that is not known, as when one was deleted.
	Revised *bool `json:"revised"`
}

// ManifestConfiguration is the configuration the run last took, and each
// one it took.
type ManifestConfiguration struct {
	// Hash is over Parts, each named part's digest. Hashes compare only
	// between runs of one Inkuna version.
	Hash   *string                      `json:"hash"`
	Parts  map[string]string            `json:"parts"`
	Rounds []ManifestConfigurationRound `json:"rounds"`
}

// ManifestConfigurationRound is the configuration a run took when it
// started or was continued.
type ManifestConfigurationRound struct {
	// Round is the round it took effect in. A round that went on after a
	// review was approved can have two.
	Round         int               `json:"round"`
	InkunaVersion *string           `json:"inkunaVersion"`
	Hash          *string           `json:"hash"`
	Parts         map[string]string `json:"parts"`
	Runtimes      []ManifestRuntime `json:"runtimes"`
}

// ManifestRuntime is a runtime and the version it answered with, null when
// it did not answer in time.
type ManifestRuntime struct {
	Name    string  `json:"name"`
	Version *string `json:"version"`
}

// ManifestTime is how long the run took, in whole milliseconds.
type ManifestTime struct {
	// TotalMs is every part added up, from when planning started where this
	// run counts it.
	TotalMs *int64 `json:"totalMs"`
	// ElapsedMs is the run's own time since it was created: the parts after
	// PlanApprovalMs added up.
	ElapsedMs int64 `json:"elapsedMs"`
	// ActiveMs is the run's active time (docs/adr/021-run-limits.md), which
	// stops while any gate is open, so it need not equal a sum of parts.
	ActiveMs *int64 `json:"activeMs"`
	// Parts is null for a run from before what splits its time was
	// recorded: it is never an approximation.
	Parts *ManifestTimeParts `json:"parts"`
}

// ManifestTimeParts splits a run's time. Each moment is in exactly one.
type ManifestTimeParts struct {
	// PlanningMs and PlanApprovalMs are null when another run counts them.
	PlanningMs     *int64 `json:"planningMs"`
	PlanApprovalMs *int64 `json:"planApprovalMs"`
	QueueMs        int64  `json:"queueMs"`
	ExecutionMs    int64  `json:"executionMs"`
	CheckMs        int64  `json:"checkMs"`
	RemediationMs  int64  `json:"remediationMs"`
	RetryMs        int64  `json:"retryMs"`
	WaitingMs      int64  `json:"waitingMs"`
	StoppedMs      int64  `json:"stoppedMs"`
	OtherMs        int64  `json:"otherMs"`
}

// ManifestLimit is a limit a run stopped at, as event.Limit is.
type ManifestLimit struct {
	Name     string `json:"name"`
	Max      int64  `json:"max"`
	Used     int64  `json:"used"`
	Unpriced int    `json:"unpriced"`
}

// ManifestRound is a round and why it started, null when that was not
// recorded.
type ManifestRound struct {
	Round int          `json:"round"`
	Cause *event.Cause `json:"cause"`
}

// ManifestStage is a stage of the plan and its attempts.
type ManifestStage struct {
	ID string `json:"id"`
	// Kind, Agent, Runtime, Model, and Effort are the plan's, null where it
	// has none.
	Kind    *string `json:"kind"`
	Agent   *string `json:"agent"`
	Runtime *string `json:"runtime"`
	Model   *string `json:"model"`
	Effort  *string `json:"effort"`
	// Models are the models the stage's calls used, its peers' included, as
	// each call reported or else was asked for, sorted.
	Models []string `json:"models"`
	// Attempts overlap between stages, so they do not add up to the run's
	// time.
	Attempts []ManifestAttempt `json:"attempts"`
}

// ManifestAttempt is one attempt at a stage.
type ManifestAttempt struct {
	ID    string `json:"id"`
	Round int    `json:"round"`
	// Outcome is null while the attempt is open, and for one that was open
	// when Inkuna stopped.
	Outcome *event.Outcome   `json:"outcome"`
	Error   *event.ErrorCode `json:"error"`
	// QueuedMs is from when the stages it depends on were done until it
	// started.
	QueuedMs *int64 `json:"queuedMs"`
	// DurationMs includes WaitingMs, the time a gate of the stage was open.
	DurationMs int64 `json:"durationMs"`
	WaitingMs  int64 `json:"waitingMs"`
}

// ManifestDecision is something the run waited on a person for, by its kind
// and verdict, never what was asked or answered.
type ManifestDecision struct {
	ID    DecisionID     `json:"id"`
	Kind  event.GateKind `json:"kind"`
	Stage string         `json:"stage"`
	Round int            `json:"round"`
	State DecisionState  `json:"state"`
	// Verdict is null until the decision is answered, and when it was
	// cancelled.
	Verdict *event.Verdict `json:"verdict"`
}

// ManifestUsage is what the run's model calls used.
type ManifestUsage struct {
	// Total is Run and Planning together, and what Record's figures are.
	Total ManifestCalls `json:"total"`
	Run   ManifestCalls `json:"run"`
	// Planning is null when another run counts the plan's planning.
	Planning *ManifestCalls `json:"planning"`
}

// ManifestCalls adds up model calls. A sum covers the calls that reported
// it, and is null when there were calls and none did. The counts beside the
// sums say how many calls each leaves out.
type ManifestCalls struct {
	Calls            int    `json:"calls"`
	InputTokens      *int64 `json:"inputTokens"`
	CacheWriteTokens *int64 `json:"cacheWriteTokens"`
	CacheReadTokens  *int64 `json:"cacheReadTokens"`
	OutputTokens     *int64 `json:"outputTokens"`
	// ReasoningTokens are part of OutputTokens.
	ReasoningTokens *int64 `json:"reasoningTokens"`
	// InputUnreported, OutputUnreported, and ReasoningUnreported count the
	// calls whose runtime did not report those tokens. Input covers the
	// cache too.
	InputUnreported     int `json:"inputUnreported"`
	OutputUnreported    int `json:"outputUnreported"`
	ReasoningUnreported int `json:"reasoningUnreported"`
	// CostMicros is ReportedMicros and EstimatedMicros together, in
	// millionths of a US dollar. Unpriced calls have no known cost, so with
	// any the sums are a floor.
	CostMicros      *int64 `json:"costMicros"`
	ReportedMicros  *int64 `json:"reportedMicros"`
	EstimatedMicros *int64 `json:"estimatedMicros"`
	Unpriced        int    `json:"unpriced"`
	// PremiumMilli is thousandths of a premium request, for a runtime that
	// bills in them.
	PremiumMilli int64              `json:"premiumMilli"`
	Confidence   ManifestConfidence `json:"confidence"`
}

// ManifestConfidence counts calls by how their figures were obtained
// (docs/adr/018-normalized-usage.md). A partial call ended before its final
// figures, so what it adds is a floor.
type ManifestConfidence struct {
	Exact   int `json:"exact"`
	Derived int `json:"derived"`
	Partial int `json:"partial"`
	None    int `json:"none"`
	Legacy  int `json:"legacy"`
}

// ManifestPatch names the patch the run produced, which Patch writes: from
// the commit its workspace started from to the last commit Inkuna made.
type ManifestPatch struct {
	Base string `json:"base"`
	// Head is Base when the run committed nothing.
	Head string `json:"head"`
	// Tree is Head's git tree, which applying the patch to Base gives. It is
	// null when the run committed nothing, and when it was not recorded.
	Tree *string `json:"tree"`
	// SHA256 is over the patch's bytes, null when it was not recorded.
	SHA256 *string `json:"sha256"`
	// Uncommitted is whether the workspace had uncommitted changes, which
	// are not in the patch, when the run last stopped. It is null while the
	// run goes on, and when it is not known.
	Uncommitted *bool `json:"uncommitted"`
}

// Where a RunRecord's cost comes from. It is an open set.
const (
	// RecordCostReported and RecordCostEstimated: every call's cost was
	// reported by its runtime, or priced by Inkuna.
	RecordCostReported  = "reported"
	RecordCostEstimated = "estimated"
	// RecordCostMixed: some calls' costs were reported, others estimated.
	RecordCostMixed = "mixed"
	// RecordCostUnknown: a call has no known cost, so the run has none.
	RecordCostUnknown = "unknown"
)

// RunRecord is a benchmark's run record, by the benchmark's names. The
// fields Inkuna cannot know are null, for the benchmark's runner and grader
// to fill in.
type RunRecord struct {
	// The runner's.
	ExperimentID *string `json:"experiment_id"`
	TaskID       *string `json:"task_id"`
	ArmID        *string `json:"arm_id"`
	Repetition   *int    `json:"repetition"`
	Seed         *int64  `json:"seed"`

	RepoSHA *string `json:"repo_sha"`
	// ConfigHash is null when the run took more than one configuration.
	ConfigHash *string `json:"config_hash"`
	// RuntimeVersion and ModelID are the ones every worker and peer call
	// used, null when there were several or one is not known.
	RuntimeVersion *string `json:"runtime_version"`
	ModelID        *string `json:"model_id"`
	// StartedAt is when DurationMs starts.
	StartedAt  *time.Time `json:"started_at"`
	DurationMs *int64     `json:"duration_ms"`
	Status     RunState   `json:"status"`

	// InputTokens is fresh input and cache writes, and CachedTokens cache
	// reads. Each token field is null when any call did not report it.
	InputTokens  *int64 `json:"input_tokens"`
	CachedTokens *int64 `json:"cached_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
	// ReasoningTokens are part of OutputTokens.
	ReasoningTokens *int64 `json:"reasoning_tokens"`
	// CostUSD is null, and CostSource RecordCostUnknown, when any call has
	// no known cost. CostSource is null for a run that made no call.
	CostUSD    *float64 `json:"cost_usd"`
	CostSource *string  `json:"cost_source"`

	// The grader's.
	AcceptancePass *bool   `json:"acceptance_pass"`
	RegressionPass *bool   `json:"regression_pass"`
	PolicyPass     *bool   `json:"policy_pass"`
	ViolationCount *int    `json:"violation_count"`
	GraderVersion  *string `json:"grader_version"`

	// RetryCount is model calls started again, and stages run again as a
	// retry.
	RetryCount *int `json:"retry_count"`
	// ApprovalCount is the plan's approvals, and each review, permission,
	// and sign-in a person decided.
	ApprovalCount *int `json:"approval_count"`
	// HumanMinutes is null: Inkuna knows how long a run waited, not how
	// long a person worked.
	HumanMinutes *float64 `json:"human_minutes"`
	PatchHash    *string  `json:"patch_hash"`
	// LogPath is the runner's.
	LogPath *string `json:"log_path"`
}
