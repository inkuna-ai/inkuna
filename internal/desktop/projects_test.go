package desktop

import (
	"testing"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Projects and branches answer through *Local, and the tracker reads
// through the lent service.
func TestProjectsAndTrackersGoThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	if branches, err := adapter.ProjectBranches(offline.ProjectID); err != nil || len(branches.Sync.Branches) == 0 {
		t.Fatalf("the project's branches = %+v %v", branches, err)
	}
	if sync, err := adapter.ProjectSync(offline.ProjectID, false); err != nil || sync.ProjectID != offline.ProjectID {
		t.Fatalf("the project's sync = %+v %v", sync, err)
	}
	if _, err := adapter.FetchProject(offline.ProjectID); err != nil {
		t.Fatalf("fetching a project with no origin: %v", err)
	}
	if _, err := adapter.UpdateBranch(offline.ProjectID, "no-such-branch"); err == nil {
		t.Fatal("a branch that does not exist was updated")
	}
	if _, err := adapter.DeleteBranch(offline.ProjectID, "no-such-branch", "0000000000000000000000000000000000000000"); err == nil {
		t.Fatal("a branch that does not exist was deleted")
	}
	if _, err := adapter.ShareSettings(offline.ProjectID, "push", "not-the-digest"); err == nil {
		t.Fatal("settings were shared under a digest the person never saw")
	}
	if _, err := adapter.CheckPullRequests(false); err != nil {
		t.Fatalf("checking pull requests: %v", err)
	}
	if candidate, err := adapter.InspectRepository(offline.Repository); err != nil || candidate.Refused == "" {
		t.Fatalf("inspecting a connected repository = %+v %v, want it refused", candidate, err)
	}
	if _, err := adapter.AddProject("Again", offline.Repository, "codex"); err == nil {
		t.Fatal("a repository was connected twice")
	}
	if preview, err := adapter.PreviewRemoveProject(offline.ProjectID); err != nil || preview.ProjectID != offline.ProjectID {
		t.Fatalf("previewing the project's removal = %+v %v", preview, err)
	}
	if _, err := adapter.RemoveProject("project-never", false); err == nil {
		t.Fatal("a project that does not exist was removed")
	}

	run := offline.Start(offline.Plan("Add a flag"))
	storedRun(t, local, run.ID, engine.RunReviewing, 1)
	if _, err := adapter.ImportLinearIssue("MAD-1"); err == nil {
		t.Fatal("a Linear issue was read without Linear set up")
	}
	if _, err := adapter.MarkStoryDone(run.ID); err == nil {
		t.Fatal("a run with no story was marked done")
	}
	if _, err := adapter.RetryTrackerChange(run.ID, "change-never"); err == nil {
		t.Fatal("a tracker change that does not exist was retried")
	}
}
