package desktop

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// The Changes view's bindings answer through *Local, and where a new
// comment goes through the lent service.
func TestTheChangesViewGoesThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, local := attached(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Acted: true, Files: map[string]string{"flag.go": "package main\n\nvar flag = true\n"}})
	run := offline.Start(offline.Plan("Add a flag"))
	storedRun(t, local, run.ID, engine.RunReviewing, 1)

	changes, err := adapter.RunChanges(run.ID, engine.DiffScope{Kind: engine.DiffBranch})
	if err != nil || len(changes.Files) != 1 || changes.Files[0].Path != "flag.go" {
		t.Fatalf("the run's changes = %+v %v, want flag.go", changes, err)
	}
	file := changes.Files[0]
	scope := engine.DiffScope{Kind: engine.DiffRange, From: changes.From, To: changes.To}
	if patch, err := adapter.RunFilePatch(run.ID, scope, file.Path, false); err != nil || len(patch.Hunks) == 0 {
		t.Fatalf("the patch = %+v %v", patch, err)
	}
	// An added file's patch has every line, so there is nothing to expand.
	if _, err := adapter.RunFileExcerpt(run.ID, scope, file.Path, 1, 1, 2); err == nil || !strings.Contains(err.Error(), "already has every line") {
		t.Fatalf("an excerpt of an added file = %v, want refused", err)
	}
	if commits, err := adapter.RunCommits(run.ID); err != nil || len(commits) == 0 {
		t.Fatalf("the commits = %+v %v", commits, err)
	}
	if err := adapter.SetFileViewed(run.ID, file.Path, file.Blob, true); err != nil {
		t.Fatal(err)
	}
	if viewed, err := adapter.RunViewed(run.ID); err != nil || !slices.Contains(viewed, engine.ViewedFile{Path: file.Path, Blob: file.Blob}) {
		t.Fatalf("viewed = %+v %v", viewed, err)
	}
	if _, err := adapter.RunChecks(run.ID); err != nil {
		t.Fatalf("the checks: %v", err)
	}
	if _, err := adapter.CheckLog("check-never", 0); err == nil {
		t.Fatal("the log of a check that does not exist was read")
	}
	comments, err := adapter.RunComments(run.ID, "")
	if err != nil || len(comments.Targets) == 0 {
		t.Fatalf("comments = %+v %v", comments, err)
	}
	if target, err := adapter.CommentTarget(run.ID, file.Path, "new", 3); err != nil || target == "" {
		t.Fatalf("the target of a new comment = %q %v", target, err)
	}
	draft := engine.CommentDraft{Path: file.Path, Side: "new", Line: 3, EndLine: 3, Commit: changes.To, Body: "Name it better.", Target: comments.Targets[0].ID}
	if err := adapter.SaveComment(run.ID, draft); err != nil {
		t.Fatal(err)
	}
	saved, err := adapter.RunComments(run.ID, "")
	if err != nil || len(saved.Threads) != 1 {
		t.Fatalf("comments after a draft = %+v %v", saved.Threads, err)
	}
	if err := adapter.ResolveThread(run.ID, "thread-never", true); err == nil {
		t.Fatal("a thread that does not exist was resolved")
	}
	if err := adapter.DeleteComment(run.ID, saved.Threads[0].Comments[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestTheChangesViewWaitsForTheEngine(t *testing.T) {
	t.Parallel()
	adapter := New(nil, nil, engine.Capabilities{})
	if _, err := adapter.RunChanges("run", engine.DiffScope{Kind: engine.DiffBranch}); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("changes before the engine opened = %v, want ErrNotStarted", err)
	}
}
