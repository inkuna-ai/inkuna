package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// The engine's operations (docs/adr/012-engine-on-local.md). Each runs under
// the operation ID its caller chose: the store writes the ID with the
// object the operation makes, in the same transaction, so a repeat finds it
// and returns that object as it is now. A refused request is stored on its
// own and answered with the same refusal for 7 days. Any other error is a
// failure: nothing is stored, and a retry tries again.

// operate runs act under the operation id, unless id names one already
// stored, and reads what it made with read. schema is the request's
// SchemaVersion, and object, when set, what the operation acts on, named
// before it acts.
func operate[T any](ctx context.Context, local *Local, id OperationID, schema int, kind operation.Kind, object string, request any,
	act func(context.Context) (string, error), read func(context.Context, *storage.Store, string) (T, error)) (T, error) {
	var zero T
	if err := id.Validate(); err != nil {
		return zero, err
	}
	// Refused before anything, and not kept: the request's hash leaves its
	// schema version out, so the same request sent again at a version this
	// engine reads must not meet this refusal.
	if schema != 0 && schema != SchemaVersion {
		return zero, &Refusal{Code: RefusalInvalid, Reason: fmt.Sprintf("this engine reads requests of schema version %d, not %d", SchemaVersion, schema)}
	}
	// One request under an ID at a time, so a second waits for the first's
	// outcome and answers with it, rather than racing it to the store. A
	// waiter whose context ends stops waiting; the first goes on.
	unlock, err := local.operating.lock(ctx, id)
	if err != nil {
		return zero, err
	}
	defer unlock()
	store, release, err := local.acquireStore()
	if err != nil {
		return zero, err
	}
	defer release()
	hash, err := requestHash(request)
	if err != nil {
		return zero, err
	}
	repeat := func(ctx context.Context, record operation.Record) (T, error) {
		if record.Hash != hash || record.Kind != kind {
			return zero, fmt.Errorf("operation %s: %w", id, ErrOperationConflict)
		}
		if len(record.Refusal) > 0 {
			return zero, decodeRefusal(record.Refusal)
		}
		return read(ctx, store, record.Object)
	}
	// repeatStored answers the request stored under id, which got there
	// while this one ran.
	repeatStored := func() (T, error) {
		ctx := context.WithoutCancel(ctx)
		record, err := store.Operation(ctx, string(id))
		if err != nil {
			return zero, err
		}
		return repeat(ctx, record)
	}
	record, err := store.Operation(ctx, string(id))
	switch {
	case err == nil:
		return repeat(ctx, record)
	case !errors.Is(err, operation.ErrNotFound):
		return zero, err
	}
	pending := &operation.Pending{ID: string(id), Kind: kind, Hash: hash, Object: object}
	made, err := act(operation.With(ctx, pending))
	if errors.Is(err, operation.ErrTaken) {
		// Another request under the same ID got there first; its change
		// stands and this one's was undone.
		return repeatStored()
	}
	if err != nil {
		answer := publicError(err)
		if !kept(err) {
			return zero, answer
		}
		refusal, encodeErr := encodeRefusal(answer)
		if encodeErr != nil {
			return zero, answer
		}
		saveErr := store.SaveRefusal(context.WithoutCancel(ctx), operation.Record{ID: string(id), Kind: kind, Hash: hash, Refusal: refusal})
		switch {
		case errors.Is(saveErr, operation.ErrTaken):
			return repeatStored()
		case saveErr != nil:
			// Not kept, so not answered as the refusal it was: a retry
			// would run the request again and might not be refused.
			return zero, fmt.Errorf("keep the refusal of operation %s (%w): %w", id, answer, saveErr)
		}
		return zero, answer
	}
	if !pending.Written() {
		return zero, fmt.Errorf("%s did not record operation %s with what it made", kind, id)
	}
	// The change is made, so a caller that stopped waiting as it was is
	// still told: an error here would read as a run that never started.
	return read(context.WithoutCancel(ctx), store, made)
}

