package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/skill"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
)

// The service's side of pkg/engine (docs/adr/012-engine-on-local.md). These
// are functions, not methods, so Wails, which binds every exported method
// of Service, does not offer them to the view. Each takes the context the
// engine's caller gave, which carries its operation to the store.

// StoreOf is the service's store, for pkg/engine's reads, or the error that
// kept the service from starting.
func StoreOf(service *Service) (*storage.Store, error) {
	if err := service.ready(); err != nil {
		return nil, err
	}
	return service.store, nil
}

// EnginePlan builds and persists a plan of a task under ctx: rules choose
// the flow, the orchestrator staffs it, and routing picks the models. Nothing
// runs until a person approves it and a run starts from the approval.
func EnginePlan(ctx context.Context, service *Service, request WorkflowRequestView) (WorkflowPlanView, error) {
	if err := service.ready(); err != nil {
		return WorkflowPlanView{}, err
	}
	return service.planWorkflow(ctx, request)
}

// DryPlan is a plan that was made and not saved.
type DryPlan struct {
	ProjectID string
	Task      domain.TaskSpec
	Workflow  domain.WorkflowSpec
	Notes     []string
	// Usage is what its planning calls spent, which is recorded.
	Usage []domain.UsageRecord
	// ConfigurationHash is the configuration it was made under, empty when
	// that could not be read.
	ConfigurationHash string
}

// EngineDryPlan plans a task as EnginePlan does and saves neither the task
// nor the plan, so nothing can be started from it.
func EngineDryPlan(ctx context.Context, service *Service, request WorkflowRequestView) (DryPlan, error) {
	if err := service.ready(); err != nil {
		return DryPlan{}, err
	}
	built, err := service.buildPlan(ctx, request)
	if err != nil {
		return DryPlan{}, err
	}
	usage := service.planningSpent(ctx, &built)
	return DryPlan{
		ProjectID: built.project.ID, Task: built.task, Workflow: built.result.Workflow, Notes: built.result.Notes, Usage: usage,
		ConfigurationHash: built.configuration,
	}, nil
}

