package fixture_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/pricing"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
)

func at(t *testing.T, stamp string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("parse the time %q: %v", stamp, err)
	}
	return parsed
}

func step(t *testing.T, run app.WorkflowRunView, id string) app.StepRunView {
	t.Helper()
	for _, step := range run.Steps {
		if step.ID == id {
			return step
		}
	}
	t.Fatalf("run %s has no step %s: %+v", run.ID, id, run.Steps)
	return app.StepRunView{}
}

// The two reviews fan out from the change and run only once it is made;
// the review gate joins them and holds the last stage until a person
// approves.
func TestStagesFanOutAndJoinAtTheReviewGate(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	offline.Runtime.
		On("implement", fakeruntime.Reply{Files: map[string]string{"feature.go": "package feature\n"}}).
		On("security", fakeruntime.Reply{Handoff: &domain.HandoffResult{Status: "completed", Summary: "Nothing unsafe"}}).
		On("tests", fakeruntime.Reply{Handoff: &domain.HandoffResult{Status: "completed", Summary: "Covered"}}).
		On("document", fakeruntime.Reply{Files: map[string]string{"docs/feature.md": "# Feature\n"}})

	run := offline.Start(offline.Plan("Add the feature"))
	paused := offline.WaitFor(run.ID, "reviewing")
	for _, id := range []string{"implement", "security", "tests"} {
		if got := step(t, paused, id).State; got != "completed" {
			t.Fatalf("step %s is %s at the gate, want completed", id, got)
		}
	}
	if got := step(t, paused, "document").State; got != "pending" {
		t.Fatalf("the stage after the gate is %s before approval, want pending", got)
	}
	implemented := at(t, step(t, paused, "implement").FinishedAt)
	for _, id := range []string{"security", "tests"} {
		if started := at(t, step(t, paused, id).StartedAt); !started.After(implemented) {
			t.Fatalf("%s started at %v, before implement finished at %v", id, started, implemented)
		}
	}
	if offline.Runtime.Calls("document") != 0 {
		t.Fatal("the stage after the gate ran before approval")
	}

	if err := offline.ApproveReview(run.ID, 1); err != nil {
		t.Fatal(err)
	}
	done := offline.WaitFor(run.ID, "completed")
	if got := step(t, done, "document").State; got != "completed" {
		t.Fatalf("document is %s after approval, want completed", got)
	}
	for _, id := range []string{"implement", "security", "tests", "document"} {
		if calls := offline.Runtime.Calls(id); calls != 1 {
			t.Fatalf("%s was called %d times, want once", id, calls)
		}
	}
}

