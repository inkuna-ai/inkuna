package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// upgradeFixture is a database v0.2.1's own code wrote (testdata/upgrade):
// one run waiting on its review, one approved and completed, one cancelled,
// each with its events, an inbox item, and usage, at migration 035.
const upgradeFixture = "testdata/upgrade/v0.2.1.db"

// copyFile copies the file at from to to.
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	source, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(target, source); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
}

// An engine opened on a data directory v0.2.1 used migrates its database,
// keeping a copy of it as v0.2.1 left it, and reads every kind of record
// v0.2.1 wrote: its runs and their timelines, the review that waits in the
// inbox, the threads, the usage, and a rerun of the run that was cancelled.
func TestAV021DataDirectoryUpgradesAndReads(t *testing.T) {
	t.Setenv("INKUNA_CONFIG_FILE", "")
	dataDir := t.TempDir()
	database := filepath.Join(dataDir, "inkuna.db")
	copyFile(t, upgradeFixture, database)
	before, err := storage.AppliedMigrations(database)
	if err != nil {
		t.Fatal(err)
	}
	if before[len(before)-1] != "035_outbox.sql" {
		t.Fatalf("the v0.2.1 database applied up to %s, want 035_outbox.sql", before[len(before)-1])
	}

	ctx := context.Background()
	local, err := Open(ctx, Options{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close(context.Background()) })

	if applied, err := storage.AppliedMigrations(database); err != nil || applied[len(applied)-1] != storage.LatestMigration() {
		t.Fatalf("the upgraded database applied %v, %v; want every migration", applied, err)
	}
	backups, err := os.ReadDir(storage.BackupDirectory(database))
	if err != nil || len(backups) != 1 {
		t.Fatalf("the backups after upgrading = %v, %v; want one", backups, err)
	}
	kept, err := storage.AppliedMigrations(filepath.Join(storage.BackupDirectory(database), backups[0].Name()))
	if err != nil || !slices.Equal(kept, before) {
		t.Fatalf("the backup applied %v, %v; want v0.2.1's %v", kept, err, before)
	}

	page, err := local.Runs(ctx, RunQuery{})
	if err != nil {
		t.Fatal(err)
	}
	byState := map[RunState]Run{}
	for _, run := range page.Runs {
		byState[run.State] = run
	}
	reviewing, completed, cancelled := byState[RunReviewing], byState[RunCompleted], byState[RunCancelled]
	if len(page.Runs) != 3 || reviewing.ID == "" || completed.ID == "" || cancelled.ID == "" {
		t.Fatalf("the runs = %+v, want one reviewing, one completed, one cancelled", page.Runs)
	}
	for _, run := range page.Runs {
		if run.Title == "" || run.Plan == "" || run.Project == "" || run.LastEvent == "" {
			t.Errorf("run %s reads as %+v", run.ID, run)
		}
		timeline, err := local.Timeline(ctx, run.ID, "", 0)
		if err != nil || len(timeline.Entries) == 0 {
			t.Errorf("run %s's timeline = %d entries, %v; want the events v0.2.1 stored", run.ID, len(timeline.Entries), err)
		}
		view := documentAs[app.WorkflowRunView](t, DocumentRun)(local.RunView(ctx, run.ID))
		if view.ID != string(run.ID) || len(view.Steps) == 0 {
			t.Errorf("run %s's run detail = %+v", run.ID, view)
		}
	}

	decisions, err := local.Decisions(ctx, DecisionQuery{States: []DecisionState{DecisionPending}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 || decisions[0].Run != reviewing.ID || decisions[0].Kind != event.GateReview {
		t.Fatalf("the pending decisions = %+v, want the review run %s waits on", decisions, reviewing.ID)
	}
	if threads := documentAs[[]app.ThreadView](t, DocumentThreads)(local.ThreadsView(ctx)); len(threads) == 0 {
		t.Fatal("the inbox's threads did not survive the upgrade")
	}
	usage := documentAs[app.RunUsageView](t, DocumentRunUsage)(local.RunUsageView(ctx, completed.ID))
	if len(usage.Calls) == 0 {
		t.Fatalf("the completed run's usage = %+v, want the calls v0.2.1 recorded", usage)
	}
	// v0.2.1 stored each estimate as 0.027 cents: 270 millionths of a
	// dollar, and nothing was recorded of how its figures were obtained.
	estimated := int64(0)
	for _, call := range usage.Calls {
		if call.Cost.Source == domain.CostEstimated {
			estimated++
		}
		if call.Confidence != domain.ConfidenceLegacy || call.Sources != nil {
			t.Fatalf("call %s after the upgrade: confidence %q, sources %v", call.CallID, call.Confidence, call.Sources)
		}
		if call.Cost.Source == domain.CostEstimated && (call.Cost.Micros != 270 || call.Cost.EstimatedMicros != 270) {
			t.Fatalf("call %s costs %+v, want 270 µUSD", call.CallID, call.Cost)
		}
	}
	if estimated == 0 || usage.Cost.EstimatedMicros != 270*estimated {
		t.Fatalf("the run's estimate is %d µUSD for %d estimated calls", usage.Cost.EstimatedMicros, estimated)
	}

	// A run from before plans were kept reruns from its workflow's plan.
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "test:upgrade:rerun", From: cancelled.ID})
	if err != nil {
		t.Fatalf("planning a rerun of the cancelled v0.2.1 run: %v", err)
	}
	if plan.From != cancelled.ID || len(plan.Stages) == 0 {
		t.Fatalf("the rerun plan = %+v", plan)
	}
	screen := documentAs[app.RerunView](t, DocumentRerun)(local.RerunView(ctx, cancelled.ID, plan.ID))
	if screen.RunID != string(cancelled.ID) {
		t.Fatalf("the rerun screen = %+v", screen)
	}
}

// When a v0.2.1 database cannot be copied before it is upgraded, Open
// leaves it as it was unless OnBackupFailure, told why, chooses to upgrade
// it anyway.
func TestAnUpgradeThatCannotBeBackedUpWaitsForOnBackupFailure(t *testing.T) {
	t.Setenv("INKUNA_CONFIG_FILE", "")
	dataDir := t.TempDir()
	database := filepath.Join(dataDir, "inkuna.db")
	copyFile(t, upgradeFixture, database)
	// A file where the backups go.
	if err := os.WriteFile(storage.BackupDirectory(database), []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	latest := func() string {
		t.Helper()
		applied, err := storage.AppliedMigrations(database)
		if err != nil {
			t.Fatal(err)
		}
		return applied[len(applied)-1]
	}
	ctx := context.Background()
	if _, err := Open(ctx, Options{DataDir: dataDir}); err == nil || latest() != "035_outbox.sql" {
		t.Fatalf("opening with no one to ask = %v, at %s; want refused, still at 035", err, latest())
	}
	var told error
	local, err := Open(ctx, Options{DataDir: dataDir, OnBackupFailure: func(reason error) bool { told = reason; return true }})
	if err != nil {
		t.Fatalf("opening when the upgrade was chosen: %v", err)
	}
	t.Cleanup(func() { _ = local.Close(context.Background()) })
	if told == nil || latest() != storage.LatestMigration() {
		t.Fatalf("told %v, at %s; want told why, and upgraded", told, latest())
	}
	if page, err := local.Runs(ctx, RunQuery{}); err != nil || len(page.Runs) != 3 {
		t.Fatalf("the runs after upgrading without a backup = %d, %v", len(page.Runs), err)
	}
}