// EngineRevise revises a planned workflow from the digest from, as its
// document was edited: Go rebuilds it from the stored plan and the edits
// the approval screen may make, and stores the rebuild if the stored plan
// is still at from. Of the task, only the title may change: Go cleans it,
// names the planned branch again from it, and stores both with the plan
// (docs/adr/014-desktop-engine-migration.md). It returns the task and the
// plan stored.
func EngineRevise(ctx context.Context, service *Service, planID, from string, task domain.TaskSpec, edited domain.WorkflowSpec) (domain.TaskSpec, domain.WorkflowSpec, error) {
	if err := service.ready(); err != nil {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	if from == "" {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, refuse(RefusedInvalid, "a revision names the digest of the plan it was made from")
	}
	if rerun, err := service.store.RerunPlan(ctx, planID); err == nil {
		revised, err := service.reviseRerun(ctx, rerun, from, task, edited)
		return task, revised, err
	} else if !errors.Is(err, domain.ErrNotFound) {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	planned, err := service.store.Workflow(ctx, planID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, notFound("plan %q was not found", planID)
	}
	if err != nil {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	stored, err := service.store.Task(ctx, planned.TaskID)
	if err != nil {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	if edited.ID != planned.ID || edited.TaskID != planned.TaskID {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, refuse(RefusedInvalid, "the document is of plan %q, not %q", edited.ID, planned.ID)
	}
	retitled, err := retitle(stored, task)
	if err != nil {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	digest, err := planDigest(stored, planned)
	if err != nil {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	if digest != from {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, ErrPlanChanged
	}
	// The reservation an approval and a start take, so no start can read
	// the stored plan and then save the approved one over this revision.
	release, err := service.reserveStart(planID)
	if err != nil {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	defer release()
	service.configMu.RLock()
	defer service.configMu.RUnlock()
	revision, err := service.reviseApproval(ctx, edited)
	if err != nil {
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	if retitled != nil {
		project, err := service.store.ProjectForTask(ctx, stored.ID)
		if err != nil {
			return domain.TaskSpec{}, domain.WorkflowSpec{}, fmt.Errorf("load the plan's project: %w", err)
		}
		if err := refuseRemoved(project); err != nil {
			return domain.TaskSpec{}, domain.WorkflowSpec{}, err
		}
		if revision.spec.Branching != nil {
			renamed := *revision.spec.Branching
			if err := branchFor(*retitled, &renamed); err != nil {
				return domain.TaskSpec{}, domain.WorkflowSpec{}, err
			}
			revision.spec.Branching = &renamed
		}
		stored = *retitled
	}
	// Written whole once begun, whether or not the caller still waits.
	switch err := service.store.RevisePlan(context.WithoutCancel(ctx), revision.spec, retitled, from); {
	case errors.Is(err, storage.ErrPlanChanged):
		return domain.TaskSpec{}, domain.WorkflowSpec{}, ErrPlanChanged
	case errors.Is(err, storage.ErrPlanNotPlanned):
		return domain.TaskSpec{}, domain.WorkflowSpec{}, refuse(RefusedState, "plan %q was approved and started, so it is not revised; plan the task again to change it", planID)
	case err != nil:
		return domain.TaskSpec{}, domain.WorkflowSpec{}, err
	}
	return stored, revision.spec, nil
}

// retitle is the stored task with the edited one's title, cleaned, or nil
// when the title is the same. Any other change to the task is refused.
func retitle(stored, edited domain.TaskSpec) (*domain.TaskSpec, error) {
	if sameJSON(edited, stored) {
		return nil, nil
	}
	retitled := stored
	retitled.Title = edited.Title
	if !sameJSON(edited, retitled) {
		return nil, refuse(RefusedInvalid, "only each stage's staffing and access, and the task's title, may change in a plan; the rest of its task may not")
	}
	title, err := domain.CleanTitle(edited.Title)
	if err != nil {
		return nil, refuse(RefusedInvalid, "%v", titleError(err))
	}
	if title == stored.Title {
		return nil, nil
	}
	retitled.Title = title
	return &retitled, nil
}

// EngineApprove records a person's approval of the stored plan at digest,
// the one its caller saw: it checks the plan as starting one always has,
// asks the policies at plan.approve, and binds the approval to the plan's
// version, the policy digest, and the approver.
func EngineApprove(ctx context.Context, service *Service, planID, digest string) (approval.Approval, error) {
	if err := service.ready(); err != nil {
		return approval.Approval{}, err
	}
	// An empty digest would approve whatever is stored now, which is not
	// what the caller saw.
	if digest == "" {
		return approval.Approval{}, refuse(RefusedInvalid, "an approval names the digest of the plan the person saw")
	}
	if rerun, err := service.store.RerunPlan(ctx, planID); err == nil {
		return service.approveRerunPlan(ctx, rerun, digest)
	} else if !errors.Is(err, domain.ErrNotFound) {
		return approval.Approval{}, err
	}
	planned, err := service.store.Workflow(ctx, planID)
	if errors.Is(err, domain.ErrNotFound) {
		return approval.Approval{}, notFound("plan %q was not found", planID)
	}
	if err != nil {
		return approval.Approval{}, err
	}
	return service.approvePlan(ctx, planned, nil, "", digest, "")
}

// EngineStart starts a run from a pending approval. The starter must be its
// approver, or a principal inkuna.yaml names under approvals.starters. It
// is refused when the plan changed since the approval (ErrPlanChanged),
// when the policy digest changed, naming what, or when a policy refuses at
// run.start. The approval is spent in the transaction that records the run.
// An approval of a rerun plan says how with rerun: a new run when it
// starts over, else the stopped run resumed in place under the approved
// plan, which spends the approval with the resumed round
// (docs/adr/013-rerun-plans.md). Any other approval takes none.
func EngineStart(ctx context.Context, service *Service, approvalID string, rerun *Rerun) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	given, err := service.store.Approval(ctx, approvalID)
	if errors.Is(err, domain.ErrNotFound) {
		return WorkflowRunView{}, notFound("approval %q was not found", approvalID)
	}
	if err != nil {
		return WorkflowRunView{}, err
	}
	switch {
	case given.RerunPlan == "" && rerun != nil:
		return WorkflowRunView{}, refuse(RefusedInvalid, "only the approval of a rerun plan says how to rerun a run")
	case given.RerunPlan != "" && rerun == nil:
		return WorkflowRunView{}, refuse(RefusedInvalid, "the approval of a rerun plan is started by saying how: start over, or resume the run")
	case rerun == nil:
		return service.startApproval(ctx, given)
	}
	// The run must still be stopped, in the round the person saw.
	execution, resume, err := service.stoppedRun(given.RerunOf)
	if err != nil {
		return WorkflowRunView{}, err
	}
	switch {
	case resume.Refusal == resumeBusy:
		return WorkflowRunView{}, busy("%s", resumeBusy)
	case !resume.Stopped:
		return WorkflowRunView{}, refuse(RefusedState, "%s", notStopped)
	case rerun.Round != max(execution.Round, 1):
		return WorkflowRunView{}, refuse(RefusedState, "this run is in round %d, and it was rerun from round %d; reload it", max(execution.Round, 1), rerun.Round)
	}
	if rerun.StartOver {
		return service.startApproval(ctx, given)
	}
	return service.resumeApproved(ctx, given, ResumeRequest{Round: rerun.Round, Discard: rerun.Discard, Changes: rerun.Changes})
}

// Rerun is how the approval of a rerun plan reruns its run.
type Rerun struct {
	Round     int
	StartOver bool
	Discard   bool
	Changes   []string
}

// EnginePlanRerun stores a rerun plan of a stopped run: the plan it ran,
// for the engine's caller to revise and approve. It returns the plan's ID.
func EnginePlanRerun(ctx context.Context, service *Service, runID string) (string, error) {
	if err := service.ready(); err != nil {
		return "", err
	}
	execution, resume, err := service.stoppedRun(runID)
	if err != nil {
		return "", err
	}
	if resume.Refusal == resumeBusy {
		return "", busy("%s", resumeBusy)
	}
	if !resume.Stopped {
		return "", refuse(RefusedState, "%s", notStopped)
	}
	plan, err := service.store.ExecutionPlan(ctx, runID)
	if errors.Is(err, storage.ErrPlanNotKept) {
		return "", refusing(RefusedState, fmt.Errorf("this run cannot be rerun: %w", err))
	}
	if err != nil {
		return "", fmt.Errorf("this run cannot be rerun: %w", err)
	}
	project, err := service.store.ProjectForTask(ctx, execution.TaskID)
	if err != nil {
		return "", fmt.Errorf("load the run's project: %w", err)
	}
	if err := refuseRemoved(project); err != nil {
		return "", err
	}
	configuration := service.rerunConfiguration(project)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	id := service.newID("rerun-plan")
	if err := service.store.SaveRerunPlan(context.WithoutCancel(ctx), storage.RerunPlan{ID: id, Run: runID, Task: execution.TaskID, Spec: plan, ConfigurationHash: configuration}); err != nil {
		return "", err
	}
	return id, nil
}

// rerunConfiguration is the hash of the configuration a rerun of a run of
// project is planned under now, empty when it cannot be read: as for a run,
// the plan goes on without it.
func (service *Service) rerunConfiguration(project storage.Project) string {
	service.configMu.RLock()
	defer service.configMu.RUnlock()
	packages, err := skill.Discover(filepath.Join(project.Repository, ".inkuna", "skills"))
	if err != nil {
		log.Printf("inkuna: a rerun plan is made without a configuration hash: discover skills: %v", err)
		return ""
	}
	registry, _, err := service.agentRegistry(project.Repository)
	if err != nil {
		log.Printf("inkuna: a rerun plan is made without a configuration hash: load agents: %v", err)
		return ""
	}
	return service.runConfigurationFor(project, registry, packages).hash
}

// reviseRerun revises a rerun plan from the digest from: Go rebuilds it
// from the plan the run ran and the person's edits, as the desktop's rerun
// screen does, and stores the rebuild if the rerun plan is still at from.
func (service *Service) reviseRerun(ctx context.Context, rerun storage.RerunPlan, from string, task domain.TaskSpec, edited domain.WorkflowSpec) (domain.WorkflowSpec, error) {
	stored, err := service.store.Task(ctx, rerun.Task)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	if edited.ID != rerun.Spec.ID || edited.TaskID != rerun.Spec.TaskID {
		return domain.WorkflowSpec{}, refuse(RefusedInvalid, "the document is of plan %q, not the one rerun plan %q reruns", edited.ID, rerun.ID)
	}
	if !sameJSON(task, stored) {
		return domain.WorkflowSpec{}, refuse(RefusedInvalid, "only each stage's staffing and access may change in a plan; its task may not")
	}
	digest, err := planDigest(stored, rerun.Spec)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	if digest != from {
		return domain.WorkflowSpec{}, ErrPlanChanged
	}
	// The reservation an approval and a start take, so neither reads the
	// rerun plan while this replaces it.
	release, err := service.reserveStart(rerun.Spec.ID)
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	defer release()
	base, err := service.store.ExecutionPlan(ctx, rerun.Run)
	if err != nil {
		return domain.WorkflowSpec{}, refusing(RefusedState, fmt.Errorf("this run cannot be rerun: %w", err))
	}
	service.configMu.RLock()
	revision, err := service.reviseFrom(ctx, base, edited)
	service.configMu.RUnlock()
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	switch err := service.store.ReviseRerunPlan(context.WithoutCancel(ctx), rerun.ID, revision.spec, from); {
	case errors.Is(err, storage.ErrPlanChanged):
		return domain.WorkflowSpec{}, ErrPlanChanged
	case err != nil:
		return domain.WorkflowSpec{}, err
	}
	return revision.spec, nil
}

// approveRerunPlan approves a rerun plan at the digest the caller saw. The
// rerun plan is the approval's base, so a revision of it after this refuses
// the start; the run must still be stopped.
func (service *Service) approveRerunPlan(ctx context.Context, rerun storage.RerunPlan, digest string) (approval.Approval, error) {
	_, resume, err := service.stoppedRun(rerun.Run)
	if err != nil {
		return approval.Approval{}, err
	}
	if !resume.Stopped {
		return approval.Approval{}, refuse(RefusedState, "%s", notStopped)
	}
	base := rerun.Spec
	return service.approvePlan(ctx, rerun.Spec, &base, rerun.Run, digest, rerun.ID)
}

// resumeApproved resumes the stopped run an approval of a rerun plan
// reruns, in place, under the approved plan, as a resume under an edited
// plan does. It checks the approval as a start does and asks the policies
// at run.start; the approval is spent in the transaction that starts the
// resumed round, and stays pending if the resume is refused before it.
func (service *Service) resumeApproved(ctx context.Context, given approval.Approval, request ResumeRequest) (WorkflowRunView, error) {
	// Asked first, as a start asks it: a project source that came to
	// enforce something since the approval refuses the resume.
	project, err := service.store.ProjectForTask(ctx, given.TaskID)
	if err != nil {
		return WorkflowRunView{}, fmt.Errorf("load the run's project: %w", err)
	}
	if service.hasSources() {
		if _, err := service.checkSources(ctx, project); err != nil {
			return WorkflowRunView{}, err
		}
	}
	// The reservation a revision of the rerun plan takes, held through the
	// resume, so the plan the approval is checked against is the one it
	// resumes under.
	reserved, err := service.reserveStart(given.WorkflowID)
	if err != nil {
		return WorkflowRunView{}, err
	}
	defer reserved()
	starter, _, err := service.approvalUse(ctx, given)
	if err != nil {
		return WorkflowRunView{}, err
	}
	release, err := service.claimApproval(given.ID)
	if err != nil {
		return WorkflowRunView{}, err
	}
	defer release()
	// What governs the run must be what it was when the plan was
	// approved, and the policies are asked at run.start, under the
	// configMu that resumeRun holds while the round takes its dependencies.
	check := func(ctx context.Context) error {
		policy, parts, err := service.policyDigest(project, given.Plan)
		if err != nil {
			return err
		}
		if policy != given.PolicyDigest {
			return refuse(RefusedApproval, "what governs this run changed after the plan was approved (%s); review it and approve it again", strings.Join(changedParts(given.PolicyParts, parts), ", "))
		}
		return service.decide(ctx, startDecision(project.ID, given, starter), &starter)
	}
	plan := given.Plan
	return service.resumeRun(approval.Spending(ctx, given.ID), given.RerunOf, check, request, &plan)
}

// EngineAnswer answers an inbox item that is not a review, as AnswerInput
// does: an input's text, a check's option, or a permission's or sign-in's
// allow or deny. An answer that reached a question cancelled meanwhile is
// refused, since it decided nothing.
func EngineAnswer(ctx context.Context, service *Service, request InputAnswer) (storage.InputRequest, error) {
	if err := service.ready(); err != nil {
		return storage.InputRequest{}, err
	}
	answered, err := service.answerInput(ctx, request)
	if err != nil {
		return storage.InputRequest{}, err
	}
	if answered.State != storage.InputAnswered {
		return storage.InputRequest{}, refuse(RefusedState, "question %s was %s before the answer reached it", answered.ID, answered.State)
	}
	return answered.InputRequest, nil
}

// EngineReview decides the review gate decision names, as the person saw
// it in its run, stage, and round: it approves the run's pause, every gate
// of it, or sends the changes to the stages they name.
func EngineReview(ctx context.Context, service *Service, decision InputAnswer, approve bool, changes []FeedbackRequestItem) error {
	if err := service.ready(); err != nil {
		return err
	}
	input, err := service.store.Input(ctx, decision.InputID)
	if errors.Is(err, domain.ErrNotFound) {
		return notFound("decision %q was not found", decision.InputID)
	}
	if err != nil {
		return err
	}
	if !input.Review {
		return refuse(RefusedInvalid, "decision %s is not a review", input.ID)
	}
	if err := service.checkDecision(ctx, input, decision); err != nil {
		return err
	}
	if approve {
		_, err = service.approveReview(ctx, decision.RunID, decision.Round)
		return err
	}
	_, err = service.requestChanges(ctx, decision.RunID, FeedbackRequest{Round: decision.Round, Items: changes}, input.ID)
	return err
}

// EngineSendBack sends a run that ended, or is paused for review, back to
// the stages the changes name, with its draft comments, as RequestChanges
// does, in the round the person saw it in.
func EngineSendBack(ctx context.Context, service *Service, runID string, request FeedbackRequest) error {
	if err := service.ready(); err != nil {
		return err
	}
	_, err := service.requestChanges(ctx, runID, request, "")
	return err
}

// EngineCancel stops a run, as CancelWorkflowRun does. A live run is
// signalled, and its stored state follows when it ends, so the operation
// is written once the signal is given; a paused run's cancel is written
// with its move.
func EngineCancel(ctx context.Context, service *Service, runID string) error {
	if err := service.ready(); err != nil {
		return err
	}
	if _, err := service.cancelRun(ctx, runID); err != nil {
		return err
	}
	return service.store.RecordOperation(context.WithoutCancel(ctx), operation.KindCancel, runID)
}

// EngineResume starts a stopped run again where it stopped, as
// ResumeWorkflowRun does.
func EngineResume(ctx context.Context, service *Service, runID string, request ResumeRequest) error {
	if err := service.ready(); err != nil {
		return err
	}
	_, err := service.resumeRun(ctx, runID, nil, request, nil)
	return err
}

// sameJSON reports whether two values encode to the same JSON.
func sameJSON(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && bytes.Equal(left, right)
}
