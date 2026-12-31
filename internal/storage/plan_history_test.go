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
// so, and whether it was is unknown when an approval on the way is missing.
func TestPlanHistoryFollowsReruns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// used stores an approval of plan that started run.
	used := func(id, plan, run, rerunOf, rerunPlan, base string) {
		t.Helper()
		if err := store.SaveApproval(ctx, approval.Approval{ID: id, WorkflowID: plan, TaskID: "task", RerunOf: rerunOf, RerunPlan: rerunPlan, Plan: domain.WorkflowSpec{ID: plan}, Digest: "digest", BaseDigest: base, Approver: "person"}); err != nil {
			t.Fatal(err)
		}
		if run == "" {
			return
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
	used("rerun", "plan-1", "rerun", "as-made", "rerun-plan", "digest")

	used("edited", "plan-2", "edited", "", "", "another")
	used("edited-rerun", "plan-2", "edited-rerun", "edited", "", "digest")
	used("edited-again", "plan-2", "edited-again", "edited-rerun", "", "digest")
	// Resumed in place, which names the run itself as the one it reruns.
	used("edited-again-resume", "plan-2", "edited-again", "edited-again", "", "digest")

	operated("revision", operation.KindRevise, "plan-3", "")
	used("revised", "plan-3", "revised", "", "", "digest")
	operated("rerun-revision", operation.KindRevise, "revised-plan", "")
	used("rerun-revised", "plan-1", "rerun-revised", "as-made", "revised-plan", "digest")

	// What happens to a plan once a run was started from it is not that
	// run's history, nor that of a run that reruns it.
	used("before-revision", "plan-1", "before-revision", "as-made", "later-plan", "digest")
	operated("late-revision", operation.KindRevise, "later-plan", "")
	used("after-revision", "plan-1", "after-revision", "before-revision", "", "digest")

	// A run resumed under an edited plan after another took its plan: the
	// other has it as it was, even when it was approved only later.
	used("origin", "plan-5", "origin", "", "", "digest")
	used("took-before", "plan-5", "took-before", "origin", "", "digest")
	if err := store.SaveRerunPlan(ctx, RerunPlan{ID: "taken", Run: "origin", Task: "task"}); err != nil {
		t.Fatal(err)
	}
	used("origin-resume", "plan-5", "origin", "origin", "", "another")
	used("approved-after", "plan-5", "approved-after", "origin", "taken", "digest")
	used("took-after", "plan-5", "took-after", "origin", "", "digest")

	used("of-unknown", "plan-4", "of-unknown", "before-approvals", "", "digest")

	yes, no := true, false
	for run, want := range map[string]PlanHistory{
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
	} {
		got, err := store.PlanHistory(ctx, run)
		if err != nil {
			t.Fatal(err)
		}
		if got.Approvals != want.Approvals || (got.Edited == nil) != (want.Edited == nil) || got.Edited != nil && *got.Edited != *want.Edited {
			t.Errorf("%s = %d approvals, edited %v; want %d, %v", run, got.Approvals, shown(got.Edited), want.Approvals, shown(want.Edited))
		}
	}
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
