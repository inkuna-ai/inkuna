package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

var bob = extension.Principal{ID: "bob-31c0", Name: "Bob"}

// approvalsService is a service whose principal the test sets, with
// policies registered beside the identity provider, and a plan to approve.
func approvalsService(t *testing.T, policies ...extension.Policy) (*Service, domain.WorkflowSpec, *fakeIdentity, string) {
	t.Helper()
	return approvalsServiceIn(t, t.TempDir(), policies...)
}

// approvalsServiceIn is approvalsService over the given repository.
func approvalsServiceIn(t *testing.T, repository string, policies ...extension.Policy) (*Service, domain.WorkflowSpec, *fakeIdentity, string) {
	t.Helper()
	service := workflowTestService(t, repository, &fakeruntime.Runtime{})
	spec := workflowTestSpec(t, service)
	provider := &fakeIdentity{principal: ada}
	registry, err := registerExtensions(extension.Product{}, []extension.Extension{&fakeExtension{name: "acme", identities: []extension.IdentityProvider{provider}, policies: policies}})
	if err != nil {
		t.Fatal(err)
	}
	for index := range registry.policies {
		registry.policies[index].timeout = settleTimeout
	}
	service.extensions = registry
	return service, spec, provider, repository
}

func approve(t *testing.T, service *Service, spec domain.WorkflowSpec) ApprovalView {
	t.Helper()
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	given, err := service.ApprovePlan(string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	return given
}

// An approval starts one run, which records who approved it and who
// started it; the approval then names the run, and starts no other.
func TestAnApprovalStartsOneRunAndSaysWhich(t *testing.T) {
	t.Parallel()
	service, spec, _, _ := approvalsService(t)
	given := approve(t, service, spec)
	if given.State != "pending" || given.Approver != ada.ID || given.Digest == "" || given.WorkflowID != spec.ID {
		t.Fatalf("the approval = %+v", given)
	}
	run, err := service.StartApproval(given.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, run.ID, "completed")
	execution, err := service.store.Execution(context.Background(), run.ID)
	if err != nil || execution.ApprovedBy != ada.ID || execution.StartedBy != ada.ID {
		t.Fatalf("the run records %+v %v, want ada as approver and starter", execution, err)
	}
	used, err := service.store.Approval(context.Background(), given.ID)
	if err != nil || used.State != "used" || used.Run != run.ID {
		t.Fatalf("the approval is %+v %v, want used by %s", used, err, run.ID)
	}
	if _, err := service.StartApproval(given.ID); err == nil || !strings.Contains(err.Error(), "already started run "+run.ID) {
		t.Fatalf("a second start from it = %v, want it refused", err)
	}
}

// Approving and starting are separate: approving starts nothing.
func TestApprovingStartsNothing(t *testing.T) {
	t.Parallel()
	service, spec, _, _ := approvalsService(t)
	approve(t, service, spec)
	if runs, err := service.store.Executions(context.Background(), 10); err != nil || len(runs) != 0 {
		t.Fatalf("an approval started %+v %v", runs, err)
	}
}

// A plan planned again after its approval is not the plan the person saw.
func TestAStartIsRefusedWhenThePlanChangedSince(t *testing.T) {
	t.Parallel()
	service, spec, _, _ := approvalsService(t)
	given := approve(t, service, spec)
	replanned := spec
	replanned.Steps = append([]domain.WorkflowStep(nil), spec.Steps...)
	replanned.Steps[0].Title = "Research again"
	if err := service.store.SaveWorkflow(context.Background(), "planned", replanned); err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartApproval(given.ID); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("a start after the plan changed = %v, want ErrPlanChanged", err)
	}
}

