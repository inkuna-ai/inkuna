package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
)

// A plan was edited when its approval, a revision, or a run it reruns says
// so, and whether it was is unknown when an approval or a run on the way is
// missing.
func TestPlanHistoryFollowsReruns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	task := domain.TaskSpec{Version: 1, ID: "task", Kind: domain.TaskImplementation, Objective: "Test", Repository: t.TempDir(), Budget: domain.Budget{WallTimeSeconds: 60}}
	if err := store.UpsertProject(ctx, Project{ID: "project", Name: "Project", Repository: task.Repository, DefaultRuntime: domain.RuntimeClaude}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTask(ctx, "project", "approved", task); err != nil {
		t.Fatal(err)
	}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: task.ID, DefaultRuntime: domain.RuntimeClaude, MaxConcurrency: 1, CreatedAt: store.now(), Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent, Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10}}}}
	if err := store.SaveWorkflow(ctx, "approved", workflow); err != nil {
		t.Fatal(err)
	}
	ran := func(run string) {
		t.Helper()
		if err := store.SaveExecution(ctx, Execution{ID: run, WorkflowID: workflow.ID, TaskID: task.ID, ProjectID: "project", State: "cancelled", Title: run, FinishedAt: store.now()}); err != nil {
			t.Fatal(err)
		}
	}
	// used stores an approval of plan that started run, or resumed it.
	used := func(id, plan, run, rerunOf, rerunPlan, base string) {
		t.Helper()
		if err := store.SaveApproval(ctx, approval.Approval{ID: id, WorkflowID: plan, TaskID: "task", RerunOf: rerunOf, RerunPlan: rerunPlan, Plan: domain.WorkflowSpec{ID: plan}, Digest: "digest", BaseDigest: base, Approver: "person"}); err != nil {
			t.Fatal(err)
		}
		if run == "" {
			return
		}
		if rerunOf != run {
			ran(run)
		}
		if err := resolveApproval(ctx, store.db, id, approval.Used, run, store.now()); err != nil {
			t.Fatal(err)
		}
	}
	operated := func(id string, kind operation.Kind, object, refusal string) {
		t.Helper()
		if err := insertOperation(ctx, store.db, id, kind, "hash", object, "task", refusal, store.now()); err != nil {
			t.Fatal(err)
		}
	}
	used("as-made", "plan-1", "as-made", "", "", "digest")
	// One never used, and one refused, edited nothing that ran.
	used("unused", "plan-1", "", "", "", "another")
	operated("refused", operation.KindRevise, "plan-1", `{"code":"invalid"}`)
	operated("planned", operation.KindPlan, "plan-1", "")
	operated("rerun-planned", operation.KindPlan, "rerun-plan", "")
	used("rerun", "plan-1", "rerun", "as-made", "rerun-plan", "digest")

	used("edited", "plan-2", "edited", "", "", "another")
	used("edited-rerun", "plan-2", "edited-rerun", "edited", "", "digest")
	used("edited-again", "plan-2", "edited-again", "edited-rerun", "", "digest")
	// Resumed in place, which names the run itself as the one it reruns.
	used("edited-again-resume", "plan-2", "edited-again", "edited-again", "", "digest")

	operated("revision", operation.KindRevise, "plan-3", "")
	used("revised", "plan-3", "revised", "", "", "digest")
	operated("revised-planned", operation.KindPlan, "revised-plan", "")
	operated("rerun-revision", operation.KindRevise, "revised-plan", "")
	used("rerun-revised", "plan-1", "rerun-revised", "as-made", "revised-plan", "digest")

	// What happens to a plan once a run was started from it is not that
	// run's history, nor that of a run that reruns it.
	operated("later-planned", operation.KindPlan, "later-plan", "")
	used("before-revision", "plan-1", "before-revision", "as-made", "later-plan", "digest")
	operated("late-revision", operation.KindRevise, "later-plan", "")
	used("after-revision", "plan-1", "after-revision", "before-revision", "", "digest")

	// A run resumed under an edited plan after another took its plan: the
	// other has it as it was, even when it was approved only later.
	used("origin", "plan-5", "origin", "", "", "digest")
	used("took-before", "plan-5", "took-before", "origin", "", "digest")
	planning := operation.With(ctx, &operation.Pending{ID: "taken-planned", Kind: operation.KindPlan, Hash: "hash"})
	if err := store.SaveRerunPlan(planning, RerunPlan{ID: "taken", Run: "origin", Task: "task"}); err != nil {
		t.Fatal(err)
	}
	used("origin-resume", "plan-5", "origin", "origin", "", "another")
	used("approved-after", "plan-5", "approved-after", "origin", "taken", "digest")
	used("took-after", "plan-5", "took-after", "origin", "", "digest")

	// Edited in the app as it was resumed in place, which only the resume says.
	used("resumed", "plan-6", "resumed", "", "", "digest")
	if _, err := store.db.ExecContext(ctx, `INSERT INTO resumes(execution_id,round,discarded,created_at,replaced_plan_json,edited_steps) VALUES('resumed',2,0,?,'{}','["implement"]')`, timestamp(store.now())); err != nil {
		t.Fatal(err)
	}
	used("of-resumed", "plan-6", "of-resumed", "resumed", "", "digest")

	ran("before-approvals")
	used("of-unknown", "plan-4", "of-unknown", "before-approvals", "", "digest")
	// An approval to resume a run does not say how it was started.
	ran("only-resumed")
	used("only-resume", "plan-4", "only-resumed", "only-resumed", "", "digest")
	used("of-only-resumed", "plan-4", "of-only-resumed", "only-resumed", "", "digest")

	yes, no := true, false
	check := func(when string, wanted map[string]PlanHistory) {
		t.Helper()
		for run, want := range wanted {
			got, err := store.PlanHistory(ctx, run)
			if err != nil {
				t.Fatal(err)
			}
			if got.Approvals != want.Approvals || (got.Edited == nil) != (want.Edited == nil) || got.Edited != nil && *got.Edited != *want.Edited {
				t.Errorf("%s: %s = %d approvals, edited %v; want %d, %v", when, run, got.Approvals, shown(got.Edited), want.Approvals, shown(want.Edited))
			}
		}
	}
	check("kept", map[string]PlanHistory{
		"as-made":          {Approvals: 1, Edited: &no},
		"rerun":            {Approvals: 1, Edited: &no},
		"edited":           {Approvals: 1, Edited: &yes},
		"edited-rerun":     {Approvals: 1, Edited: &yes},
		"edited-again":     {Approvals: 2, Edited: &yes},
		"revised":          {Approvals: 1, Edited: &yes},
		"rerun-revised":    {Approvals: 1, Edited: &yes},
		"before-revision":  {Approvals: 1, Edited: &no},
		"after-revision":   {Approvals: 1, Edited: &no},
		"origin":           {Approvals: 2, Edited: &yes},
		"took-before":      {Approvals: 1, Edited: &no},
		"approved-after":   {Approvals: 1, Edited: &no},
		"took-after":       {Approvals: 1, Edited: &yes},
		"of-unknown":       {Approvals: 1},
		"before-approvals": {},
		"resumed":          {Approvals: 1, Edited: &yes},
		"of-resumed":       {Approvals: 1, Edited: &yes},
		"only-resumed":     {Approvals: 1},
		"of-only-resumed":  {Approvals: 1},
	})

	// A deleted run takes its resumes and its rerun plans with it. What was
	// done to it after its plan was taken still does not count, and what
	// can no longer be told is unknown, never no.
	for _, run := range []string{"origin", "resumed"} {
		if _, err := store.DeleteRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	check("its first run deleted", map[string]PlanHistory{
		"took-before":    {Approvals: 1},
		"approved-after": {Approvals: 1},
		"took-after":     {Approvals: 1, Edited: &yes},
		"of-resumed":     {Approvals: 1},
		"rerun":          {Approvals: 1, Edited: &no},
	})
}

func shown(value *bool) string {
	switch {
	case value == nil:
		return "unknown"
	case *value:
		return "yes"
	}
	return "no"
}
