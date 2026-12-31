package storage

import (
	"context"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/storage/approval"
	"github.com/inkuna-ai/inkuna/internal/storage/operation"
)

// PlanHistory is what people did to the plan a run runs.
type PlanHistory struct {
	// Approvals is how many times a person approved a plan for the run: to
	// start it, and to resume it in place under a rerun plan. It is 0 for a
	// run from before approvals were recorded.
	Approvals int
	// Edited is whether a person edited the plan since planning made it,
	// before the run or in a run it reruns; nil when that is not known: when
	// the approval that started one of them was not recorded, or one it
	// reruns was deleted, with what its resumes said.
	Edited *bool
}

// PlanHistory reads what people did to the plan of a run. A rerun runs the
// plan of the run it reruns, so an edit made for that one is an edit of
// this one's too. The runs are followed through their approvals, which are
// kept while their task is, even once one of its runs is deleted.
//
// Only what came before counts. A rerun plan can be revised after a run was
// started from it, and a run resumed under an edited plan after another run
// took its plan. Neither changes a plan already taken: a revision counts up
// to the approval it was made for, and what was done to a run that is rerun
// up to when its plan was taken (until), which is when the rerun plan was
// made, or the approval when the app made none. The operation that made a
// rerun plan says when: it is kept while the task is, and the rerun plan
// goes with the run it reruns.
func (store *Store) PlanHistory(ctx context.Context, runID string) (PlanHistory, error) {
	var history PlanHistory
	var edited, unknown bool
	err := store.db.QueryRowContext(ctx, `WITH RECURSIVE
chain(id, until) AS (
  SELECT ?1, NULL
  UNION
  SELECT a.rerun_of, CASE a.rerun_plan WHEN '' THEN a.approved_at
    ELSE COALESCE((SELECT o.created_at FROM operations o WHERE o.object=a.rerun_plan AND o.task_id=a.task_id AND o.kind=?4 AND o.refusal_json=''), '') END
  FROM plan_approvals a JOIN chain ON a.run_id=chain.id
  WHERE a.state=?2 AND a.rerun_of NOT IN ('', a.run_id)
),
given AS (
  SELECT a.* FROM plan_approvals a JOIN chain ON a.run_id=chain.id
  WHERE a.state=?2 AND (chain.until IS NULL OR a.resolved_at<=chain.until)
)
SELECT
  (SELECT COUNT(*) FROM given WHERE run_id=?1),
  EXISTS (SELECT 1 FROM given WHERE digest<>base_digest)
    OR EXISTS (SELECT 1 FROM operations o JOIN given ON o.task_id=given.task_id AND o.object=CASE WHEN given.rerun_of='' THEN given.workflow_id ELSE NULLIF(given.rerun_plan,'') END
      WHERE o.kind=?3 AND o.refusal_json='' AND o.created_at<=given.approved_at)
    OR EXISTS (SELECT 1 FROM resumes r JOIN chain ON r.execution_id=chain.id
      WHERE r.edited_steps NOT IN ('','[]') AND (chain.until IS NULL OR r.created_at<=chain.until)),
  EXISTS (SELECT 1 FROM chain WHERE id NOT IN (SELECT run_id FROM given WHERE rerun_of<>run_id) OR id NOT IN (SELECT id FROM executions))`,
		runID, approval.Used, operation.KindRevise, operation.KindPlan).Scan(&history.Approvals, &edited, &unknown)
	if err != nil {
		return PlanHistory{}, fmt.Errorf("read the approvals of the plan of run %s: %w", runID, err)
	}
	if edited || !unknown {
		history.Edited = &edited
	}
	return history, nil
}
