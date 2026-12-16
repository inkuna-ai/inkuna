package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/rules"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/tracker"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// ApprovalView is a person's approval of one version of a plan
// (docs/adr/011-approvals.md), as the view and the engine see it.
type ApprovalView struct {
	ID         string `json:"id"`
	WorkflowID string `json:"workflowId"`
	TaskID     string `json:"taskId"`
	RerunOf    string `json:"rerunOf,omitempty"`
	// Digest names the approved version of the plan.
	Digest   string `json:"digest"`
	Approver string `json:"approver"`
	// ApprovedAt is RFC 3339.
	ApprovedAt string `json:"approvedAt"`
	// State is pending, used, or withdrawn.
	State string `json:"state"`
	// RunID is the run it started, once used.
	RunID string `json:"runId,omitempty"`
}

func approvalView(given approval.Approval) ApprovalView {
	return ApprovalView{
		ID: given.ID, WorkflowID: given.WorkflowID, TaskID: given.TaskID, RerunOf: given.RerunOf, Digest: given.Digest,
		Approver: given.Approver, ApprovedAt: given.ApprovedAt.Format(time.RFC3339Nano), State: string(given.State), RunID: given.Run,
	}
}

// ErrPlanChanged is a start refused because the plan its approval was
// revised from changed after the approval: it was planned again.
var ErrPlanChanged = errors.New("the plan changed after it was approved; review it and approve it again")

// planDigest names a version of a plan: its document's digest, the one
// the engine gives a caller (docs/adr/012-engine-on-local.md), so a caller
// approves the digest it was shown. It covers the task as well, so a title
// changed since names another version.
func planDigest(task domain.TaskSpec, spec domain.WorkflowSpec) (string, error) {
	return plandoc.Digest(task, spec)
}

// The inputs of the policy digest, by the name a refusal gives each.
const (
	policyPartRules    = "the repository's rules file"
	policyPartTracker  = "the tracker settings (.inkuna/tracker.yaml, branching.yaml's tracker, and inkuna.yaml's override)"
	policyPartDeclared = "the runtimes and MCP servers inkuna.yaml declares"
	policyPartStages   = "the shared stages the plan uses"
	policyPartServers  = "the MCP servers the plan grants"
	policyPartPolicies = "the registered policies"
)