// The rules that govern a run changed after its plan was approved: the
// start is refused, and says what changed.
func TestAStartIsRefusedWhenWhatGovernsTheRunChanged(t *testing.T) {
	t.Parallel()
	service, spec, _, repository := approvalsService(t)
	given := approve(t, service, spec)
	if err := os.MkdirAll(filepath.Join(repository, ".inkuna"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, ".inkuna", "tracker.yaml"), []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := service.StartApproval(given.ID)
	if err == nil || !strings.Contains(err.Error(), "changed after the plan was approved") || !strings.Contains(err.Error(), ".inkuna/tracker.yaml") {
		t.Fatalf("a start after tracker.yaml changed = %v, want it refused, naming the file", err)
	}
	if runs, err := service.store.Executions(context.Background(), 10); err != nil || len(runs) != 0 {
		t.Fatalf("a refused start recorded %+v %v", runs, err)
	}
}

func TestAWithdrawnApprovalStartsNothing(t *testing.T) {
	t.Parallel()
	service, spec, provider, _ := approvalsService(t)
	given := approve(t, service, spec)
	provider.set(bob, nil)
	if _, err := service.WithdrawApproval(given.ID); err == nil || !strings.Contains(err.Error(), "only they may withdraw it") {
		t.Fatalf("someone else withdrawing it = %v, want it refused", err)
	}
	provider.set(ada, nil)
	withdrawn, err := service.WithdrawApproval(given.ID)
	if err != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("withdraw = %+v %v", withdrawn, err)
	}
	if _, err := service.StartApproval(given.ID); err == nil || !strings.Contains(err.Error(), "withdrawn") {
		t.Fatalf("a start from a withdrawn approval = %v, want it refused", err)
	}
}

// Only the approver starts an approval, unless inkuna.yaml names the
// starter; the run then records both.
func TestSomeoneElseStartsAnApprovalOnlyWhenTheConfigurationSaysSo(t *testing.T) {
	t.Parallel()
	service, spec, provider, _ := approvalsService(t)
	given := approve(t, service, spec)
	provider.set(bob, nil)
	if _, err := service.StartApproval(given.ID); err == nil || !strings.Contains(err.Error(), "approvals.starters") {
		t.Fatalf("bob starting ada's approval = %v, want it refused", err)
	}
	service.configMu.Lock()
	service.config.File.Approvals.Starters = []string{bob.ID}
	service.configMu.Unlock()
	run, err := service.StartApproval(given.ID)
	if err != nil {
		t.Fatalf("bob starting it once inkuna.yaml names him = %v", err)
	}
	waitForWorkflowRun(t, service, run.ID, "completed")
	if execution, err := service.store.Execution(context.Background(), run.ID); err != nil || execution.ApprovedBy != ada.ID || execution.StartedBy != bob.ID {
		t.Fatalf("the run records %+v %v, want ada approved and bob started", execution, err)
	}
}

// The policies are asked again at run.start, with both principals, and a
// refusal there leaves the approval pending.
func TestTheStartAsksThePoliciesAgain(t *testing.T) {
	t.Parallel()
	refusing := &fakePolicy{point: extension.PointRunStart, mode: policyRefuses, hung: make(chan struct{})}
	t.Cleanup(func() { close(refusing.hung) })
	service, spec, _, _ := approvalsService(t, refusing)
	given := approve(t, service, spec)
	if _, err := service.StartApproval(given.ID); err == nil || !strings.Contains(err.Error(), "acme/policy") {
		t.Fatalf("a start a policy refuses = %v, want the policy's refusal", err)
	}
	asked := refusing.decisions(extension.PointRunStart)
	if len(asked) != 1 || asked[0].Details["approver"] != ada.ID || asked[0].Details["starter"] != ada.ID || asked[0].Details["approval"] != given.ID {
		t.Fatalf("run.start was asked %+v", asked)
	}
	if still, err := service.store.Approval(context.Background(), given.ID); err != nil || still.State != "pending" {
		t.Fatalf("after a refused start the approval is %+v %v, want still pending", still, err)
	}
}