// Each stage's call is recorded with what it used, what that cost, and how
// long it took on the fixture's clock, and the run and its task add them up.
func TestUsageAndCostAddUpOverTheRun(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	used := map[string]domain.Usage{
		"implement": {InputTokens: 12000, OutputTokens: 3000, Turns: 4},
		"security":  {InputTokens: 4000, OutputTokens: 500, Turns: 1},
		"tests":     {InputTokens: 5000, OutputTokens: 700, Turns: 2},
		"document":  {InputTokens: 2000, OutputTokens: 900, Turns: 1},
	}
	took := map[string]time.Duration{"implement": 40 * time.Minute, "document": 5 * time.Minute}
	for id, usage := range used {
		offline.Runtime.On(id, fakeruntime.Reply{Usage: usage, Delay: took[id], Acted: true})
	}
	run := offline.Start(offline.Plan("Add the feature"))
	offline.WaitFor(run.ID, "reviewing")
	if err := offline.ApproveReview(run.ID, 1); err != nil {
		t.Fatal(err)
	}
	offline.WaitFor(run.ID, "completed")

	report, err := app.RunUsageOf(context.Background(), offline.Service, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Calls) != len(used) {
		t.Fatalf("the run recorded %d calls, want %d: %+v", len(report.Calls), len(used), report.Calls)
	}
	var total domain.Usage
	for _, call := range report.Calls {
		want, ok := used[call.StepID]
		if !ok || call.Usage != want {
			t.Fatalf("step %s recorded %+v, want %+v", call.StepID, call.Usage, want)
		}
		if cost := pricing.Default().Cost(call.Runtime, call.ModelName(), call.Usage); call.Cost != cost || cost.Source != domain.CostEstimated {
			t.Fatalf("step %s cost %+v, want %+v", call.StepID, call.Cost, cost)
		}
		// The reviews run at once and share the clock, so only the stages
		// that run alone are held to their own delay.
		if delay, alone := took[call.StepID]; alone && (call.Duration() < delay || call.Duration() > delay+time.Second) {
			t.Fatalf("step %s took %v on the clock, want %v", call.StepID, call.Duration(), delay)
		}
		total = total.Add(call.Usage)
	}
	if report.Total != total {
		t.Fatalf("the run's total is %+v, want %+v", report.Total, total)
	}
	if report.Cost != domain.TotalCost(report.Calls) || report.Cost.EstimatedMicros <= 0 || report.Cost.UnknownCalls != 0 {
		t.Fatalf("the run's cost is %+v", report.Cost)
	}
	cost, err := app.TaskCostOf(context.Background(), offline.Service, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if cost.Total.Cost != report.Cost || cost.Total.Usage != report.Total || cost.Total.Calls != len(report.Calls) {
		t.Fatalf("the task's totals are %+v, want the run's %+v over %d calls", cost.Total, report, len(report.Calls))
	}
}

// A crash while a stage runs leaves the run as it was stored. The next start
// marks it interrupted, and resuming it runs the stage again and carries on.
func TestARunACrashInterruptedResumes(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	offline.Runtime.On("implement",
		fakeruntime.Reply{Block: true},
		fakeruntime.Reply{Files: map[string]string{"feature.go": "package feature\n"}})
	run := offline.Start(offline.Plan("Add the feature"))
	offline.WaitForStep(run.ID, "implement", "running")
	deadline := time.Now().Add(fixture.Wait)
	for offline.Runtime.Calls("implement") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the stage never called its runtime")
		}
		time.Sleep(time.Millisecond)
	}

	offline.Crash()
	interrupted, err := app.WorkflowRunOf(offline.Service, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.State != "interrupted" {
		t.Fatalf("after the crash the run is %s, want interrupted", interrupted.State)
	}
	resume, err := app.RunResumeOf(offline.Service, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resume.Refusal != "" || !resume.Stopped {
		t.Fatalf("the interrupted run cannot be resumed: %+v", resume)
	}
	if err := offline.Resume(run.ID, app.ResumeRequest{Round: resume.Round}); err != nil {
		t.Fatal(err)
	}
	offline.WaitFor(run.ID, "reviewing")
	if calls := offline.Runtime.Calls("implement"); calls != 2 {
		t.Fatalf("implement was called %d times, want twice: once before the crash, once resumed", calls)
	}
}

// A run waiting at its review gate is still waiting after Inkuna quits and
// starts again, and the approval given then carries it to the end.
func TestARunAtItsGateWaitsThroughARestart(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	run := offline.Start(offline.Plan("Add the feature"))
	offline.WaitFor(run.ID, storage.Reviewing)

	offline.Restart()
	after, err := app.WorkflowRunOf(offline.Service, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != storage.Reviewing {
		t.Fatalf("after a restart the run is %s, want %s", after.State, storage.Reviewing)
	}
	if err := offline.ApproveReview(run.ID, 1); err != nil {
		t.Fatal(err)
	}
	offline.WaitFor(run.ID, "completed")
}

// Two fixtures given the same script record the same run: the same stages
// with the same results, usage, and cost, stamped with the same times to the
// millisecond, so a run's records can be compared from one run of a test to
// the next.
func TestTheSameScriptRecordsTheSameRun(t *testing.T) {
	t.Parallel()
	record := func() string {
		offline := fixture.New(t, fixture.Options{Rules: sequentialRules})
		offline.Runtime.
			On("implement", fakeruntime.Reply{Files: map[string]string{"feature.go": "package feature\n"}, Usage: domain.Usage{InputTokens: 100}, Delay: time.Minute}).
			On("review", fakeruntime.Reply{Usage: domain.Usage{InputTokens: 50}, Delay: 30 * time.Second})
		run := offline.Start(offline.Plan("Add the feature"))
		done := offline.WaitFor(run.ID, "completed")
		usage, err := app.RunUsageOf(context.Background(), offline.Service, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The last commit is git's, dated with the real time.
		done.LastCommit = nil
		return comparable(t, offline, done, usage)
	}
	if first, second := record(), record(); first != second {
		t.Fatalf("the runs differ:\n%s\n%s", first, second)
	}
}

// comparable is the run's record as any run of the test would write it:
// IDs numbered in the order they first appear, times to the millisecond (see
// fakeclock), the fixture's directories as placeholders, and the commits
// steps made, which git dates with the real time, as one placeholder hash.
func comparable(t *testing.T, offline *fixture.Fixture, records ...any) string {
	t.Helper()
	encoded, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	for directory, placeholder := range map[string]string{offline.DataDir: "<data>", filepath.Dir(offline.Repository): "<repository>"} {
		// JSON escapes a Windows path's backslashes.
		escaped, err := json.Marshal(directory)
		if err != nil {
			t.Fatal(err)
		}
		text = strings.ReplaceAll(text, strings.Trim(string(escaped), `"`), placeholder)
	}
	ids := map[string]string{}
	text = regexp.MustCompile(`\b([a-z]+)-([0-9]{19})\b`).ReplaceAllStringFunc(text, func(id string) string {
		if _, seen := ids[id]; !seen {
			ids[id] = fmt.Sprintf("<id %d>", len(ids)+1)
		}
		return ids[id]
	})
	text = regexp.MustCompile(`(T[0-9:]{8})(\.[0-9]+)?Z`).ReplaceAllStringFunc(text, func(stamp string) string {
		parsed, err := time.Parse("T15:04:05.999999999Z", stamp)
		if err != nil {
			t.Fatalf("parse the time %q: %v", stamp, err)
		}
		return parsed.Truncate(time.Millisecond).Format("T15:04:05.000Z")
	})
	return regexp.MustCompile(`\b[0-9a-f]{7,40}\b`).ReplaceAllString(text, "<hash>")
}

// sequentialRules run one stage at a time, so every read of the clock comes
// in the same order.
const sequentialRules = `version: 1
rules:
  - name: sequential
    when:
      kind: [implementation]
    then:
      stages:
        - id: implement
          title: Implement
          kind: agent
          agent: auto
          permission: worktree-write
        - id: review
          title: Review
          kind: agent
          agent: auto
          permission: read-only
          dependsOn: [implement]
        - id: done
          kind: approval
          dependsOn: [review]
`

// With the orchestrator on, planning's calls go to the fake runtime too,
// scripted by name, and planning uses what they answer. A staffing call
// that fails leaves the deterministic fallback to staff the plan.
func TestAnOrchestratedFixtureScriptsPlanningsCalls(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{Orchestrated: true})
	offline.Runtime.
		On("title", fakeruntime.Reply{Output: json.RawMessage(`{"title":"Ship the feature flag"}`), Usage: domain.Usage{InputTokens: 300, OutputTokens: 10}}).
		On("orchestrator", fakeruntime.Reply{Err: errors.New("no staffing today")}).
		On("branching", fakeruntime.Reply{Err: errors.New("no branching today")})
	plan := offline.Plan("Add the feature")
	if plan.Task.Title != "Ship the feature flag" {
		t.Fatalf("the task is titled %q, want the scripted title", plan.Task.Title)
	}
	for _, call := range fakeruntime.PlanningCalls {
		if offline.Runtime.Calls(call) != 1 {
			t.Fatalf("planning made %d %s calls, want one", offline.Runtime.Calls(call), call)
		}
	}
	for _, step := range plan.Workflow.Steps {
		if step.Kind == domain.StepAgent && step.StaffedBy != domain.StaffedByFallback {
			t.Fatalf("step %s was staffed by %s, want the fallback the failed call left", step.ID, step.StaffedBy)
		}
	}
}

// A call a crash stopped is stored at the next start, once, from the events
// its step stored before the crash, as partial and interrupted.
func TestACallACrashStoppedIsStoredOnceAtTheNextStart(t *testing.T) {
	t.Parallel()
	offline := fixture.New(t, fixture.Options{})
	// The fake answers Claude Code's and Codex's calls alike, so the call
	// streams what either would before the crash; each reads only its own.
	claude := `{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-5-5","content":[{"type":"text","text":"working"}],"usage":{"input_tokens":3,"cache_creation_input_tokens":900,"output_tokens":40}}}`
	codex := `{"type":"turn.completed","usage":{"input_tokens":1200,"cached_input_tokens":200,"output_tokens":75,"reasoning_output_tokens":30}}`
	offline.Runtime.On("implement",
		fakeruntime.Reply{Stream: []string{claude, codex}, Block: true},
		fakeruntime.Reply{Files: map[string]string{"feature.go": "package feature\n"}})
	run := offline.Start(offline.Plan("Add the feature"))
	deadline := time.Now().Add(fixture.Wait)
	for {
		view, err := app.WorkflowRunOf(offline.Service, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		streamed := 0
		for _, event := range view.Events {
			if event.Summary == "fake stream" {
				streamed++
			}
		}
		if streamed == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stage never streamed its events")
		}
		time.Sleep(time.Millisecond)
	}

	offline.Crash()
	interrupted := func() []domain.UsageRecord {
		t.Helper()
		usage, err := app.RunUsageOf(context.Background(), offline.Service, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		var calls []domain.UsageRecord
		for _, call := range usage.Calls {
			if call.StepID == "implement" {
				calls = append(calls, call)
			}
		}
		return calls
	}
	calls := interrupted()
	if len(calls) != 1 {
		t.Fatalf("implement's calls after the crash = %+v, want the one it stopped", calls)
	}
	call := calls[0]
	want := domain.Usage{InputTokens: 3, CacheWriteTokens: 900, OutputTokens: 40, Turns: 1}
	if call.Runtime == domain.RuntimeCodex {
		reasoning := 30
		want = domain.Usage{InputTokens: 1000, CacheReadTokens: 200, OutputTokens: 75, ReasoningTokens: &reasoning}
	}
	if call.Outcome != domain.OutcomeInterrupted || call.Confidence != domain.ConfidencePartial || call.CallKey == "" || len(call.Sources) != 1 {
		t.Fatalf("the rebuilt call = %+v", call)
	}
	if got := call.Usage; got.InputTokens != want.InputTokens || got.CacheWriteTokens != want.CacheWriteTokens || got.CacheReadTokens != want.CacheReadTokens ||
		got.OutputTokens != want.OutputTokens || (got.ReasoningTokens == nil) != (want.ReasoningTokens == nil) {
		t.Fatalf("the %s call used %+v, want %+v", call.Runtime, got, want)
	}
	// Priced like any call of its runtime and model.
	if call.Cost.Source == "" || call.FinishedAt.Before(call.StartedAt) {
		t.Fatalf("the rebuilt call's cost %+v, times %v..%v", call.Cost, call.StartedAt, call.FinishedAt)
	}

	// Another start finds nothing left to rebuild.
	offline.Crash()
	if calls := interrupted(); len(calls) != 1 || calls[0].ID != call.ID {
		t.Fatalf("implement's calls after a second start = %+v", calls)
	}
}