// policyDigest digests what, besides the plan, decides what a run of it may
// do (docs/adr/011-approvals.md): the repository's rules file, wherever
// inkuna.yaml puts it, the tracker settings as a run would resolve them, the
// runtimes and MCP servers inkuna.yaml declares, the plan's stage and MCP
// server digests, and the registered policies. It returns the digest and
// each input's own, so a start that finds it changed can say which. The
// caller holds configMu.
func (service *Service) policyDigest(project storage.Project, spec domain.WorkflowSpec) (string, map[string]string, error) {
	parts := make(map[string]string, 6)
	digest := func(data []byte) string {
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	// The file loadRules reads, named with its path, so pointing inkuna.yaml
	// at another file changes the digest even when the two read the same.
	rulesPath, _ := service.repositoryPath(project, func(repository config.RepositoryConfig) string { return repository.Rules }, rules.RelativePath)
	data, err := os.ReadFile(rulesPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		parts[policyPartRules] = digest([]byte(rulesPath + "\nabsent"))
	case err != nil:
		return "", nil, fmt.Errorf("read %s: %w", rulesPath, err)
	default:
		parts[policyPartRules] = digest(append([]byte(rulesPath+"\n"), data...))
	}
	// What a run's story may write is resolved at its start from all three,
	// so a change to any is a change to what the person approved.
	settings, resolveErr := tracker.Resolve(project.Repository, service.config.File.TrackerOverride(project.Repository))
	var resolved string
	if resolveErr != nil {
		resolved = resolveErr.Error()
	}
	for name, value := range map[string]any{
		policyPartTracker: struct {
			Settings tracker.Settings `json:"settings"`
			Err      string           `json:"error,omitempty"`
		}{settings, resolved},
		policyPartDeclared: struct {
			Runtimes   any `json:"runtimes"`
			MCPServers any `json:"mcpServers"`
		}{service.config.File.Runtimes, service.config.File.MCPServers},
		policyPartStages:   spec.StageDigests,
		policyPartServers:  spec.MCPServerDigests,
		policyPartPolicies: service.extensions.policyNames(),
	} {
		data, err := json.Marshal(value)
		if err != nil {
			return "", nil, fmt.Errorf("digest %s: %w", name, err)
		}
		parts[name] = digest(data)
	}
	names := make([]string, 0, len(parts))
	for name := range parts {
		names = append(names, name)
	}
	sort.Strings(names)
	var whole strings.Builder
	for _, name := range names {
		fmt.Fprintf(&whole, "%s\t%s\n", name, parts[name])
	}
	return digest([]byte(whole.String())), parts, nil
}

// changedParts names the inputs of the policy digest that differ, in a
// fixed order.
func changedParts(before, now map[string]string) []string {
	var changed []string
	for name, value := range now {
		if before[name] != value {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	return changed
}

// ApprovePlan records the person's approval of the plan they see: the
// persisted plan as they edited it. It checks the plan as starting one
// always has, asks the policies at plan.approve, and records an approval
// bound to the plan's version, the policy digest, and the approver.
// StartApproval starts a run from it.
func (service *Service) ApprovePlan(workflowJSON string) (ApprovalView, error) {
	if err := service.ready(); err != nil {
		return ApprovalView{}, err
	}
	var approved domain.WorkflowSpec
	if err := json.Unmarshal([]byte(workflowJSON), &approved); err != nil {
		return ApprovalView{}, fmt.Errorf("decode workflow: %w", err)
	}
	given, err := service.approvePlan(service.context(), approved, nil, "", "", "")
	if err != nil {
		return ApprovalView{}, err
	}
	return approvalView(given), nil
}

// approvePlan is ApprovePlan for a plan edited from base: the persisted plan
// when base is nil, else the plan of the stopped run rerunOf, which a run
// from the approval starts over from. want, when set, is the digest of base
// the caller saw: the engine's Approve names it, and a base at another
// digest is refused with ErrPlanChanged. ctx carries the engine's operation
// to the store; cancelling it ends the wait for the policies, and nothing
// once the approval is being recorded.
func (service *Service) approvePlan(ctx context.Context, approved domain.WorkflowSpec, base *domain.WorkflowSpec, rerunOf, want string, rerunPlan string) (approval.Approval, error) {
	if err := domain.ValidateRoutedWorkflow(approved); err != nil {
		return approval.Approval{}, refusing(RefusedInvalid, err)
	}
	// Asked before configMu is taken, so a slow provider holds up no save.
	principal, err := service.principal(ctx)
	if err != nil {
		return approval.Approval{}, err
	}
	if service.hasSources() {
		if project, err := service.store.ProjectForTask(ctx, approved.TaskID); err == nil {
			if _, err := service.checkSources(ctx, project); err != nil {
				return approval.Approval{}, err
			}
		}
	}
	given, project, err := service.bindApproval(ctx, approved, base, rerunOf, want, principal)
	if err != nil {
		return approval.Approval{}, err
	}
	given.RerunPlan = rerunPlan
	// Reserved, as a start reserves it, so the policies are never asked to
	// approve a plan that is running or being started, which Go refuses.
	release, err := service.reserveStart(given.WorkflowID)
	if err != nil {
		return approval.Approval{}, err
	}
	defer release()
	// Every check of Go's has passed, and nothing is written yet.
	if err := service.decide(ctx, planDecision(project, given.Plan, rerunOf), &principal); err != nil {
		return approval.Approval{}, err
	}
	if err := service.store.SaveApproval(context.WithoutCancel(ctx), given); err != nil {
		return approval.Approval{}, fmt.Errorf("record the approval: %w", err)
	}
	service.auditApproval("plan.approve", principal, project, given, "Approved the plan")
	return given, nil
}

// bindApproval checks an approved plan against what Go rebuilds from base
// and the person's edits, under configMu, and returns the approval that
// binds it, not yet recorded, and its project.
func (service *Service) bindApproval(ctx context.Context, approved domain.WorkflowSpec, base *domain.WorkflowSpec, rerunOf, want string, principal extension.Principal) (approval.Approval, string, error) {
	service.configMu.RLock()
	defer service.configMu.RUnlock()
	var revision approvalRevision
	var from domain.WorkflowSpec
	var err error
	if base == nil {
		if from, err = service.store.Workflow(ctx, approved.ID); err != nil {
			return approval.Approval{}, "", fmt.Errorf("load planned workflow: %w", err)
		}
		revision, err = service.reviseApproval(ctx, approved)
	} else {
		from = *base
		revision, err = service.reviseFrom(ctx, *base, approved)
	}
	if err != nil {
		return approval.Approval{}, "", err
	}
	if err := checkApprovalCurrent(revision.spec, approved); err != nil {
		return approval.Approval{}, "", refusing(RefusedState, err)
	}
	project, err := service.store.ProjectForTask(ctx, revision.spec.TaskID)
	if err != nil {
		return approval.Approval{}, "", fmt.Errorf("load workflow project: %w", err)
	}
	if err := refuseRemoved(project); err != nil {
		return approval.Approval{}, "", err
	}
	digest, err := planDigest(revision.task, revision.spec)
	if err != nil {
		return approval.Approval{}, "", err
	}
	baseDigest, err := planDigest(revision.task, from)
	if err != nil {
		return approval.Approval{}, "", err
	}
	if want != "" && baseDigest != want {
		return approval.Approval{}, "", ErrPlanChanged
	}
	policy, parts, err := service.policyDigest(project, revision.spec)
	if err != nil {
		return approval.Approval{}, "", err
	}
	return approval.Approval{
		ID: service.newID("approval"), WorkflowID: revision.spec.ID, TaskID: revision.spec.TaskID, RerunOf: rerunOf, Plan: revision.spec,
		Digest: digest, BaseDigest: baseDigest, PolicyDigest: policy, PolicyParts: parts, Approver: principal.ID, ApprovedAt: service.now(),
		State: approval.Pending,
	}, project.ID, nil
}

// StartApproval starts a run from a pending approval. The starter must be
// its approver, or a principal inkuna.yaml names under approvals.starters.
// It is refused when the plan the approval was revised from changed since
// (ErrPlanChanged), when the policy digest changed, naming what, or when a
// policy refuses at run.start. The approval is spent in the transaction
// that records the run.
func (service *Service) StartApproval(approvalID string) (WorkflowRunView, error) {
	if err := service.ready(); err != nil {
		return WorkflowRunView{}, err
	}
	given, err := service.store.Approval(service.context(), approvalID)
	if errors.Is(err, domain.ErrNotFound) {
		return WorkflowRunView{}, notFound("approval %q was not found", approvalID)
	}
	if err != nil {
		return WorkflowRunView{}, err
	}
	return service.startApproval(service.context(), given)
}

// startApproval checks a stored approval before the run starts. ctx
// carries the engine's operation to the store; cancelling it ends the wait
// for the policies, and nothing once the run is being recorded.
func (service *Service) startApproval(ctx context.Context, given approval.Approval) (WorkflowRunView, error) {
	starter, base, err := service.approvalUse(ctx, given)
	if err != nil {
		return WorkflowRunView{}, err
	}
	// The run is revised from this snapshot, the one just checked, never
	// from the plan loaded again.
	return service.startApproved(ctx, given, base, starter)
}

// approvalUse checks that the approval can be used now, by the principal
// asking: it is still pending, they are its approver or one
// approvals.starters names, and the plan it was revised from is unchanged.
// It returns them and that plan: a rerun plan's for an approval of one, the
// stopped run's for the desktop's start-over, and the stored plan's for
// any other.
func (service *Service) approvalUse(ctx context.Context, given approval.Approval) (extension.Principal, domain.WorkflowSpec, error) {
	switch given.State {
	case approval.Used:
		return extension.Principal{}, domain.WorkflowSpec{}, refuse(RefusedState, "this approval already started run %s; approve the plan again to run it again", given.Run)
	case approval.Withdrawn:
		return extension.Principal{}, domain.WorkflowSpec{}, refuse(RefusedState, "this approval was withdrawn; approve the plan again to run it")
	}
	starter, err := service.principal(ctx)
	if err != nil {
		return extension.Principal{}, domain.WorkflowSpec{}, err
	}
	service.configMu.RLock()
	starters := slices.Clone(service.config.File.Approvals.Starters)
	service.configMu.RUnlock()
	if starter.ID != given.Approver && !slices.Contains(starters, starter.ID) {
		return extension.Principal{}, domain.WorkflowSpec{}, refuse(RefusedState, "%s approved this plan, and only they, or someone approvals.starters in inkuna.yaml names, may start it", given.Approver)
	}
	var base domain.WorkflowSpec
	switch {
	case given.RerunPlan != "":
		var rerun storage.RerunPlan
		rerun, err = service.store.RerunPlan(ctx, given.RerunPlan)
		base = rerun.Spec
	case given.RerunOf != "":
		base, err = service.store.ExecutionPlan(ctx, given.RerunOf)
	default:
		base, err = service.store.Workflow(ctx, given.WorkflowID)
	}
	if err != nil {
		return extension.Principal{}, domain.WorkflowSpec{}, fmt.Errorf("load the approved plan's base: %w", err)
	}
	if err := service.checkBase(ctx, given, base); err != nil {
		return extension.Principal{}, domain.WorkflowSpec{}, err
	}
	return starter, base, nil
}

// checkBase refuses with ErrPlanChanged when base, with its task as stored
// now, is not the plan the approval was revised from. An approval recorded
// before plans had one digest has another and is refused, so its plan is
// approved again.
func (service *Service) checkBase(ctx context.Context, given approval.Approval, base domain.WorkflowSpec) error {
	task, err := service.store.Task(ctx, given.TaskID)
	if err != nil {
		return fmt.Errorf("load the approved plan's task: %w", err)
	}
	digest, err := planDigest(task, base)
	if err != nil {
		return err
	}
	if digest != given.BaseDigest {
		return ErrPlanChanged
	}
	return nil
}

// startDecision is what the policies are asked at run.start.
func startDecision(projectID string, given approval.Approval, starter extension.Principal) extension.Decision {
	return extension.Decision{Point: extension.PointRunStart, Project: projectID, Details: map[string]string{
		"approval": given.ID, "workflow": given.WorkflowID, "task": given.TaskID, "rerunOf": given.RerunOf,
		"approver": given.Approver, "starter": starter.ID,
	}}
}

// WithdrawApproval takes back a pending approval, which then starts
// nothing. Only its approver may.
func (service *Service) WithdrawApproval(approvalID string) (ApprovalView, error) {
	if err := service.ready(); err != nil {
		return ApprovalView{}, err
	}
	principal, err := service.principal(service.context())
	if err != nil {
		return ApprovalView{}, err
	}
	ctx := service.context()
	given, err := service.store.Approval(ctx, approvalID)
	if errors.Is(err, domain.ErrNotFound) {
		return ApprovalView{}, fmt.Errorf("approval %q was not found", approvalID)
	}
	if err != nil {
		return ApprovalView{}, err
	}
	if given.Approver != principal.ID {
		return ApprovalView{}, fmt.Errorf("%s gave this approval, and only they may withdraw it", given.Approver)
	}
	release, err := service.claimApproval(approvalID)
	if err != nil {
		return ApprovalView{}, err
	}
	defer release()
	withdrawn, err := service.store.WithdrawApproval(ctx, approvalID)
	if errors.Is(err, approval.ErrNotPending) {
		return ApprovalView{}, errors.New("this approval was already used or withdrawn")
	}
	if err != nil {
		return ApprovalView{}, err
	}
	project, _ := service.store.ProjectForTask(ctx, withdrawn.TaskID)
	service.auditApproval("approval.withdraw", principal, project.ID, withdrawn, "Withdrew the approval")
	return approvalView(withdrawn), nil
}

// auditApproval records a decision about an approval that started no run
// yet.
func (service *Service) auditApproval(decision string, principal extension.Principal, projectID string, given approval.Approval, summary string) {
	service.auditDecision(decision, principal, executionForAudit(projectID, given), summary, map[string]string{
		"workflow": given.WorkflowID, "approval": given.ID, "digest": given.Digest, "rerunOf": given.RerunOf,
	})
}

// claimApproval marks an approval as being acted on until the returned
// release, or refuses while a start or a withdrawal holds it. A start holds
// it from before run.start is asked until the approval is spent, so a
// withdrawal can never land between the start's writes (proposed
// configuration, the approved workflow) and the spend that would then fail.
func (service *Service) claimApproval(id string) (func(), error) {
	service.runsMu.Lock()
	defer service.runsMu.Unlock()
	if service.claimed[id] {
		return nil, busy("a run is being started from this approval, or it is being withdrawn; try again once that is done")
	}
	if service.claimed == nil {
		service.claimed = make(map[string]bool)
	}
	service.claimed[id] = true
	return func() {
		service.runsMu.Lock()
		defer service.runsMu.Unlock()
		delete(service.claimed, id)
	}, nil
}
