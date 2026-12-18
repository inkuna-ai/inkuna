# Upgrade test data

`v0.2.1.db` is a database that v0.2.1's own code wrote, for `TestAV021DataDirectoryUpgradesAndReads` (`pkg/engine/upgrade_test.go`) to migrate and read. It holds three runs (one waiting on its review, one approved and completed, one cancelled) with their events, inbox items, A2A threads, and usage, at migration `035_outbox.sql`. The person acting is `inkuna-test` and the repositories were temporary directories, so it names no one.

It was made by the test below, added to a checkout of the `v0.2.1` tag as `internal/app/zz_upgrade_fixture_test.go`, which uses that version's own test helpers:

```sh
git worktree add --detach ../inkuna-v0.2.1 v0.2.1
# add the test below to ../inkuna-v0.2.1/internal/app/
INKUNA_UPGRADE_FIXTURE="$PWD/pkg/engine/testdata/upgrade/v0.2.1.db" \
  go -C ../inkuna-v0.2.1 test -count=1 -run TestWriteUpgradeFixture ./internal/app/
```

A later release whose upgrade changes what a database holds adds its own database here the same way, from its own tag, and a test that upgrades it.

```go
package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

type fixtureIdentity struct{}

func (fixtureIdentity) Current(context.Context) (extension.Principal, error) {
	return extension.Principal{ID: "inkuna-test", Name: "Inkuna Test"}, nil
}

// Writes the database a v0.2.1 build leaves after three runs: one waiting
// on its review, one approved and completed, one cancelled, each with
// events, an inbox item, and usage. Not part of v0.2.1.
func TestWriteUpgradeFixture(t *testing.T) {
	out := os.Getenv("INKUNA_UPGRADE_FIXTURE")
	if out == "" {
		t.Skip("set INKUNA_UPGRADE_FIXTURE to the database file to write")
	}
	// pausedRun's own setup, with a neutral person acting, so the database
	// names no one's OS user.
	repository := branchingRepository(t, roundsBranching)
	if err := os.WriteFile(filepath.Join(repository, ".inkuna", "rules.yaml"), []byte(gatedRules), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runGit(repository, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(repository, "commit", "-q", "-m", "Gated rules"); err != nil {
		t.Fatal(err)
	}
	runtime := writingRuntime()
	service := workflowTestService(t, repository, runtime)
	service.extensions = &extensionRegistry{identity: fixtureIdentity{}, identityFrom: "upgrade-fixture"}
	_, reviewing, err := planAndStart(t, service, WorkflowRequestView{Objective: "Tidy the readme", Kind: domain.TaskImplementation})
	if err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, reviewing.ID, storage.Reviewing)
	if err := service.settle(reviewing.ID); err != nil {
		t.Fatal(err)
	}
	runtime.mu.Lock()
	handle := runtime.handle
	runtime.handle = func(ctx context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		result, err := handle(ctx, request)
		result.Usage = domain.Usage{InputTokens: 1200, OutputTokens: 300, Turns: 2}
		return result, err
	}
	runtime.mu.Unlock()

	_, approved, err := planAndStart(t, service, WorkflowRequestView{Objective: "Look around the repository", Kind: domain.TaskResearch})
	if err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, approved.ID, storage.Reviewing)
	if err := service.settle(approved.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ApproveReview(approved.ID); err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, approved.ID, "completed")

	_, cancelled, err := planAndStart(t, service, WorkflowRequestView{Objective: "Draft the guide", Kind: domain.TaskDocumentation})
	if err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, cancelled.ID, storage.Reviewing)
	if err := service.settle(cancelled.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CancelWorkflowRun(cancelled.ID); err != nil {
		t.Fatal(err)
	}
	waitForWorkflowRun(t, service, cancelled.ID, "cancelled")
	if err := service.settle(cancelled.ID); err != nil {
		t.Fatal(err)
	}

	_ = os.Remove(out)
	if _, err := service.store.DB().Exec(`VACUUM INTO ?`, out); err != nil {
		t.Fatal(err)
	}
	t.Logf("reviewing %s, completed %s, cancelled %s", reviewing.ID, approved.ID, cancelled.ID)
}
```
