package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// story is a store a test writes a run's history to, on a clock it moves.
type story struct {
	t     *testing.T
	ctx   context.Context
	clock *fakeclock.Clock
	store *storage.Store
	plan  domain.WorkflowSpec
}

func newStory(t *testing.T) *story {
	t.Helper()
	clock := fakeclock.New()
	store, err := storage.Open(filepath.Join(t.TempDir(), "inkuna.db"), storage.WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	told := &story{t: t, ctx: context.Background(), clock: clock, store: store}
	budget := domain.Budget{WallTimeSeconds: 60}
	told.do(store.UpsertProject(told.ctx, storage.Project{ID: "project-1", Name: "SECRET_TEXT project", Repository: "/SECRET_TEXT/repository", DefaultRuntime: domain.RuntimeClaude}))
	told.do(store.SaveTask(told.ctx, "project-1", "planned", domain.TaskSpec{Version: 1, ID: "task-1", Kind: domain.TaskImplementation, Title: "SECRET_TEXT title", Objective: "SECRET_TEXT objective", Repository: "/SECRET_TEXT/repository", Budget: budget}))
	told.plan = domain.WorkflowSpec{Version: 1, ID: "workflow-1", TaskID: "task-1", DefaultRuntime: domain.RuntimeClaude, RoutingPolicyVersion: 2, MaxConcurrency: 1, CreatedAt: fakeclock.Start, Steps: []domain.WorkflowStep{
		{ID: "implement", Title: "SECRET_TEXT step", Kind: domain.StepAgent, Agent: "implementer", Runtime: domain.RuntimeClaude, Permission: domain.PermissionWorktree, AllowedPaths: []string{"."}, Budget: budget,
			ModelSelection: &domain.ModelSelection{Model: "opus", ReasoningEffort: "high", Source: "policy", Rationale: "SECRET_TEXT rationale"}},
		{ID: "verify", Title: "Verify", Kind: domain.StepEvaluation, DependsOn: []string{"implement"}, Permission: domain.PermissionReadOnly, Budget: budget},
		{ID: "approval", Title: "Approve", Kind: domain.StepApproval, DependsOn: []string{"verify"}, Permission: domain.PermissionReadOnly, Budget: budget},
	}}
	told.do(store.SaveWorkflow(told.ctx, "planned", told.plan))
	return told
}

func (told *story) do(err error) {
	told.t.Helper()
	if err != nil {
		told.t.Fatal(err)
	}
}

// approve records an approval of the plan, edited when base is not its
// digest.
func (told *story) approve(id, base string) {
	told.t.Helper()
	told.do(told.store.SaveApproval(told.ctx, approval.Approval{ID: id, WorkflowID: "workflow-1", TaskID: "task-1", Plan: told.plan, Digest: "digest", BaseDigest: base, Approver: "person"}))
}

func (told *story) execution(id, state string, round int) storage.Execution {
	return storage.Execution{ID: id, WorkflowID: "workflow-1", TaskID: "task-1", ProjectID: "project-1", State: state, Title: "SECRET_TEXT run", Round: round,
		Worktree: "/SECRET_TEXT/worktree", Branch: "feature/SECRET_TEXT", BaseCommit: strings.Repeat("a", 40)}
}

// queue starts a run from an approval.
func (told *story) queue(id, approved string) {
	told.t.Helper()
	told.do(told.store.SaveExecutionFromApproval(told.ctx, told.execution(id, "queued", 1), approved))
	told.do(told.store.SaveExecutionPlan(told.ctx, id, told.plan))
}

// attempt runs a stage for a time and ends it in state.
func (told *story) attempt(run, stage string, round int, took time.Duration, state string) string {
	told.t.Helper()
	id := run + "-" + stage + "-" + string(rune('0'+round))
	told.do(told.store.StartRun(told.ctx, id, run, "workflow-1", stage, round, domain.RuntimeClaude, ""))
	told.do(told.store.AppendEvent(told.ctx, domain.RunEvent{Version: 1, RunID: id, Sequence: 1, Timestamp: told.clock.Now(), Kind: domain.EventLifecycle, Summary: "SECRET_TEXT started"}))
	told.clock.Advance(took)
	told.do(told.store.FinishRun(told.ctx, id, state, domain.HandoffResult{Summary: "SECRET_TEXT result"}))
	return id
}

// call stores a model call that ends now.
func (told *story) call(record domain.UsageRecord, took time.Duration) {
	told.t.Helper()
	record.TaskID, record.Turn, record.Agent, record.Outcome = "task-1", 1, "implementer", "completed"
	if record.Confidence == "" {
		record.Confidence = domain.ConfidenceExact
	}
	record.FinishedAt = told.clock.Now()
	record.StartedAt = record.FinishedAt.Add(-took)
	if _, err := told.store.RecordUsage(told.ctx, record); err != nil {
		told.t.Fatal(err)
	}
}

func (told *story) manifest(id RunID) Manifest {
	told.t.Helper()
	manifest, err := manifestOf(told.ctx, told.store, id)
	if err != nil {
		told.t.Fatal(err)
	}
	return manifest
}

func pointer[T any](value T) *T { return &value }

func claudeUsage(input, output int) domain.Usage {
	return domain.Usage{InputTokens: input, CacheWriteTokens: 20, CacheReadTokens: 300, OutputTokens: output, ReasoningTokens: pointer(5), Turns: 1}
}

// everything is a run that is planned, edited, fails its checks, is sent
// back, waits for a review, stops at a limit, and so has every field.
func everything(t *testing.T) *story {
	t.Helper()
	told := newStory(t)
	asked := told.clock.Now()
	told.clock.Advance(4 * time.Second)
	told.call(domain.UsageRecord{StepID: "staffing", CallID: "plan-call", Kind: domain.CallOrchestrator, Runtime: domain.RuntimeClaude, Model: "opus", ModelUsed: "claude-opus-5-6", Usage: claudeUsage(100, 10),
		Cost: domain.Cost{Source: domain.CostEstimated, Micros: 1_500, EstimatedMicros: 1_500, PricingVersion: 2}}, 3*time.Second)
	saved := told.clock.Now()
	told.do(told.store.SavePlanning(told.ctx, "workflow-1", storage.Planning{StartedAt: &asked, FinishedAt: &saved}))
	told.clock.Advance(30 * time.Second)
	told.approve("approval-1", "before the edit")
	told.queue("run-1", "approval-1")
	id, err := told.store.SaveRunConfiguration(told.ctx, storage.RunConfiguration{ExecutionID: "run-1", Round: 1, InkunaVersion: "0.5.0", Hash: "config-hash", Parts: map[string]string{"rules": "rules-hash", "skills": "skills-hash"}})
	told.do(err)
	told.do(told.store.SetRuntimeVersions(told.ctx, id, []storage.RuntimeVersion{{Name: domain.RuntimeClaude, Version: pointer("3.1.4")}}))
	told.clock.Advance(2 * time.Second)
	told.do(told.store.SaveExecution(told.ctx, told.execution("run-1", "running", 1)))
	told.do(told.store.SaveExecutionPlan(told.ctx, "run-1", told.plan))

	// The first turn is made again.
	worker := domain.UsageRecord{ExecutionID: "run-1", StepID: "implement", CallID: "run-1-implement-1", Kind: domain.CallWorker, Runtime: domain.RuntimeClaude, Model: "opus", ModelUsed: "claude-opus-5-6", Usage: claudeUsage(1_000, 200),
		Cost: domain.Cost{Source: domain.CostReported, Micros: 250_000, EstimatedMicros: 240_000, PricingVersion: 2}}
	told.attempt("run-1", "implement", 1, 10*time.Second, "completed")
	told.call(worker, 9*time.Second)
	told.call(worker, 4*time.Second)
	told.do(told.store.SaveCommit(told.ctx, storage.CommitRecord{ExecutionID: "run-1", StepID: "implement", Round: 1, Hash: strings.Repeat("b", 40), Subject: "SECRET_TEXT", PatchSHA256: "first", Tree: "first"}))
	told.attempt("run-1", "verify", 1, 5*time.Second, "failed")
	round, err := told.store.StartCheckRound(told.ctx, "run-1", 1, []storage.FeedbackItem{{ID: "failed-check", Target: "implement", From: storage.FeedbackFromCheck, Text: "SECRET_TEXT failure"}}, nil)
	if err != nil || !round.Started {
		t.Fatalf("the check round = %+v %v", round, err)
	}
	told.attempt("run-1", "implement", 2, 7*time.Second, "completed")
	told.do(told.store.SaveCommit(told.ctx, storage.CommitRecord{ExecutionID: "run-1", StepID: "implement", Round: 2, Hash: strings.Repeat("c", 40), Subject: "SECRET_TEXT", PatchSHA256: strings.Repeat("d", 64), Tree: strings.Repeat("e", 40)}))
	told.attempt("run-1", "verify", 2, 5*time.Second, "completed")

	told.do(told.store.SaveInput(told.ctx, storage.InputRequest{ID: "review-1", ExecutionID: "run-1", StepID: "approval", Agent: "human", AskedBy: "rule", Question: "SECRET_TEXT question", Review: true, State: storage.InputPending, Round: 2}))
	told.do(told.store.SaveExecution(told.ctx, told.execution("run-1", "reviewing", 2)))
	told.clock.Advance(time.Minute)
	if claimed, err := told.store.ClaimInput(told.ctx, "review-1", storage.ReviewApproved, "person"); err != nil || !claimed {
		t.Fatalf("answering the review = %v %v", claimed, err)
	}
	if done, err := told.store.FinishDelivery(told.ctx, "review-1", true); err != nil || !done {
		t.Fatalf("delivering the review = %v %v", done, err)
	}
	if resumed, err := told.store.ResumeReview(told.ctx, "run-1", 2); err != nil || !resumed {
		t.Fatalf("going on after the review = %v %v", resumed, err)
	}
	told.do(told.store.SaveExecution(told.ctx, told.execution("run-1", "running", 2)))
	told.clock.Advance(time.Second)
	told.do(told.store.SetUncommitted(told.ctx, "run-1", pointer(false)))
	ended := told.execution("run-1", "failed", 2)
	ended.Error, ended.FinishedAt = "SECRET_TEXT error", told.clock.Now()
	ended.Limited = &domain.LimitReached{Name: "calls", Max: 2, Used: 2}
	told.do(told.store.SaveExecution(told.ctx, ended))
	return told
}

// The golden manifest is the document's contract: every key, with a value
// wherever Inkuna can have one. A change to it that is not an addition
// changes ManifestVersion. Run with -update to record an addition.
func TestTheGoldenManifestCoversEveryField(t *testing.T) {
	t.Parallel()
	told := everything(t)
	manifest := told.manifest("run-1")
	run, err := readRunByID(told.ctx, told.store, "run-1")
	if err != nil || manifest.Plan.Digest == nil || *manifest.Plan.Digest != run.Digest {
		t.Fatalf("the plan = %+v, want the run's digest %s (%v)", manifest.Plan, run.Digest, err)
	}
	// It changes with the plan document, which has a version of its own.
	*manifest.Plan.Digest = "plan-digest"
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	path := filepath.Join("testdata", "manifest.golden.json")
	if *updateShapes {
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := bytes.ReplaceAll(golden, []byte("\r\n"), []byte("\n")); !bytes.Equal(encoded, want) {
		t.Fatalf("the manifest changed:\n%s\nwant\n%s", encoded, want)
	}
	if strings.Contains(string(encoded), "SECRET_TEXT") {
		t.Fatalf("the manifest holds text a person or a worker wrote:\n%s", encoded)
	}

	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	var nulls []string
	var walk func(any, string)
	walk = func(value any, path string) {
		switch value := value.(type) {
		case nil:
			nulls = append(nulls, path)
		case map[string]any:
			for key, inner := range value {
				walk(inner, strings.TrimPrefix(path+"."+key, "."))
			}
		case []any:
			if len(value) == 0 {
				nulls = append(nulls, path+"[]")
			}
			for _, inner := range value {
				walk(inner, path+"[]")
			}
		}
	}
	walk(document, "")
	slices.Sort(nulls)
	nulls = slices.Compact(nulls)
	// What only the benchmark knows, and what a check or a gate stage, or an
	// attempt that succeeded, has none of.
	want := []string{
		"record.acceptance_pass", "record.arm_id", "record.experiment_id", "record.grader_version", "record.human_minutes", "record.log_path", "record.policy_pass",
		"record.regression_pass", "record.repetition", "record.seed", "record.task_id", "record.violation_count",
		"stages[].agent", "stages[].attempts[]", "stages[].attempts[].error", "stages[].effort", "stages[].model", "stages[].models[]", "stages[].runtime",
	}
	if !slices.Equal(nulls, want) {
		t.Fatalf("without a value: %q\nwant %q", nulls, want)
	}
}

// Every key is always there: no field of the document is ever left out.
func TestNoManifestFieldIsLeftOut(t *testing.T) {
	t.Parallel()
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		for slices.Contains([]reflect.Kind{reflect.Pointer, reflect.Slice, reflect.Map}, typ.Kind()) {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ == reflect.TypeFor[time.Time]() || seen[typ] {
			return
		}
		seen[typ] = true
		for field := range typ.Fields() {
			name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" || name == "-" || options != "" {
				t.Errorf("%s.%s has the tag %q, want a name and no options", typ, field.Name, field.Tag.Get("json"))
			}
			walk(field.Type)
		}
	}
	walk(reflect.TypeFor[Manifest]())
}

func TestTheRunRecordSaysOnlyWhatIsKnown(t *testing.T) {
	t.Parallel()
	reported := domain.Cost{Source: domain.CostReported, Micros: 100}
	estimated := domain.Cost{Source: domain.CostEstimated, Micros: 50, PricingVersion: 2}
	call := func(runtime domain.Runtime, model string, usage domain.Usage, cost domain.Cost) domain.UsageRecord {
		return domain.UsageRecord{Runtime: runtime, ModelUsed: model, Usage: usage, Cost: cost, Confidence: domain.ConfidenceExact}
	}
	claude := call(domain.RuntimeClaude, "claude-opus-5-6", claudeUsage(10, 7), reported)
	copilot := call(domain.RuntimeCopilot, "gpt", domain.Usage{OutputTokens: 9, PremiumMilli: 330}, domain.Cost{Source: domain.CostUnknown})
	round := func(hash *string, runtimes ...ManifestRuntime) ManifestConfigurationRound {
		return ManifestConfigurationRound{Hash: hash, Runtimes: runtimes}
	}
	v1, v2 := ManifestRuntime{Name: "claude", Version: pointer("1")}, ManifestRuntime{Name: "claude", Version: pointer("2")}
	hash := pointer("hash")
	for _, test := range []struct {
		name   string
		calls  []domain.UsageRecord
		rounds []ManifestConfigurationRound
		want   RunRecord
	}{
		{name: "one runtime, one model, one configuration", calls: []domain.UsageRecord{claude, claude}, rounds: []ManifestConfigurationRound{round(hash, v1), round(hash, v1)},
			want: RunRecord{ConfigHash: hash, RuntimeVersion: pointer("1"), ModelID: pointer("claude-opus-5-6"), InputTokens: pointer(int64(60)), CachedTokens: pointer(int64(600)), OutputTokens: pointer(int64(14)), ReasoningTokens: pointer(int64(10)),
				CostUSD: pointer(0.0002), CostSource: pointer(RecordCostReported)}},
		{name: "reported and estimated costs are mixed", calls: []domain.UsageRecord{claude, call(domain.RuntimeClaude, "claude-opus-5-6", claudeUsage(10, 7), estimated)}, rounds: []ManifestConfigurationRound{round(hash, v1)},
			want: RunRecord{ConfigHash: hash, RuntimeVersion: pointer("1"), ModelID: pointer("claude-opus-5-6"), InputTokens: pointer(int64(60)), CachedTokens: pointer(int64(600)), OutputTokens: pointer(int64(14)), ReasoningTokens: pointer(int64(10)),
				CostUSD: pointer(0.00015), CostSource: pointer(RecordCostMixed)}},
		{name: "a runtime that reports no input, priced at nothing known", calls: []domain.UsageRecord{claude, copilot}, rounds: []ManifestConfigurationRound{round(hash, v1)},
			want: RunRecord{ConfigHash: hash, OutputTokens: pointer(int64(16)), CostSource: pointer(RecordCostUnknown)}},
		{name: "a call that reported nothing", calls: []domain.UsageRecord{claude, call(domain.RuntimeClaude, "", domain.Usage{}, domain.Cost{Source: domain.CostUnknown})}, rounds: []ManifestConfigurationRound{round(hash, v1)},
			want: RunRecord{ConfigHash: hash, RuntimeVersion: pointer("1"), CostSource: pointer(RecordCostUnknown)}},
		{name: "a configuration and a runtime that changed", calls: []domain.UsageRecord{claude}, rounds: []ManifestConfigurationRound{round(hash, v1), round(pointer("other"), v2)},
			want: RunRecord{ModelID: pointer("claude-opus-5-6"), InputTokens: pointer(int64(30)), CachedTokens: pointer(int64(300)), OutputTokens: pointer(int64(7)), ReasoningTokens: pointer(int64(5)),
				CostUSD: pointer(0.0001), CostSource: pointer(RecordCostReported)}},
		{name: "a configuration that could not be read, before the versions came", calls: []domain.UsageRecord{claude}, rounds: []ManifestConfigurationRound{round(nil), round(hash, v1)},
			want: RunRecord{ModelID: pointer("claude-opus-5-6"), InputTokens: pointer(int64(30)), CachedTokens: pointer(int64(300)), OutputTokens: pointer(int64(7)), ReasoningTokens: pointer(int64(5)),
				CostUSD: pointer(0.0001), CostSource: pointer(RecordCostReported)}},
		{name: "a run that made no call used nothing", rounds: []ManifestConfigurationRound{round(hash)},
			want: RunRecord{ConfigHash: hash, InputTokens: pointer(int64(0)), CachedTokens: pointer(int64(0)), OutputTokens: pointer(int64(0)), ReasoningTokens: pointer(int64(0)), CostUSD: pointer(0.0)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			manifest := Manifest{Configuration: ManifestConfiguration{Rounds: test.rounds}, Usage: ManifestUsage{Total: callsOf(test.calls)}}
			if len(test.rounds) > 0 {
				manifest.Configuration.Hash = test.rounds[len(test.rounds)-1].Hash
			}
			got, _ := json.MarshalIndent(recordOf(manifest, fakeclock.Start, test.calls, test.calls), "", " ")
			want, _ := json.MarshalIndent(test.want, "", " ")
			if !bytes.Equal(got, want) {
				t.Fatalf("record = %s\nwant %s", got, want)
			}
		})
	}

	// What the record leaves out is still added up in the usage.
	total := callsOf([]domain.UsageRecord{claude, copilot})
	if *total.InputTokens != 10 || total.InputUnreported != 1 || *total.CostMicros != 100 || total.Unpriced != 1 || total.PremiumMilli != 330 {
		t.Fatalf("usage = %+v, want what one call reported, and a count of the other", total)
	}
	if total := callsOf([]domain.UsageRecord{copilot}); total.InputTokens != nil || total.CostMicros != nil || *total.OutputTokens != 9 {
		t.Fatalf("usage = %+v, want no input and no cost, which nothing reported", total)
	}
}

// Only the first run of a plan counts its planning, in time and in calls.
func TestASecondRunOfAPlanDoesNotCountItsPlanning(t *testing.T) {
	t.Parallel()
	told := everything(t)
	told.approve("approval-2", "digest")
	told.queue("run-2", "approval-2")
	first, second := told.manifest("run-1"), told.manifest("run-2")
	if first.Usage.Planning == nil || first.Usage.Total.Calls != first.Usage.Run.Calls+1 || first.Time.Parts.PlanningMs == nil {
		t.Fatalf("the first run's usage = %+v, want its plan's call counted", first.Usage)
	}
	if second.Usage.Planning != nil || second.Usage.Total.Calls != 0 || second.Time.Parts.PlanningMs != nil {
		t.Fatalf("the second run's usage = %+v, want no planning", second.Usage)
	}
	if second.Final || second.State != RunQueued || *second.Record.ApprovalCount != 1 || *second.Plan.Revised {
		t.Fatalf("the second run = %+v, want a queued run of a plan approved once as it was", second)
	}
}

// A run from before its time, its configuration, and its approval were
// recorded says so, and is not given figures that look measured.
func TestAnOlderRunsManifestHasNulls(t *testing.T) {
	t.Parallel()
	told := newStory(t)
	old := told.execution("old", "running", 1)
	old.BaseCommit = ""
	// It was running when first seen, so its log has no queueing.
	told.do(told.store.SaveExecution(told.ctx, old))
	told.attempt("old", "implement", 1, time.Second, "completed")
	old.State, old.FinishedAt = "completed", told.clock.Now()
	told.do(told.store.SaveExecution(told.ctx, old))
	got := told.manifest("old")
	if got.Time.Parts != nil || got.Time.TotalMs != nil || got.Record.DurationMs != nil || got.Record.StartedAt != nil || got.Record.RetryCount != nil || got.Stages[0].Attempts[0].QueuedMs != nil {
		t.Fatalf("time = %+v, record = %+v; want no split and nothing drawn from one", got.Time, got.Record)
	}
	if got.Time.ElapsedMs < 1000 || got.Patch != nil || got.Record.PatchHash != nil || got.Plan.Revised != nil || got.Record.ApprovalCount != nil {
		t.Fatalf("manifest = %+v", got)
	}
	if got.InkunaVersion != nil || got.Configuration.Hash != nil || got.Record.ConfigHash != nil || got.Runtimes == nil || got.Configuration.Rounds == nil {
		t.Fatalf("configuration = %+v, want nulls and empty lists", got.Configuration)
	}
	if _, err := writePatch(told.ctx, told.store, "old", &bytes.Buffer{}); !errors.Is(err, ErrPatchUnavailable) {
		t.Fatalf("the patch of a run without a workspace = %v, want ErrPatchUnavailable", err)
	}
	if _, err := manifestOf(told.ctx, told.store, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing run = %v, want ErrNotFound", err)
	}
}

// A person's edit is seen wherever it was made: before the plan's approval,
// or in a rerun plan. The run a rerun was edited from stays as it was.
func TestAManifestSaysWhetherAPersonEditedThePlan(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	revised := func(id RunID) *bool {
		t.Helper()
		manifest, err := local.Manifest(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return manifest.Plan.Revised
	}
	run := stopped(t, offline, local, "edited")
	if was := revised(run.ID); was == nil || *was {
		t.Fatalf("a plan approved as it was made: revised = %v", was)
	}
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "cli:rerun", From: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	edit, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:revise", Plan: plan.ID, Digest: plan.Digest, Document: staffed(t, plan.Document, "security", "reviewer")})
	if err != nil {
		t.Fatal(err)
	}
	// Approved as revised, so the approval itself holds no edit.
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve", Plan: plan.ID, Digest: edit.Digest})
	if err != nil {
		t.Fatal(err)
	}
	over, err := local.Start(ctx, StartRequest{OperationID: "cli:start", Approval: approved.ID, Resume: &ResumeFrom{Round: 1, StartOver: true}})
	if err != nil {
		t.Fatal(err)
	}
	waitForRound(t, offline, local, over.ID, 1)
	if is := revised(over.ID); is == nil || !*is {
		t.Fatalf("a rerun under an edited plan: revised = %v", is)
	}
	if was := revised(run.ID); was == nil || *was {
		t.Fatalf("the run it was edited from: revised = %v", was)
	}
}

// A rerun plan can be revised once the run started from it has stopped,
// which does not change the plan that run ran.
func TestARevisionAfterTheRunIsNotItsHistory(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	run := stopped(t, offline, local, "revised-late")
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "cli:rerun", From: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := local.Approve(ctx, ApproveRequest{OperationID: "cli:approve", Plan: plan.ID, Digest: plan.Digest})
	if err != nil {
		t.Fatal(err)
	}
	over, err := local.Start(ctx, StartRequest{OperationID: "cli:start", Approval: approved.ID, Resume: &ResumeFrom{Round: 1, StartOver: true}})
	if err != nil {
		t.Fatal(err)
	}
	waitForRound(t, offline, local, over.ID, 1)
	// Refused while a run of the plan is active.
	if _, err := local.Cancel(ctx, CancelRequest{OperationID: "cli:cancel", Run: over.ID}); err != nil {
		t.Fatal(err)
	}
	waitForState(t, local, over.ID, RunCancelled)
	if _, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:revise", Plan: plan.ID, Digest: plan.Digest, Document: staffed(t, plan.Document, "security", "reviewer")}); err != nil {
		t.Fatal(err)
	}
	manifest, err := local.Manifest(ctx, over.ID)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Plan.Revised == nil || *manifest.Plan.Revised {
		t.Fatalf("revised = %v, want false: the plan was revised only after the run", manifest.Plan.Revised)
	}
}

func gitIn(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

// The manifest of a real run is the same from the engine and from a reader
// beside it, its time adds up, and its patch, applied to its base, gives
// its tree, even once the run's worktree is gone.
func TestARunsManifestAndPatchHoldTogether(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Files: map[string]string{"added.txt": "added\n", "README.md": "# Changed\n"}, Usage: claudeUsage(1200, 300)})
	paused := reviewing(t, offline, local, "Add a flag")
	reader := openReader(t, offline)
	ctx := context.Background()
	id := RunID(paused.ID)

	waiting, err := reader.Manifest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if waiting.Final || waiting.State != RunReviewing || len(waiting.Decisions) != 1 || waiting.Decisions[0].State != DecisionPending || waiting.Decisions[0].Verdict != nil {
		t.Fatalf("a run at its review = %+v", waiting)
	}
	if err := offline.ApproveReview(paused.ID, 1); err != nil {
		t.Fatal(err)
	}
	waitForState(t, local, id, RunCompleted)
	deletable(t, local, TaskID(paused.TaskID))

	want, err := local.Manifest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.Manifest(ctx, id)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("the reader's manifest = %+v %v\nthe engine's = %+v", got, err, want)
	}
	parts := got.Time.Parts
	if !got.Final || parts == nil || parts.QueueMs+parts.ExecutionMs+parts.CheckMs+parts.RemediationMs+parts.RetryMs+parts.WaitingMs+parts.StoppedMs+parts.OtherMs != got.Time.ElapsedMs {
		t.Fatalf("time = %+v, want parts that add up", got.Time)
	}
	if run, err := local.Run(ctx, id); err != nil || run.ElapsedMs-got.Time.ElapsedMs > 1 || got.Time.ElapsedMs-run.ElapsedMs > 1 {
		t.Fatalf("the run took %dms, and its manifest says %dms (%v)", run.ElapsedMs, got.Time.ElapsedMs, err)
	}
	if got.Plan.Revised == nil || *got.Plan.Revised || *got.Record.ApprovalCount != 2 || *got.Decisions[0].Verdict != event.VerdictApproved {
		t.Fatalf("plan = %+v, approvals = %d, decisions = %+v; want an unedited plan and a review approved", got.Plan, *got.Record.ApprovalCount, got.Decisions)
	}
	if got.Patch == nil || got.Patch.SHA256 == nil || got.Patch.Tree == nil || got.Patch.Head == got.Patch.Base || got.Record.ConfigHash == nil {
		t.Fatalf("patch = %+v, configuration = %+v", got.Patch, got.Configuration)
	}
	for _, private := range []string{"Add a flag", offline.Repository, offline.DataDir, paused.Branch} {
		if encoded, _ := json.Marshal(got); private != "" && strings.Contains(string(encoded), private) {
			t.Fatalf("the manifest holds %q: %s", private, encoded)
		}
	}

	if _, err := local.RemoveRunWorktree(ctx, id); err != nil {
		t.Fatal(err)
	}
	var patch, again bytes.Buffer
	named, err := reader.Patch(ctx, id, &patch)
	if err != nil || !reflect.DeepEqual(named, *got.Patch) {
		t.Fatalf("the patch = %+v %v, want %+v", named, err, *got.Patch)
	}
	if _, err := local.Patch(ctx, id, &again); err != nil || !bytes.Equal(patch.Bytes(), again.Bytes()) {
		t.Fatalf("the engine's patch differs from the reader's: %v", err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	gitIn(t, ".", "clone", "--quiet", "--no-checkout", offline.Repository, clone)
	gitIn(t, clone, "read-tree", named.Base)
	file := filepath.Join(t.TempDir(), "run.patch")
	if err := os.WriteFile(file, patch.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, clone, "apply", "--cached", file)
	if tree := gitIn(t, clone, "write-tree"); tree != *named.Tree {
		t.Fatalf("the patch applied to its base gives %s, want %s", tree, *named.Tree)
	}
}

// A patch that is not the one the run recorded is not written, not even in
// part.
func TestAPatchThatDoesNotMatchIsNotWritten(t *testing.T) {
	t.Parallel()
	repository := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.com"}, {"config", "commit.gpgsign", "false"}, {"commit", "-q", "--allow-empty", "-m", "base"}} {
		gitIn(t, repository, args...)
	}
	base := gitIn(t, repository, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repository, "file.txt"), []byte("text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repository, "add", ".")
	gitIn(t, repository, "commit", "-q", "-m", "change")
	head := gitIn(t, repository, "rev-parse", "HEAD")

	for _, test := range []struct {
		name, hash, head string
		want             string
	}{
		{name: "another hash", hash: strings.Repeat("0", 64), head: head, want: "the run recorded 000"},
		{name: "no hash", head: head, want: "was not recorded"},
		{name: "a commit that is gone", hash: strings.Repeat("0", 64), head: strings.Repeat("9", 40), want: "could not be read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			told := newStory(t)
			told.do(told.store.UpsertProject(told.ctx, storage.Project{ID: "project-1", Name: "Project", Repository: repository, DefaultRuntime: domain.RuntimeClaude}))
			run := told.execution("run-1", "completed", 1)
			run.BaseCommit = base
			told.do(told.store.SaveExecution(told.ctx, run))

			// Nothing committed is an empty patch, which is a measurement.
			var written bytes.Buffer
			if empty, err := writePatch(told.ctx, told.store, "run-1", &written); err != nil || written.Len() != 0 || empty.Head != base || *empty.SHA256 != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
				t.Fatalf("the patch of a run that committed nothing = %+v %v, %d bytes", empty, err, written.Len())
			}
			told.do(told.store.SaveCommit(told.ctx, storage.CommitRecord{ExecutionID: "run-1", StepID: "implement", Hash: test.head, PatchSHA256: test.hash}))
			if _, err := writePatch(told.ctx, told.store, "run-1", &written); !errors.Is(err, ErrPatchUnavailable) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("the patch = %v, want it unavailable because %q", err, test.want)
			}
			if written.Len() != 0 {
				t.Fatalf("%d bytes of it were written", written.Len())
			}
		})
	}
}
