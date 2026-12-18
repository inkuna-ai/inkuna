package desktop

import (
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Usage and cost read through the lent service, and deletion and disk
// cleanup through *Local.
func TestHistoryAndCostGoThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	run := offline.Start(offline.Plan("Add a flag"))
	storedRun(t, local, run.ID, engine.RunReviewing, 1)

	if usage, err := as[app.RunUsageView](t)(adapter.RunUsage(run.ID)); err != nil || len(usage.Calls) == 0 {
		t.Fatalf("the run's usage = %+v %v", usage, err)
	}
	if cost, err := as[domain.TaskCost](t)(adapter.TaskCost(run.TaskID)); err != nil || cost.TaskID != run.TaskID {
		t.Fatalf("the task's cost = %+v %v", cost, err)
	}
	if _, err := as[domain.PeriodCost](t)(adapter.TaskCosts(offline.ProjectID, "2000-01-01T00:00:00Z", "2100-01-01T00:00:00Z")); err != nil {
		t.Fatalf("the project's costs: %v", err)
	}
	if preview, err := adapter.PreviewDeleteRun(run.ID); err != nil || preview.Refused == "" {
		t.Fatalf("previewing the deletion of a run paused for review = %+v %v, want it refused", preview, err)
	}
	if previews, err := adapter.PreviewDeleteTasks([]string{run.TaskID}); err != nil || len(previews) != 1 || previews[0].Refused == "" {
		t.Fatalf("previewing the task's deletion = %+v %v, want it refused", previews, err)
	}
	if _, err := adapter.DeleteTasks([]string{run.TaskID}, engine.DeleteOptions{}); err == nil {
		t.Fatal("a task with a run paused for review was deleted")
	}
	if _, err := adapter.DeleteRun(run.ID, engine.DeleteOptions{}); err == nil {
		t.Fatal("a run paused for review was deleted")
	}
	if _, err := adapter.RemoveRunWorktree(run.ID); err == nil {
		t.Fatal("the worktree of a run paused for review was removed")
	}
	if _, err := adapter.StorageUsage(); err != nil {
		t.Fatalf("the storage usage: %v", err)
	}
	if err := adapter.RemoveKeptWorktree("/nowhere/kept"); err == nil {
		t.Fatal("a worktree no delete kept was removed")
	}
}
