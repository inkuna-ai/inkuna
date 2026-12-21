package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// A run takes its project's limits from inkuna.yaml when it starts, stores
// them, and takes them again when it resumes; its view says how long it
// has taken, elapsed and active (ADR-021).
func TestARunTakesItsProjectsLimitsAtStartAndAgainWhenResumed(t *testing.T) {
	t.Parallel()
	repository := branchingRepository(t, roundsBranching)
	runtime := writingRuntime()
	write := runtime.Handle
	failed := false
	runtime.Handle = func(ctx context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		if strings.HasSuffix(request.RunID, "-fix") && !failed {
			failed = true
			return agentruntime.RunResult{}, errors.New("go test ./... failed")
		}
		return write(ctx, request)
	}
	service := workflowTestService(t, repository, runtime)
	calls := 50
	service.config.File.Limits.Run = config.RunLimitsConfig{ActiveTime: "2h", Calls: &calls}
	service.config.File.Repositories = []config.RepositoryConfig{{Name: "project", Path: repository, Limits: &config.LimitsConfig{Run: config.RunLimitsConfig{Cost: "3.50"}}}}
	_, run, err := planAndStart(t, service, WorkflowRequestView{Objective: "Fix the login crash #42", Kind: domain.TaskBugfix})
	if err != nil {
		t.Fatal(err)
	}
	stopped := waitForWorkflowRun(t, service, run.ID, "failed")
	want := RunLimitsView{ActiveTimeMs: (2 * time.Hour).Milliseconds(), Calls: 50, CostMicros: 3_500_000}
	if stopped.Limits == nil || *stopped.Limits != want {
		t.Fatalf("the run's limits = %+v, want the global ones with the project's cost: %+v", stopped.Limits, want)
	}
	if stopped.Time == nil || stopped.Time.ActiveMs > stopped.Time.ElapsedMs {
		t.Fatalf("the run's time = %+v, want an active time within its elapsed time", stopped.Time)
	}
	stored, err := service.store.Execution(context.Background(), run.ID)
	if err != nil || stored.Limits != runLimitsOf(&want) {
		t.Fatalf("stored limits = %+v, %v", stored.Limits, err)
	}
	listed, err := WorkflowRunsOf(service)
	if err != nil || len(listed) != 1 || listed[0].Limits == nil || listed[0].Time == nil {
		t.Fatalf("the run list shows the run's limits and time: %+v, %v", listed, err)
	}

	// inkuna.yaml raises the calls and drops the time limit; the resumed run
	// takes them as they are now.
	// The run's story report reads the configuration after the run ends, so
	// it is changed only once that is done.
	service.runsWG.Wait()
	calls = 80
	service.config.File.Limits.Run.ActiveTime = ""
	if _, err := service.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1}); err != nil {
		t.Fatal(err)
	}
	done := waitForWorkflowRun(t, service, run.ID, "completed")
	if want := (RunLimitsView{Calls: 80, CostMicros: 3_500_000}); done.Limits == nil || *done.Limits != want {
		t.Fatalf("the resumed run's limits = %+v, want %+v", done.Limits, want)
	}
	if done.Time == nil || done.Time.ActiveMs < stopped.Time.ActiveMs {
		t.Fatalf("the resumed run's time = %+v, want at least the %dms active before", done.Time, stopped.Time.ActiveMs)
	}
}

func TestARunWithNoLimitsShowsNone(t *testing.T) {
	t.Parallel()
	service := workflowTestService(t, t.TempDir(), writingRuntime())
	run := startSpec(t, service, workflowTestSpec(t, service))
	done := waitForWorkflowRun(t, service, run.ID, "completed")
	if done.Limits != nil {
		t.Fatalf("a run with nothing configured has no limits, got %+v", done.Limits)
	}
	if done.Time == nil {
		t.Fatal("every run shows its time")
	}
}

// The Settings view does not edit the limits yet, but it sends back the file
// it was given, so a save keeps them at both levels.
func TestASettingsSaveKeepsTheRunLimits(t *testing.T) {
	repository := t.TempDir()
	dataDir, path := writeConfiguration(t, "version: 1\nlimits:\n  run:\n    activeTime: 4h\n    cost: 20.00\nrepositories:\n  - name: web\n    path: "+repository+"\n    limits:\n      run:\n        calls: 30\n")
	service, err := New(dataDir, extension.Product{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Shutdown(service) })
	view, err := service.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(view.File)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SaveConfiguration(string(encoded)); err != nil {
		t.Fatal(err)
	}
	saved, _, err := config.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Limits.Run.ActiveTime != "4h" || saved.Limits.Run.Cost != "20.00" || len(saved.Repositories) != 1 || saved.Repositories[0].Limits == nil ||
		saved.Repositories[0].Limits.Run.Calls == nil || *saved.Repositories[0].Limits.Run.Calls != 30 {
		t.Fatalf("the save kept %+v and repositories %+v", saved.Limits, saved.Repositories)
	}
	if want := (domain.RunLimits{ActiveTime: 4 * time.Hour, Calls: 30, CostMicros: 20_000_000}); service.config.RunLimits(repository) != want {
		t.Fatalf("after the save the project's limits are %+v, want %+v", service.config.RunLimits(repository), want)
	}
}
