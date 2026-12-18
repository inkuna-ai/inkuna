package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// fileOf is the configuration document's file, as the settings form edits
// it, with change made to it.
func fileOf(t *testing.T, document Document, change func(file map[string]any)) []byte {
	t.Helper()
	var view struct {
		File map[string]any `json:"file"`
	}
	if err := json.Unmarshal(document.Body, &view); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(view.File)
	}
	data, err := json.Marshal(view.File)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// inkuna.yaml is read, checked, and saved as the configuration document,
// which says a secret is set and never what it is; a change under a request
// that has ended saves nothing.
func TestTheConfigurationIsADocumentOnLocal(t *testing.T) {
	t.Parallel()
	_, local := offlineEngine(t)
	ctx := context.Background()
	const value = "sk-ant-never-shown-0123456789"
	if err := local.SaveSecret(ctx, "ANTHROPIC_API_KEY", value); err != nil {
		t.Fatal(err)
	}
	document, err := local.ConfigurationView(ctx)
	view := documentAs[app.ConfigurationView](t, DocumentConfiguration)(document, err)
	if strings.Contains(string(document.Body), value) {
		t.Fatal("the configuration document carries a secret's value")
	}
	if index := slices.IndexFunc(view.Secrets, func(status secrets.Status) bool { return status.Name == "ANTHROPIC_API_KEY" }); index < 0 || !view.Secrets[index].Available {
		t.Fatalf("the configuration document's secrets = %+v, want ANTHROPIC_API_KEY set", view.Secrets)
	}

	late := fileOf(t, document, func(file map[string]any) { file["timeouts"].(map[string]any)["worker"] = "soon" })
	problems, err := local.ValidateConfiguration(ctx, late)
	if err != nil || len(problems) != 1 || problems[0].Field != "timeouts.worker" || problems[0].Message == "" {
		t.Fatalf("validating a worker timeout of soon = %+v, %v", problems, err)
	}
	if _, err := local.SaveConfiguration(ctx, late); err == nil {
		t.Fatal("a configuration with a problem was saved")
	}
	if _, err := local.ValidateConfiguration(ctx, []byte(`{"surprise":true}`)); err == nil {
		t.Fatal("a configuration with an unknown key was checked as if it were inkuna.yaml")
	}

	longer := fileOf(t, document, func(file map[string]any) { file["timeouts"].(map[string]any)["worker"] = "45m" })
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := local.SaveConfiguration(ended, longer); !errors.Is(err, context.Canceled) {
		t.Fatalf("saving under an ended request = %v, want context.Canceled", err)
	}
	if again := documentAs[app.ConfigurationView](t, DocumentConfiguration)(local.ConfigurationView(ctx)); again.File.Timeouts.Worker == "45m" {
		t.Fatal("a configuration was saved under an ended request")
	}
	if saved := documentAs[app.ConfigurationView](t, DocumentConfiguration)(local.SaveConfiguration(ctx, longer)); saved.File.Timeouts.Worker != "45m" {
		t.Fatalf("the saved configuration's worker timeout = %q, want 45m", saved.File.Timeouts.Worker)
	}
}

// A runtime's entry is saved to and removed from inkuna.yaml through *Local,
// each answering with the runtimes as they are next.
func TestRuntimesAreADocumentOnLocal(t *testing.T) {
	t.Parallel()
	_, local := offlineEngine(t)
	ctx := context.Background()
	runtimes := documentAs[[]app.RuntimeView](t, DocumentRuntimes)(local.RuntimesView(ctx))
	if !slices.ContainsFunc(runtimes, func(view app.RuntimeView) bool { return view.Name == "claude" }) {
		t.Fatalf("the runtimes = %+v, want the built-in claude", runtimes)
	}
	entry := []byte(`{"preset":"claude","binary":"claude-house"}`)
	saved := documentAs[[]app.RuntimeView](t, DocumentRuntimes)(local.SaveRuntime(ctx, "house", entry))
	if !slices.ContainsFunc(saved, func(view app.RuntimeView) bool { return view.Name == "house" }) {
		t.Fatalf("the runtimes after saving house = %+v", saved)
	}
	deleted := documentAs[[]app.RuntimeView](t, DocumentRuntimes)(local.DeleteRuntime(ctx, "house"))
	if slices.ContainsFunc(deleted, func(view app.RuntimeView) bool { return view.Name == "house" }) {
		t.Fatalf("the runtimes after deleting house = %+v", deleted)
	}
	if _, err := local.SaveRuntime(ctx, "bad name!", []byte(`{}`)); err == nil {
		t.Fatal("a runtime with an invalid name was saved")
	}
}

// A run's usage, its task's cost, and a period's cost are documents; where
// a new comment goes is the stage's name; and the tracker writes say why
// they cannot be made for a run with no tracker.
func TestCostAndTheTrackerWritesGoThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Usage: domain.Usage{InputTokens: 1200, OutputTokens: 300, Turns: 2}, Acted: true})
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()
	run := RunID(paused.ID)

	if usage := documentAs[app.RunUsageView](t, DocumentRunUsage)(local.RunUsageView(ctx, run)); len(usage.Calls) == 0 {
		t.Fatalf("the run's usage = %+v, want its calls", usage)
	}
	if cost := documentAs[domain.TaskCost](t, DocumentTaskCost)(local.TaskCostView(ctx, TaskID(paused.TaskID))); cost.TaskID != paused.TaskID {
		t.Fatalf("the task's cost = %+v", cost)
	}
	period := documentAs[domain.PeriodCost](t, DocumentPeriodCost)(local.PeriodCostView(ctx, ProjectID(offline.ProjectID), "2000-01-01T00:00:00Z", "2100-01-01T00:00:00Z"))
	if len(period.Tasks) == 0 {
		t.Fatalf("the period's cost = %+v, want the run's task", period)
	}
	if _, err := local.PeriodCostView(ctx, "", "2100-01-01T00:00:00Z", "2000-01-01T00:00:00Z"); err == nil {
		t.Fatal("a period that ends before it starts was read")
	}
	if stage, err := local.CommentTarget(ctx, run, "missing.go", domain.SideNew, 1); err != nil || stage == "" {
		t.Fatalf("the target of a comment = %q, %v", stage, err)
	}

	if _, err := local.ImportLinearIssue(ctx, "MAD-1"); err == nil {
		t.Fatal("a Linear issue was imported with no Linear key")
	}
	if _, err := local.MarkStoryDone(ctx, run); err == nil {
		t.Fatal("a run with no story had its story marked done")
	}
	if _, err := local.RetryTrackerChange(ctx, run, "change-never"); err == nil {
		t.Fatal("a tracker change that never was was tried again")
	}
}
