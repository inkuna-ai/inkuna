package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/worktree"
)

func TestThePublicProjectTypesKeepTheViewsKeys(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ public, internal any }{
		{Project{}, app.ProjectView{}}, {RepositoryCandidate{}, app.RepositoryCandidate{}},
		{ProjectRemovalPreview{}, app.ProjectRemovalPreview{}}, {ProjectRemoval{}, app.ProjectRemoval{}},
		{Branches{}, app.BranchSyncView{}}, {SyncStatus{}, worktree.SyncStatus{}}, {BranchStatus{}, worktree.BranchSync{}},
		{SettingsStatus{}, worktree.SettingsStatus{}}, {SettingsChange{}, worktree.SettingsChange{}},
		{BranchUpdate{}, worktree.BranchUpdate{}}, {BranchDeletion{}, worktree.BranchDeletion{}}, {SettingsShare{}, app.SettingsShare{}},
		{ProjectSync{}, app.ProjectSyncView{}}, {SyncSummary{}, worktree.SyncSummary{}}, {PullRequestCheck{}, app.PullRequestCheck{}},
	} {
		public, internal := jsonKeys(reflect.TypeOf(pair.public)), jsonKeys(reflect.TypeOf(pair.internal))
		if !slices.Equal(public, internal) {
			t.Errorf("%T writes %v, the view's %T wrote %v", pair.public, public, pair.internal, internal)
		}
	}
}

// A repository is inspected, connected, read, and removed through *Local,
// and a cancelled request connects nothing.
func TestProjectsAndBranchesGoThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	project := ProjectID(offline.ProjectID)

	branches, err := local.ProjectBranches(ctx, project)
	if err != nil || branches.ProjectID != offline.ProjectID || len(branches.Sync.Branches) == 0 {
		t.Fatalf("the project's branches = %+v %v", branches, err)
	}
	if sync, err := local.ProjectSync(ctx, project, false); err != nil || sync.ProjectID != offline.ProjectID || sync.Summary.Branches == 0 {
		t.Fatalf("the project's sync = %+v %v", sync, err)
	}
	if _, err := local.UpdateBranch(ctx, project, "no-such-branch"); err == nil {
		t.Fatal("a branch that does not exist was updated")
	}
	if _, err := local.DeleteBranch(ctx, project, "no-such-branch", "0000000000000000000000000000000000000000"); err == nil {
		t.Fatal("a branch that does not exist was deleted")
	}
	if _, err := local.ShareSettings(ctx, project, "push", "not-the-digest"); err == nil {
		t.Fatal("settings were shared under a digest the person never saw")
	}
	if _, err := local.CheckPullRequests(ctx, false); err != nil {
		t.Fatalf("checking pull requests: %v", err)
	}

	repository := t.TempDir()
	initGitRepo(t, repository)
	candidate, err := local.InspectRepository(ctx, repository)
	if err != nil || candidate.Refused != "" || candidate.Path == "" {
		t.Fatalf("the candidate = %+v %v, want it connectable", candidate, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	// Its git commands do not run, so it connects nothing.
	if _, err := local.AddProject(cancelled, "Other", candidate.Path, "codex"); err == nil {
		t.Fatal("a repository was connected under a cancelled request")
	}
	if still, err := local.InspectRepository(ctx, repository); err != nil || still.Refused != "" || still.Restores != "" {
		t.Fatalf("the repository after a cancelled connect = %+v %v, want it still unconnected", still, err)
	}
	// The fixture's machine has no CLI, so there is none to choose.
	choice, err := local.ChooseRuntime(ctx)
	if err != nil || choice.Runtime != "" || !strings.Contains(choice.Help, "No provider CLI is installed") {
		t.Fatalf("the runtime chosen with no CLI installed = %+v %v", choice, err)
	}
	if _, err := local.AddProject(ctx, "Other", candidate.Path, ""); err == nil || !strings.Contains(err.Error(), choice.Help) {
		t.Fatalf("connecting without a runtime = %v, want refused with how to sign in", err)
	}
	added, err := local.AddProject(ctx, "Other", candidate.Path, "codex")
	if err != nil || added.ID == "" || added.Name != "Other" {
		t.Fatalf("the project added = %+v %v", added, err)
	}
	preview, err := local.PreviewRemoveProject(ctx, ProjectID(added.ID))
	if err != nil || preview.Refused != "" || preview.Tasks != 0 {
		t.Fatalf("previewing its removal = %+v %v", preview, err)
	}
	removal, err := local.RemoveProject(ctx, ProjectID(added.ID), false)
	if err != nil || removal.Project.ID != added.ID || removal.Project.RemovedAt == "" {
		t.Fatalf("removing it = %+v %v", removal, err)
	}
	if again, err := local.InspectRepository(ctx, repository); err != nil || again.Restores == "" {
		t.Fatalf("inspecting a removed project's repository = %+v %v, want it to restore", again, err)
	}
}

// A settings edit in the checkout is shared by pushing it to origin's base,
// once the person confirms it by digest.
func TestSettingsAreSharedThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	project := ProjectID(offline.ProjectID)
	origin := filepath.Join(t.TempDir(), "origin.git")
	git := func(dir string, args ...string) {
		t.Helper()
		command := exec.Command("git", args...)
		command.Dir = dir
		command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=false")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	// The share commits in the repository as whoever its config names; a
	// CI runner has no global identity.
	git(offline.Repository, "config", "user.name", "Test")
	git(offline.Repository, "config", "user.email", "test@example.com")
	git(offline.Repository, "init", "--bare", "-b", "main", origin)
	git(offline.Repository, "remote", "add", "origin", origin)
	git(offline.Repository, "push", "-q", "origin", "main")
	if err := os.MkdirAll(filepath.Join(offline.Repository, ".inkuna", "skills", "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(offline.Repository, ".inkuna", "skills", "notes", "SKILL.md"), []byte("---\nname: notes\ndescription: Notes.\n---\n\nTake notes.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	branches, err := local.FetchProject(ctx, project)
	if err != nil || branches.Settings == nil || !branches.Settings.Shareable || branches.Settings.Digest == "" {
		t.Fatalf("the settings to share = %+v %v", branches.Settings, err)
	}
	if _, err := local.ShareSettings(ctx, project, "push", "not-the-digest"); err == nil {
		t.Fatal("settings were shared under a digest the person never saw")
	}
	shared, err := local.ShareSettings(ctx, project, "push", branches.Settings.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if shared.Shared == nil || shared.Shared.Mode != "push" || shared.Shared.Commit == "" || !slices.Contains(shared.Shared.Files, ".inkuna/skills/notes/SKILL.md") {
		t.Fatalf("the share = %+v", shared.Shared)
	}
}