// An approval is of one plan: starting it runs that plan, never another
// one approved beside it.
func TestAnApprovalStartsThePlanItApproved(t *testing.T) {
	t.Parallel()
	service, spec, _, _ := approvalsService(t)
	given := approve(t, service, spec)
	if _, err := service.StartApproval("approval-of-something-else"); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("an approval that does not exist = %v", err)
	}
	run, err := service.StartApproval(given.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.WorkflowID != spec.ID {
		t.Fatalf("the approval started plan %s, want %s", run.WorkflowID, spec.ID)
	}
	waitForWorkflowRun(t, service, run.ID, "completed")
}

func TestThePolicyDigestNamesWhatChanged(t *testing.T) {
	t.Parallel()
	before := map[string]string{policyPartRules: "a", policyPartTracker: "absent", policyPartPolicies: "c"}
	now := map[string]string{policyPartRules: "b", policyPartTracker: "absent", policyPartPolicies: "d"}
	if got, want := changedParts(before, now), []string{policyPartPolicies, policyPartRules}; !slices.Equal(got, want) {
		t.Fatalf("changed = %q, want %q", got, want)
	}
}

// A withdrawal waits for no start: while a start from the approval is being
// decided, it is refused, and the start goes on to record its run, so a
// start never writes proposed configuration or the approved workflow for an
// approval taken back under it.
func TestAWithdrawalNeverLandsUnderAStart(t *testing.T) {
	t.Parallel()
	policy := &blockingPolicy{point: extension.PointRunStart, entered: make(chan struct{}), release: make(chan struct{})}
	service, spec, _, _ := approvalsService(t, policy)
	given := approve(t, service, spec)
	started := make(chan WorkflowRunView, 1)
	go func() {
		run, err := service.StartApproval(given.ID)
		if err != nil {
			t.Error(err)
		}
		started <- run
	}()
	<-policy.entered
	if _, err := service.WithdrawApproval(given.ID); err == nil || !strings.Contains(err.Error(), "being started") {
		t.Fatalf("a withdrawal during the start = %v, want it refused", err)
	}
	close(policy.release)
	run := <-started
	waitForWorkflowRun(t, service, run.ID, "completed")
	if used, err := service.store.Approval(context.Background(), given.ID); err != nil || used.State != "used" || used.Run != run.ID {
		t.Fatalf("the approval is %+v %v, want used by %s", used, err, run.ID)
	}
}