// requestHash is the SHA-256 of the request's canonical form, without its
// schema version and operation ID, which two sends of one request may
// differ in.
func requestHash(request any) (string, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("hash the request: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return "", fmt.Errorf("hash the request: %w", err)
	}
	delete(fields, "schemaVersion")
	delete(fields, "operationId")
	if data, err = json.Marshal(fields); err != nil {
		return "", fmt.Errorf("hash the request: %w", err)
	}
	canonical, err := plandoc.Canonical(data)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// publicError is err as the engine gives it to its caller.
func publicError(err error) error {
	if refusal, ok := errors.AsType[*Refusal](err); ok {
		return refusal
	}
	if refusal, ok := errors.AsType[*app.Refusal](err); ok {
		return &Refusal{Code: RefusalCode(refusal.Code), Reason: refusal.Reason, Policy: refusal.Policy}
	}
	switch {
	case errors.Is(err, app.ErrPlanChanged), errors.Is(err, storage.ErrPlanChanged):
		return fmt.Errorf("%w: %w", ErrPlanChanged, err)
	case errors.Is(err, domain.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return err
}

// kept reports whether a request that ended in err is stored and answered
// the same way when repeated: a refusal that holds until something
// changes. A policy that did not decide is not its answer, so it is not.
func kept(err error) bool {
	if _, ok := errors.AsType[*Refusal](err); ok {
		return true
	}
	if refusal, ok := errors.AsType[*app.Refusal](err); ok {
		return !refusal.Passing
	}
	return errors.Is(err, app.ErrPlanChanged) || errors.Is(err, storage.ErrPlanChanged) || errors.Is(err, domain.ErrNotFound)
}

// storedRefusal is a kept answer as the store holds it.
type storedRefusal struct {
	// Error is "refusal", "planChanged", or "notFound".
	Error   string   `json:"error"`
	Refusal *Refusal `json:"refusal,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

func encodeRefusal(answer error) ([]byte, error) {
	stored := storedRefusal{Reason: answer.Error()}
	switch refusal, ok := errors.AsType[*Refusal](answer); {
	case ok:
		stored.Error, stored.Refusal = "refusal", refusal
	case errors.Is(answer, ErrPlanChanged):
		stored.Error = "planChanged"
	case errors.Is(answer, ErrNotFound):
		stored.Error = "notFound"
	default:
		return nil, fmt.Errorf("%w is not kept", answer)
	}
	return json.Marshal(stored)
}

func decodeRefusal(data []byte) error {
	var stored storedRefusal
	if err := json.Unmarshal(data, &stored); err != nil {
		return fmt.Errorf("read a stored refusal: %w", err)
	}
	switch stored.Error {
	case "refusal":
		if stored.Refusal != nil {
			return stored.Refusal
		}
	case "planChanged":
		return fmt.Errorf("%w: %s", ErrPlanChanged, stored.Reason)
	case "notFound":
		return fmt.Errorf("%w: %s", ErrNotFound, stored.Reason)
	}
	return fmt.Errorf("read a stored refusal: unknown kind %q", stored.Error)
}

// Plan plans a task: the rules choose its stages, and the orchestrator
// staffs them. Cancelling ctx ends planning's calls; once the plan is being
// saved, it completes. A plan that failed may leave behind what its calls
// spent and its task, but never a plan.
func (local *Local) Plan(ctx context.Context, request PlanRequest) (Plan, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindPlan, "", request, func(ctx context.Context) (string, error) {
		switch {
		case request.From != "" && request.Task != nil:
			return "", &Refusal{Code: RefusalInvalid, Reason: "a rerun plans the task of the run it reruns, so it names no task"}
		case request.From != "":
			// A rerun's plan starts as the plan the run ran
			// (docs/adr/013-rerun-plans.md).
			return app.EnginePlanRerun(ctx, local.engine.Service(), string(request.From))
		case request.Task == nil:
			return "", &Refusal{Code: RefusalInvalid, Reason: "a plan needs a task"}
		}
		planned, err := app.EnginePlan(ctx, local.engine.Service(), taskView(request))
		return planned.Workflow.ID, err
	}, planOf)
}

// taskView is a request to plan a task as the service takes it.
func taskView(request PlanRequest) app.WorkflowRequestView {
	view := app.WorkflowRequestView{
		ProjectID: string(request.Project), Title: request.Task.Title, Objective: request.Task.Objective,
		AcceptanceCriteria: request.Task.AcceptanceCriteria, Constraints: request.Task.Constraints, Labels: request.Task.Labels,
		Kind: domain.TaskKind(request.Task.Kind), RuleName: request.Rule, Restaff: request.Restaff,
	}
	if source := request.Task.Source; source != nil {
		view.SourceKind, view.SourceReference = source.Kind, source.Reference
	}
	return view
}

// DryRun plans a task as Plan does and saves neither the task nor the plan:
// nothing can be approved or started from it. It makes the real planning
// calls and records what they spent, and the staffing decision is kept, so
// planning the same task next can reuse it (docs/agents.md). It keeps no
// operation, so a repeated request plans again, and the request's
// OperationID is not read. A rerun is refused: its plan is the one its run
// ran, which there is nothing to try out.
//
// It is on *Local rather than Engine: only inkunactl offers it.
func (local *Local) DryRun(ctx context.Context, request PlanRequest) (DryRun, error) {
	switch {
	case request.SchemaVersion != 0 && request.SchemaVersion != SchemaVersion:
		return DryRun{}, &Refusal{Code: RefusalInvalid, Reason: fmt.Sprintf("this engine reads requests of schema version %d, not %d", SchemaVersion, request.SchemaVersion)}
	case request.From != "":
		return DryRun{}, &Refusal{Code: RefusalInvalid, Reason: "a dry run plans a task; a rerun's plan is the one its run ran"}
	case request.Task == nil:
		return DryRun{}, &Refusal{Code: RefusalInvalid, Reason: "a dry run needs a task"}
	}
	_, release, err := local.acquireStore()
	if err != nil {
		return DryRun{}, err
	}
	defer release()
	planned, err := app.EngineDryPlan(ctx, local.engine.Service(), taskView(request))
	if err != nil {
		return DryRun{}, publicError(err)
	}
	document, _, err := plandoc.Encode(planned.Task, planned.Workflow)
	if err != nil {
		return DryRun{}, err
	}
	return DryRun{
		SchemaVersion: SchemaVersion, Project: ProjectID(planned.ProjectID), Title: planned.Task.Title, Rule: planned.Workflow.RuleName,
		Stages: stagesOf(planned.Workflow), Notes: planned.Notes, ConfigurationHash: planned.ConfigurationHash, Cost: costOf(planned.Usage, ""), Document: document,
	}, nil
}

// Revise replaces a plan with its edited document, if the plan is still at
// the digest the edit was made from: Go rebuilds it from the stored plan
// and the edits the approval screen may make, each stage's staffing and
// access, and stores the rebuild. A task's plan may also take a new title,
// which Go cleans and names the planned branch again from, stored with it
// (docs/adr/014-desktop-engine-migration.md); any other change to the task
// is refused. A stale digest is ErrPlanChanged.
func (local *Local) Revise(ctx context.Context, request ReviseRequest) (Plan, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindRevise, "", request, func(ctx context.Context) (string, error) {
		if request.Digest == "" {
			return "", &Refusal{Code: RefusalInvalid, Reason: "a revision names the digest of the plan it was made from"}
		}
		document, err := plandoc.Decode(request.Document)
		if err != nil {
			return "", &Refusal{Code: RefusalInvalid, Reason: err.Error()}
		}
		// The plan named, a task's or a rerun's: a rerun plan's workflow
		// keeps the ID of the plan it reruns.
		_, _, err = app.EngineRevise(ctx, local.engine.Service(), string(request.Plan), request.Digest, document.Task, document.Workflow)
		return string(request.Plan), err
	}, planOf)
}

// Approve records a person's approval of the plan at the digest they saw,
// after asking the policies. It starts nothing.
func (local *Local) Approve(ctx context.Context, request ApproveRequest) (Approval, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindApprove, "", request, func(ctx context.Context) (string, error) {
		// Without it nothing says which version the person reviewed.
		if request.Digest == "" {
			return "", &Refusal{Code: RefusalInvalid, Reason: "an approval names the digest of the plan the person saw"}
		}
		given, err := app.EngineApprove(ctx, local.engine.Service(), string(request.Plan), request.Digest)
		return given.ID, err
	}, approvalOf)
}

// Start runs a plan from a pending approval, which it spends.
func (local *Local) Start(ctx context.Context, request StartRequest) (Run, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindStart, "", request, func(ctx context.Context) (string, error) {
		var rerun *app.Rerun
		if resume := request.Resume; resume != nil {
			rerun = &app.Rerun{Round: resume.Round, StartOver: resume.StartOver, Discard: resume.Discard, Changes: resume.Changes}
		}
		run, err := app.EngineStart(ctx, local.engine.Service(), string(request.Approval), rerun)
		return run.ID, err
	}, readRun)
}

// Decide answers a decision, named as the person saw it: its run, stage,
// and round (docs/adr/011-approvals.md). Exactly the field for its kind is
// set: Text for an input, or one of a check's Options; Allow for a
// permission or a sign-in; Review for a review, which approves the run's
// pause, every gate of it, or sends the changes to the stages they name.
// The policies are asked as they are for the desktop.
func (local *Local) Decide(ctx context.Context, request DecideRequest) (Decision, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindDecide, string(request.Decision), request, func(ctx context.Context) (string, error) {
		store, err := local.store()
		if err != nil {
			return "", err
		}
		input, err := store.Input(ctx, string(request.Decision))
		if err != nil {
			return "", notFound(err, "decision "+string(request.Decision))
		}
		seen := app.InputAnswer{InputID: input.ID, RunID: string(request.Run), StepID: request.Stage, Round: request.Round}
		kind := decisionOf(input, "").Kind
		answer, err := answerFor(kind, request)
		if err != nil {
			return "", err
		}
		service := local.engine.Service()
		if kind == event.GateReview {
			var changes []app.FeedbackRequestItem
			for _, change := range request.Review.Changes {
				changes = append(changes, app.FeedbackRequestItem{Target: change.Stage, Text: change.Text})
			}
			return input.ID, app.EngineReview(ctx, service, seen, request.Review.Approve, changes)
		}
		seen.Answer = answer
		_, err = app.EngineAnswer(ctx, service, seen)
		return input.ID, err
	}, func(ctx context.Context, store *storage.Store, object string) (Decision, error) {
		input, err := store.Input(ctx, object)
		if err != nil {
			return Decision{}, notFound(err, "decision "+object)
		}
		verdicts, err := store.GateVerdicts(ctx, input.ExecutionID)
		if err != nil {
			return Decision{}, err
		}
		return decisionOf(input, verdicts[input.ID]), nil
	})
}

// answerFor is a decision's answer as the inbox gives it, for its kind, or
// a refusal when the request sets any other field, or none.
func answerFor(kind event.GateKind, request DecideRequest) (string, error) {
	invalid := func(reason string) (string, error) {
		return "", &Refusal{Code: RefusalInvalid, Reason: reason}
	}
	switch kind {
	case event.GateReview:
		switch {
		case request.Review == nil || request.Text != "" || request.Allow != nil:
			return invalid("a review is answered with Review alone")
		case request.Review.Approve == (len(request.Review.Changes) > 0):
			return invalid("a review either approves or names the changes to make")
		}
		return "", nil
	case event.GatePermission, event.GateSignIn:
		if request.Allow == nil || request.Text != "" || request.Review != nil {
			return invalid("a permission or a sign-in is answered with Allow alone")
		}
		switch {
		case kind == event.GatePermission && *request.Allow:
			return storage.PermissionAllow, nil
		case kind == event.GatePermission:
			return storage.PermissionDeny, nil
		case *request.Allow:
			return storage.SignInAccept, nil
		}
		return storage.SignInSkip, nil
	}
	if request.Text == "" || request.Allow != nil || request.Review != nil {
		return invalid("a question or a check is answered with Text alone")
	}
	return request.Text, nil
}

// Cancel stops a run. A live run is signalled, and its state follows when
// it ends; a run paused for review is cancelled at once.
func (local *Local) Cancel(ctx context.Context, request CancelRequest) (Run, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindCancel, string(request.Run), request, func(ctx context.Context) (string, error) {
		return string(request.Run), app.EngineCancel(ctx, local.engine.Service(), string(request.Run))
	}, readRun)
}

// Resume starts a stopped run again where it stopped, in the round the
// person saw it stop in.
func (local *Local) Resume(ctx context.Context, request ResumeRequest) (Run, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindResume, string(request.Run), request, func(ctx context.Context) (string, error) {
		resume := app.ResumeRequest{Round: request.Round, Discard: request.Discard, Changes: request.Changes}
		return string(request.Run), app.EngineResume(ctx, local.engine.Service(), string(request.Run), resume)
	}, readRun)
}

// SendBackRequest sends a run back for another round.
type SendBackRequest struct {
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	OperationID   OperationID `json:"operationId"`
	Run           RunID       `json:"run"`
	// Round is the round the person saw the run in, so a second send-back
	// of it is refused rather than starting another.
	Round int `json:"round"`
	// Changes are what to fix and the stage to fix each. The run's draft
	// comments go with them, so they may be empty when it has some.
	Changes []ReviewChange `json:"changes,omitempty"`
}

// SendBack sends a run back to the stages that wrote it, with what to fix,
// and runs those stages and every stage after them again on the same
// branch, reusing every other stage's result (docs/feedback-loop.md). It
// takes a run that ended, completed, failed, or interrupted, which has no
// decision to answer, or one paused for review, as the desktop's review bar
// sends either. A cancelled run, or one in another round, is refused.
//
// It is on *Local rather than Engine (docs/adr/014-desktop-engine-migration.md):
// Decide with Review.Changes answers a review a client was asked, and only
// the desktop offers sending back a run nobody was asked about.
func (local *Local) SendBack(ctx context.Context, request SendBackRequest) (Run, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindSendBack, string(request.Run), request, func(ctx context.Context) (string, error) {
		feedback := app.FeedbackRequest{Round: request.Round}
		for _, change := range request.Changes {
			feedback.Items = append(feedback.Items, app.FeedbackRequestItem{Target: change.Stage, Text: change.Text})
		}
		return string(request.Run), app.EngineSendBack(ctx, local.engine.Service(), string(request.Run), feedback)
	}, readRun)
}

// readRun reads a run an operation made or changed, as it is now.
func readRun(ctx context.Context, store *storage.Store, object string) (Run, error) {
	execution, err := store.Execution(ctx, object)
	if err != nil {
		return Run{}, notFound(err, "run "+object)
	}
	return runOf(ctx, store, execution)
}

// planOf reads a stored plan, a task's or a rerun's: its summary, and its
// document.
func planOf(ctx context.Context, store *storage.Store, id string) (Plan, error) {
	rerun, err := store.RerunPlan(ctx, id)
	switch {
	case err == nil:
		return rerunPlanOf(ctx, store, rerun)
	case !errors.Is(err, domain.ErrNotFound):
		return Plan{}, err
	}
	workflow, err := store.Workflow(ctx, id)
	if err != nil {
		return Plan{}, notFound(err, "plan "+id)
	}
	task, err := store.Task(ctx, workflow.TaskID)
	if err != nil {
		return Plan{}, notFound(err, "the task of plan "+id)
	}
	project, err := store.ProjectForTask(ctx, workflow.TaskID)
	if err != nil {
		return Plan{}, notFound(err, "the project of plan "+id)
	}
	document, digest, err := plandoc.Encode(task, workflow)
	if err != nil {
		return Plan{}, err
	}
	calls, err := store.PlanningUsage(ctx, task.ID)
	if err != nil {
		return Plan{}, fmt.Errorf("read what planning %s spent: %w", id, err)
	}
	notes, err := store.PlanNotes(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	planning, err := store.Planning(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{
		SchemaVersion: SchemaVersion, ID: PlanID(workflow.ID), Digest: digest, Project: ProjectID(project.ID), Task: TaskID(task.ID),
		Title: task.Title, Rule: workflow.RuleName, Stages: stagesOf(workflow), Notes: notes, Cost: costOf(calls, ""), Document: document,
		ConfigurationHash: planning.ConfigurationHash,
	}
	return plan, nil
}

// rerunPlanOf reads a rerun plan: the plan it reruns its run under, with
// From naming that run. Nothing was spent planning it.
func rerunPlanOf(ctx context.Context, store *storage.Store, rerun storage.RerunPlan) (Plan, error) {
	task, err := store.Task(ctx, rerun.Task)
	if err != nil {
		return Plan{}, notFound(err, "the task of rerun plan "+rerun.ID)
	}
	project, err := store.ProjectForTask(ctx, rerun.Task)
	if err != nil {
		return Plan{}, notFound(err, "the project of rerun plan "+rerun.ID)
	}
	document, digest, err := plandoc.Encode(task, rerun.Spec)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{
		SchemaVersion: SchemaVersion, ID: PlanID(rerun.ID), Digest: digest, Project: ProjectID(project.ID), Task: TaskID(task.ID), Title: task.Title,
		From: RunID(rerun.Run), Rule: rerun.Spec.RuleName, Stages: stagesOf(rerun.Spec), Notes: rerun.Notes, Document: document,
		ConfigurationHash: rerun.ConfigurationHash,
	}
	return plan, nil
}

// stagesOf is a plan's stages as its summary shows them.
func stagesOf(workflow domain.WorkflowSpec) []Stage {
	stages := []Stage{}
	for _, step := range workflow.Steps {
		stage := Stage{
			ID: step.ID, Title: step.Title, Kind: string(step.Kind), Agent: step.Agent, Runtime: string(step.Runtime),
			Permission: string(step.Permission), DependsOn: step.DependsOn,
		}
		if step.ModelSelection != nil {
			stage.Model = step.ModelSelection.Model
		}
		if step.Kind == domain.StepEvaluation {
			stage.Commands = step.Commands
		}
		stages = append(stages, stage)
	}
	return stages
}

// approvalOf reads a stored approval.
// WithdrawApproval takes back a pending approval, which then starts
// nothing (docs/adr/011-approvals.md). Only its approver may, and one used
// or withdrawn already is refused. Engine gains a verb for it only when a
// caller needs one.
func (local *Local) WithdrawApproval(ctx context.Context, id ApprovalID) (Approval, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return Approval{}, err
	}
	defer release()
	if _, err := app.EngineWithdraw(ctx, local.engine.Service(), string(id)); err != nil {
		return Approval{}, publicError(err)
	}
	return approvalOf(ctx, store, string(id))
}

func approvalOf(ctx context.Context, store *storage.Store, id string) (Approval, error) {
	given, err := store.Approval(ctx, id)
	if err != nil {
		return Approval{}, notFound(err, "approval "+id)
	}
	return Approval{
		SchemaVersion: SchemaVersion, ID: ApprovalID(given.ID), Plan: PlanID(given.WorkflowID), Digest: given.Digest, PolicyDigest: given.PolicyDigest,
		Approver: given.Approver, ApprovedAt: given.ApprovedAt, State: approvalState(given.State), Run: RunID(given.Run),
	}, nil
}

func approvalState(state approval.State) ApprovalState {
	switch state {
	case approval.Used:
		return ApprovalUsed
	case approval.Withdrawn:
		return ApprovalWithdrawn
	}
	return ApprovalPending
}

// operationLocks holds a lock per operation ID while a request runs under
// it. The zero value is ready.
type operationLocks struct {
	mu   sync.Mutex
	held map[OperationID]*operationLock
}

type operationLock struct {
	// slot holds a token while a request holds the lock, so a waiter can
	// also wait on its context.
	slot chan struct{}
	// users counts the requests holding or waiting for the lock, so it is
	// dropped once none is.
	users int
}

// lock waits for id's lock, or until ctx ends, and returns its release.
func (locks *operationLocks) lock(ctx context.Context, id OperationID) (func(), error) {
	locks.mu.Lock()
	if locks.held == nil {
		locks.held = map[OperationID]*operationLock{}
	}
	held := locks.held[id]
	if held == nil {
		held = &operationLock{slot: make(chan struct{}, 1)}
		locks.held[id] = held
	}
	held.users++
	locks.mu.Unlock()
	leave := func() {
		locks.mu.Lock()
		defer locks.mu.Unlock()
		if held.users--; held.users == 0 {
			delete(locks.held, id)
		}
	}
	select {
	case held.slot <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
	return func() {
		<-held.slot
		leave()
	}, nil
}
