package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
)

func TestThePublicHistoryTypesKeepTheViewsKeys(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ public, internal any }{
		{TaskDeletePreview{}, app.TaskDeletePreview{}}, {RunDeletePreview{}, app.RunDeletePreview{}},
		{WorktreePreview{}, app.WorktreePreview{}}, {BranchPreview{}, app.BranchPreview{}},
		{DeleteOptions{}, app.DeleteOptions{}}, {DeleteReport{}, app.DeleteReport{}}, {TaskDeleteReport{}, app.TaskDeleteReport{}},
		{TableRows{}, storage.TableRows{}}, {WorktreeOutcome{}, app.WorktreeOutcome{}}, {BranchOutcome{}, app.BranchOutcome{}},
		{DroppedLink{}, app.DroppedLink{}}, {StorageUsage{}, app.StorageUsage{}}, {KeptWorktree{}, app.KeptWorktreeView{}},
	} {
		public, internal := jsonKeys(reflect.TypeOf(pair.public)), jsonKeys(reflect.TypeOf(pair.internal))
		if !slices.Equal(public, internal) {
			t.Errorf("%T writes %v, the view's %T wrote %v", pair.public, public, pair.internal, internal)
		}
	}
}

// A finished run's worktree is removed, its deletion previewed, and the
// run deleted, through *Local; an active run is not.
func TestHistoryIsDeletedThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	paused := reviewing(t, offline, local, "Add a flag")
	run := RunID(paused.ID)

	if preview, err := local.PreviewDeleteRun(ctx, run); err != nil || preview.Refused == "" {
		t.Fatalf("previewing the deletion of a run paused for review = %+v %v, want it refused", preview, err)
	}
	if _, err := local.RemoveRunWorktree(ctx, run); err == nil {
		t.Fatal("the worktree of a run still paused for review was removed")
	}
	if err := offline.ApproveReview(paused.ID, 1); err != nil {
		t.Fatal(err)
	}
	waitForState(t, local, run, RunCompleted)

	var err error
	if done, err := local.RemoveRunWorktree(ctx, run); err != nil || done.ID != run || done.State != RunCompleted {
		t.Fatalf("removing the finished run's worktree = %+v %v", done, err)
	}
	if _, err := local.StorageUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if err := local.RemoveKeptWorktree(ctx, "/nowhere/kept"); err == nil {
		t.Fatal("a worktree no delete kept was removed")
	}
	previews := deletable(t, local, TaskID(paused.TaskID))
	if err != nil || len(previews) != 1 || previews[0].Refused != "" || len(previews[0].Runs) != 1 || previews[0].Runs[0].RunID != string(run) {
		t.Fatalf("the task's deletion preview = %+v %v", previews, err)
	}
	// A task's only run is deleted with the task, not on its own.
	if _, err := local.DeleteRun(ctx, run, DeleteOptions{RemoveWorktrees: true}); err == nil {
		t.Fatal("a task's only run was deleted on its own")
	}
	report, err := local.DeleteTasks(ctx, []TaskID{TaskID(paused.TaskID)}, DeleteOptions{RemoveWorktrees: true})
	if err != nil || len(report.Tasks) != 1 || report.Tasks[0].TaskID != paused.TaskID || len(report.Tasks[0].Rows) == 0 {
		t.Fatalf("deleting the task = %+v %v", report, err)
	}
	if _, err := local.Run(ctx, run); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the deleted run = %v, want ErrNotFound", err)
	}
}

// A delete whose request was cancelled deletes nothing.
func TestACancelledDeleteDeletesNothing(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	if err := offline.ApproveReview(paused.ID, 1); err != nil {
		t.Fatal(err)
	}
	waitForState(t, local, RunID(paused.ID), RunCompleted)
	deletable(t, local, TaskID(paused.TaskID))
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := local.DeleteTasks(cancelled, []TaskID{TaskID(paused.TaskID)}, DeleteOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a delete under a cancelled request = %v, want context.Canceled", err)
	}
	if _, err := local.Run(context.Background(), RunID(paused.ID)); err != nil {
		t.Fatalf("the run after a cancelled delete = %v, want it kept", err)
	}
	if _, err := local.StorageUsage(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("storage usage under a cancelled request = %v, want context.Canceled", err)
	}
}

// deletable waits until task can be deleted: a run shows completed a moment
// before it has finished, and a delete waits for that.
func deletable(t *testing.T, local *Local, task TaskID) []TaskDeletePreview {
	t.Helper()
	for deadline := time.Now().Add(fixture.Wait); ; time.Sleep(5 * time.Millisecond) {
		previews, err := local.PreviewDeleteTasks(context.Background(), []TaskID{task})
		if err != nil {
			t.Fatal(err)
		}
		if len(previews) == 1 && previews[0].Refused == "" {
			return previews
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s never became deletable: %+v", task, previews)
		}
	}
}