// The rules file the digest covers is the one inkuna.yaml points the
// repository at: editing it refuses the start, and editing the default file
// it replaces does not.
func TestThePolicyDigestCoversTheRulesFileInkunaYAMLNames(t *testing.T) {
	t.Parallel()
	service, spec, _, repository := approvalsService(t)
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(repository, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("flows.yaml", "version: 1\n")
	service.configMu.Lock()
	service.config.File.Repositories = []config.RepositoryConfig{{Name: "repository", Path: repository, Rules: "flows.yaml"}}
	service.configMu.Unlock()

	given := approve(t, service, spec)
	write(".inkuna/rules.yaml", "version: 1\n")
	run, err := service.StartApproval(given.ID)
	if err != nil {
		t.Fatalf("a start after the unused default rules file changed = %v", err)
	}
	waitForWorkflowRun(t, service, run.ID, "completed")

	given = approve(t, service, spec)
	write("flows.yaml", "version: 1\nflows: {}\n")
	if _, err := service.StartApproval(given.ID); err == nil || !strings.Contains(err.Error(), policyPartRules) {
		t.Fatalf("a start after flows.yaml changed = %v, want it refused, naming the rules file", err)
	}
}

// Removing inkuna.yaml's tracker override after an approval would let a run
// write tracker updates the approver saw switched off: the start is refused.
func TestThePolicyDigestCoversInkunaYAMLsTrackerOverride(t *testing.T) {
	t.Parallel()
	root := linearRepository(t, "version: 1\nupdates: { start: true }\n")
	service, spec, _, _ := approvalsServiceIn(t, root)
	off := false
	service.configMu.Lock()
	service.config.File.Repositories = []config.RepositoryConfig{{Name: "app", Path: root, Tracker: &config.TrackerOverride{Updates: config.TrackerUpdatesOverride{Start: &off}}}}
	service.configMu.Unlock()
	given := approve(t, service, spec)
	service.configMu.Lock()
	service.config.File.Repositories[0].Tracker = nil
	service.configMu.Unlock()
	if _, err := service.StartApproval(given.ID); err == nil || !strings.Contains(err.Error(), policyPartTracker) {
		t.Fatalf("a start after the override was removed = %v, want it refused, naming the tracker settings", err)
	}
}

// A start reads the plan's branch, which a title change names again, so the
// title cannot change while a run starts from the plan.
func TestATitleNeverChangesUnderAStart(t *testing.T) {
	t.Parallel()
	policy := &blockingPolicy{point: extension.PointRunStart, entered: make(chan struct{}), release: make(chan struct{})}
	service, spec, _, _ := approvalsService(t, policy)
	given := approve(t, service, spec)
	started := make(chan WorkflowRunView, 1)
	go func() {
		run, err := service.StartApproval(given.ID)
		if err != nil {
			t.Error(err)
		}
		started <- run
	}()
	<-policy.entered
	if _, err := service.SetPlanTitle(spec.ID, "Another title"); err == nil || !strings.Contains(err.Error(), "already being started") {
		t.Fatalf("a title change during the start = %v, want it refused", err)
	}
	close(policy.release)
	waitForWorkflowRun(t, service, (<-started).ID, "completed")
}

// The digest an approval binds is the plan document's, which holds the
// task: a title saved after the approval names another version.
func TestAStartIsRefusedWhenTheTitleChangedSince(t *testing.T) {
	t.Parallel()
	service, spec, _, _ := approvalsService(t)
	given := approve(t, service, spec)
	if _, err := service.SetPlanTitle(spec.ID, "Another title"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartApproval(given.ID); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("a start after the title changed = %v, want ErrPlanChanged", err)
	}
	task, err := service.store.Task(context.Background(), spec.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := plandoc.Digest(task, spec); given.Digest == want {
		t.Fatal("the approval's digest names the plan with its new title")
	}
}

// A shared stage that changed refuses the plan; failing to read the
// project or its rules is not a refusal, so a retry tries again.
func TestOnlyAChangedStageRefusesAPlan(t *testing.T) {
	t.Parallel()
	service, spec, _, _ := approvalsService(t)
	spec.StageDigests = map[string]string{"verify": "digest-of-a-stage-since-changed"}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err := service.checkStagesUnchanged(cancelled, spec)
	if _, refused := errors.AsType[*Refusal](err); refused || !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled lookup = %v, want the context's error, not a refusal", err)
	}
	err = service.checkStagesUnchanged(context.Background(), spec)
	if refusal, refused := errors.AsType[*Refusal](err); !refused || refusal.Code != RefusedState {
		t.Fatalf("a stage the rule no longer uses = %v, want refused as state", err)
	}
}

// A revision waits for no start: while the plan is being approved or
// started it is refused, as passing, and goes through once that is done.
func TestARevisionNeverLandsUnderAStart(t *testing.T) {
	t.Parallel()
	service, spec, _, _ := approvalsService(t)
	ctx := context.Background()
	task, err := service.store.Task(ctx, spec.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	// The plan as stored, which a caller of the engine reads.
	if spec, err = service.store.Workflow(ctx, spec.ID); err != nil {
		t.Fatal(err)
	}
	from, err := planDigest(task, spec)
	if err != nil {
		t.Fatal(err)
	}
	release, err := service.reserveStart(spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = EngineRevise(ctx, service, spec.ID, from, task, spec)
	if refusal, refused := errors.AsType[*Refusal](err); !refused || !refusal.Passing || !strings.Contains(err.Error(), "being started") {
		t.Fatalf("a revision while the plan is being started = %v, want a passing refusal", err)
	}
	release()
	if _, revised, err := EngineRevise(ctx, service, spec.ID, from, task, spec); err != nil || revised.ID != spec.ID {
		t.Fatalf("the revision once the start is done = %+v %v", revised.ID, err)
	}
}
