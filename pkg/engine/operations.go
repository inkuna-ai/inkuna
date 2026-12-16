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
)

// The engine's operations (docs/adr/012-engine-on-local.md). Each runs under
// the operation ID its caller chose: the store writes the ID with the
// object the operation makes, in the same transaction, so a repeat finds it
// and returns that object as it is now. A refused request is stored on its
// own and answered with the same refusal for 7 days. Any other error is a
// failure: nothing is stored, and a retry tries again.

// operate runs act under the operation id, unless id names one already
// stored, and reads what it made with read. schema is the request's
// SchemaVersion.
func operate[T any](ctx context.Context, local *Local, id OperationID, schema int, kind operation.Kind, request any,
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
	store, err := local.store()
	if err != nil {
		return zero, err
	}
	hash, err := requestHash(request)
	if err != nil {
		return zero, err
	}
	repeat := func(record operation.Record) (T, error) {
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
		record, err := store.Operation(ctx, string(id))
		if err != nil {
			return zero, err
		}
		return repeat(record)
	}
	record, err := store.Operation(ctx, string(id))
	switch {
	case err == nil:
		return repeat(record)
	case !errors.Is(err, operation.ErrNotFound):
		return zero, err
	}
	pending := &operation.Pending{ID: string(id), Kind: kind, Hash: hash}
	object, err := act(operation.With(ctx, pending))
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
	return read(ctx, store, object)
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
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindPlan, request, func(ctx context.Context) (string, error) {
		switch {
		case request.From != "":
			return "", &Refusal{Code: RefusalInvalid, Reason: "planning a rerun is not served yet (#114); plan the task again instead"}
		case request.Task == nil:
			return "", &Refusal{Code: RefusalInvalid, Reason: "a plan needs a task"}
		}
		view := app.WorkflowRequestView{
			ProjectID: string(request.Project), Title: request.Task.Title, Objective: request.Task.Objective,
			AcceptanceCriteria: request.Task.AcceptanceCriteria, Constraints: request.Task.Constraints, Labels: request.Task.Labels,
			Kind: domain.TaskKind(request.Task.Kind), RuleName: request.Rule, Restaff: request.Restaff,
		}
		if source := request.Task.Source; source != nil {
			view.SourceKind, view.SourceReference = source.Kind, source.Reference
		}
		planned, err := app.EnginePlan(ctx, local.engine.Service(), view)
		return planned.Workflow.ID, err
	}, planOf)
}

// Revise replaces a plan with its edited document, if the plan is still at
// the digest the edit was made from: Go rebuilds it from the stored plan
// and the edits the approval screen may make, each stage's staffing and
// access, and stores the rebuild. A stale digest is ErrPlanChanged.
func (local *Local) Revise(ctx context.Context, request ReviseRequest) (Plan, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindRevise, request, func(ctx context.Context) (string, error) {
		if request.Digest == "" {
			return "", &Refusal{Code: RefusalInvalid, Reason: "a revision names the digest of the plan it was made from"}
		}
		document, err := plandoc.Decode(request.Document)
		if err != nil {
			return "", &Refusal{Code: RefusalInvalid, Reason: err.Error()}
		}
		revised, err := app.EngineRevise(ctx, local.engine.Service(), string(request.Plan), request.Digest, document.Task, document.Workflow)
		return revised.ID, err
	}, planOf)
}

// Approve records a person's approval of the plan at the digest they saw,
// after asking the policies. It starts nothing.
func (local *Local) Approve(ctx context.Context, request ApproveRequest) (Approval, error) {
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindApprove, request, func(ctx context.Context) (string, error) {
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
	return operate(ctx, local, request.OperationID, request.SchemaVersion, operation.KindStart, request, func(ctx context.Context) (string, error) {
		if request.Resume != nil {
			return "", &Refusal{Code: RefusalInvalid, Reason: "starting a rerun is not served yet (#114); resume the run, or plan the task again"}
		}
		run, err := app.EngineStart(ctx, local.engine.Service(), string(request.Approval))
		return run.ID, err
	}, func(ctx context.Context, store *storage.Store, object string) (Run, error) {
		execution, err := store.Execution(ctx, object)
		if err != nil {
			return Run{}, notFound(err, "run "+object)
		}
		return runOf(ctx, store, execution)
	})
}

// planOf reads a stored plan: its summary, and its document.
func planOf(ctx context.Context, store *storage.Store, id string) (Plan, error) {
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
	plan := Plan{
		SchemaVersion: SchemaVersion, ID: PlanID(workflow.ID), Digest: digest, Project: ProjectID(project.ID), Task: TaskID(task.ID),
		Title: task.Title, Rule: workflow.RuleName, Stages: []Stage{}, Notes: notes, Cost: costOf(calls, ""), Document: document,
	}
	for _, step := range workflow.Steps {
		stage := Stage{
			ID: step.ID, Title: step.Title, Kind: string(step.Kind), Agent: step.Agent, Runtime: string(step.Runtime),
			Permission: string(step.Permission), DependsOn: step.DependsOn,
		}
		if step.ModelSelection != nil {
			stage.Model = step.ModelSelection.Model
		}
		plan.Stages = append(plan.Stages, stage)
	}
	return plan, nil
}

// approvalOf reads a stored approval.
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
