package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/diff"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// jsonKeys are the JSON keys a struct type writes, its embedded structs'
// included.
func jsonKeys(typ reflect.Type) []string {
	var keys []string
	for field := range typ.Fields() {
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" {
			keys = append(keys, jsonKeys(field.Type)...)
			continue
		}
		if name == "-" || !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		keys = append(keys, name)
	}
	slices.Sort(keys)
	return keys
}

// The public types write every key the service's views wrote, so the
// desktop's view reads them as it read the service's.
func TestThePublicChangeTypesKeepTheViewsKeys(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ public, internal any }{
		{DiffScope{}, diff.Scope{}}, {Diff{}, diff.Change{}}, {DiffFile{}, diff.File{}}, {FilePatch{}, diff.FilePatch{}},
		{Hunk{}, diff.Hunk{}}, {DiffLine{}, diff.Line{}}, {Span{}, diff.Span{}}, {FileExcerpt{}, diff.FileExcerpt{}},
		{Commit{}, app.BranchCommit{}}, {ViewedFile{}, storage.ViewedFile{}},
		{Check{}, app.CheckView{}}, {CheckLog{}, app.CheckLogView{}},
		{Comments{}, app.CommentsView{}}, {CommentThread{}, app.CommentThreadView{}}, {Comment{}, storage.Comment{}},
		{ReviewTarget{}, app.ReviewTarget{}}, {CommentDraft{}, app.CommentDraft{}},
	} {
		public, internal := jsonKeys(reflect.TypeOf(pair.public)), jsonKeys(reflect.TypeOf(pair.internal))
		if !slices.Equal(public, internal) {
			t.Errorf("%T writes %v, the view's %T wrote %v", pair.public, public, pair.internal, internal)
		}
	}
}

// A run's changes, commits, checks, comments, and viewed files read and
// write through *Local.
func TestTheChangesViewReadsAndWritesThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Acted: true, Files: map[string]string{"flag.go": "package main\n\nvar flag = true\n"}})
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()
	run := RunID(paused.ID)

	changes, err := local.RunChanges(ctx, run, DiffScope{Kind: DiffBranch})
	if err != nil {
		t.Fatal(err)
	}
	if changes.To == "" {
		t.Fatalf("the run's changes = %+v, want the commits compared", changes)
	}
	if !slices.ContainsFunc(changes.Files, func(file DiffFile) bool { return file.Path == "flag.go" && file.Status == FileAdded }) {
		t.Fatalf("the run's changes = %+v, want flag.go added", changes.Files)
	}
	commits, err := local.RunCommits(ctx, run)
	if err != nil || len(commits) == 0 {
		t.Fatalf("the run's commits = %+v %v, want the step's", commits, err)
	}
	if _, err := local.RunChecks(ctx, run); err != nil {
		t.Fatal(err)
	}
	{
		file := changes.Files[0]
		scope := DiffScope{Kind: DiffRange, From: changes.From, To: changes.To}
		patch, err := local.FilePatch(ctx, run, scope, file.Path, false)
		if err != nil || patch.File.Path != file.Path {
			t.Fatalf("the patch of %s = %+v %v", file.Path, patch.File, err)
		}
		if err := local.SetFileViewed(ctx, run, file.Path, file.Blob, true); err != nil {
			t.Fatal(err)
		}
		viewed, err := local.RunViewed(ctx, run)
		if err != nil || !slices.Contains(viewed, ViewedFile{Path: file.Path, Blob: file.Blob}) {
			t.Fatalf("viewed = %+v %v, want %s", viewed, err, file.Path)
		}
	}

	comments, err := local.RunComments(ctx, run, "")
	if err != nil {
		t.Fatal(err)
	}
	if comments.Refusal != "" || len(comments.Targets) == 0 {
		t.Fatalf("comments = %+v, want them open with targets", comments)
	}
	line := 0
	scope := DiffScope{Kind: DiffRange, From: changes.From, To: changes.To}
	patch, err := local.FilePatch(ctx, run, scope, changes.Files[0].Path, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, hunk := range patch.Hunks {
		for _, diffLine := range hunk.Lines {
			if diffLine.Kind == LineAdded {
				line = diffLine.New
				break
			}
		}
		if line > 0 {
			break
		}
	}
	if line == 0 {
		t.Fatalf("the patch of %s has no added line: %+v", changes.Files[0].Path, patch.Hunks)
	}
	draft := CommentDraft{Path: changes.Files[0].Path, Side: "new", Line: line, EndLine: line, Commit: changes.To, Body: "Name it better.", Target: comments.Targets[0].ID}
	if err := local.SaveComment(ctx, run, draft); err != nil {
		t.Fatal(err)
	}
	saved, err := local.RunComments(ctx, run, "")
	if err != nil || len(saved.Threads) != 1 || len(saved.Threads[0].Comments) != 1 || saved.Threads[0].Comments[0].Body != "Name it better." {
		t.Fatalf("comments after a draft = %+v %v", saved.Threads, err)
	}
	thread := saved.Threads[0]
	if err := local.DeleteComment(ctx, run, thread.Comments[0].ID); err != nil {
		t.Fatal(err)
	}
	if after, err := local.RunComments(ctx, run, ""); err != nil || len(after.Threads) != 0 {
		t.Fatalf("comments after the draft was deleted = %+v %v", after.Threads, err)
	}
}

// A request whose context ended changes nothing and stops its reads.
func TestACancelledRequestChangesNothing(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	offline.Runtime.On("implement", fakeruntime.Reply{Acted: true, Files: map[string]string{"flag.go": "package main\n"}})
	paused := reviewing(t, offline, local, "Add a flag")
	run := RunID(paused.ID)
	changes, err := local.RunChanges(context.Background(), run, DiffScope{Kind: DiffBranch})
	if err != nil || len(changes.Files) != 1 {
		t.Fatalf("the run's changes = %+v %v", changes, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	file := changes.Files[0]
	if err := local.SetFileViewed(cancelled, run, file.Path, file.Blob, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("marking a file viewed under a cancelled request = %v, want context.Canceled", err)
	}
	if viewed, err := local.RunViewed(context.Background(), run); err != nil || len(viewed) != 0 {
		t.Fatalf("viewed after a cancelled mark = %+v %v, want none", viewed, err)
	}
	if _, err := local.RunChanges(cancelled, run, DiffScope{Kind: DiffBranch}); !errors.Is(err, context.Canceled) {
		t.Fatalf("reading changes under a cancelled request = %v, want context.Canceled", err)
	}
	if err := local.SaveComment(cancelled, run, CommentDraft{Path: file.Path, Side: "new", Line: 1, EndLine: 1, Commit: changes.To, Body: "x", Target: "implement"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("saving a comment under a cancelled request = %v, want context.Canceled", err)
	}
}
