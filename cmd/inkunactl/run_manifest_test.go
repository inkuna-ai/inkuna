package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/worktree"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

func TestRunManifestPrintsOneDocumentAndWritesItsPatch(t *testing.T) {
	data, repository := t.TempDir(), t.TempDir()
	t.Setenv("INKUNA_DATA_DIR", data)
	t.Setenv("INKUNA_CONFIG", filepath.Join(data, "inkuna.yaml"))
	git := func(args ...string) string {
		t.Helper()
		command := exec.Command("git", args...)
		command.Dir = repository
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-q")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	git("config", "commit.gpgsign", "false")
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repository, "file.txt"), []byte("text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "change")
	head := git("rev-parse", "HEAD")
	ctx := context.Background()
	digest, err := worktree.DigestPatch(ctx, repository, base, head)
	if err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(filepath.Join(data, "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	task := domain.TaskSpec{Version: 1, ID: "task-1", Kind: domain.TaskImplementation, Objective: "Test", Repository: repository, Budget: domain.Budget{WallTimeSeconds: 60}}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow-1", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: time.Now(), Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}}}}
	run1 := storage.Execution{ID: "run-1", WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: "project", State: "completed", Title: "Run", BaseCommit: base}
	altered := run1
	altered.ID = "run-2"
	for _, err := range []error{
		store.UpsertProject(ctx, storage.Project{ID: "project", Name: "Project", Repository: repository, DefaultRuntime: domain.RuntimeClaude}),
		store.SaveTask(ctx, "project", "approved", task),
		store.SaveWorkflow(ctx, "approved", workflow),
		store.SaveExecution(ctx, run1),
		store.SaveCommit(ctx, storage.CommitRecord{ExecutionID: "run-1", StepID: "implement", Hash: head, PatchSHA256: digest.SHA256, Tree: digest.Tree}),
		store.SaveExecution(ctx, altered),
		store.SaveCommit(ctx, storage.CommitRecord{ExecutionID: "run-2", StepID: "implement", Hash: head, PatchSHA256: strings.Repeat("0", 64), Tree: digest.Tree}),
		store.Close(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	folder := t.TempDir()
	file := filepath.Join(folder, "run.patch")
	var output bytes.Buffer
	if err := run([]string{"run", "manifest", "--patch", file, "run-1"}, nil, &output); err != nil {
		t.Fatal(err)
	}
	var manifest pkgengine.Manifest
	decoder := json.NewDecoder(&output)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || decoder.More() {
		t.Fatalf("stdout is not one manifest: %v", err)
	}
	if manifest.Run != "run-1" || manifest.Patch == nil || manifest.Patch.Head != head {
		t.Fatalf("manifest = %+v", manifest)
	}
	patch, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(patch); hex.EncodeToString(sum[:]) != *manifest.Patch.SHA256 || !bytes.Contains(patch, []byte("+text")) {
		t.Fatalf("the patch written is not the one the manifest names:\n%s", patch)
	}

	// A patch that cannot be checked fails the command, prints nothing, and
	// leaves the file that was there.
	output.Reset()
	if err := run([]string{"run", "manifest", "--patch", file, "run-2"}, nil, &output); err == nil || !strings.Contains(err.Error(), "the run recorded 0000") || output.Len() != 0 {
		t.Fatalf("a patch with another hash: %v, printed %q", err, output.String())
	}
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(after, patch) {
		t.Fatalf("the file that was there changed: %v", err)
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 {
		t.Fatalf("left beside the patch: %v %v", entries, err)
	}
	// The manifest alone does not need the patch.
	if err := run([]string{"run", "manifest", "run-2"}, nil, &output); err != nil || output.Len() == 0 {
		t.Fatalf("a manifest without its patch: %v", err)
	}

	for _, test := range []struct {
		args []string
		want string
	}{
		{args: []string{"run", "manifest", "missing"}, want: `run "missing" was not found`},
		{args: []string{"run", "manifest"}, want: "usage: inkunactl run manifest"},
		{args: []string{"run", "manifest", "--patch", "", "run-1"}, want: "--patch needs a file"},
		{args: []string{"run", "other"}, want: "inkunactl run manifest"},
	} {
		if err := run(test.args, nil, &output); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%q = %v, want %q", test.args, err, test.want)
		}
	}
}
