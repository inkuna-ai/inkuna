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
	// before the run or in a run it reruns; nil when that is not known.
	Edited *bool
}

// PlanHistory reads what people did to the plan of a run. A rerun runs the
// plan of the run it reruns, so an edit made for that one is an edit of
// this one's too. The runs are followed through their approvals, which are
// kept while their task is, even once one of its runs is deleted.
func (store *Store) PlanHistory(ctx context.Context, runID string) (PlanHistory, error) {
	var history PlanHistory
	var edited, unknown bool
	err := store.db.QueryRowContext(ctx, `WITH RECURSIVE
chain(id) AS (
  SELECT ?1
  UNION
  SELECT a.rerun_of FROM plan_approvals a JOIN chain ON a.run_id=chain.id WHERE a.state=?2 AND a.rerun_of<>''
),
given AS (SELECT a.* FROM plan_approvals a JOIN chain ON a.run_id=chain.id WHERE a.state=?2)
SELECT
  (SELECT COUNT(*) FROM given WHERE run_id=?1),
  EXISTS (SELECT 1 FROM given WHERE digest<>base_digest)
    OR EXISTS (SELECT 1 FROM operations o JOIN given ON o.object IN (given.workflow_id, NULLIF(given.rerun_plan,'')) WHERE o.kind=?3 AND o.refusal_json='')
    OR EXISTS (SELECT 1 FROM resumes r JOIN chain ON r.execution_id=chain.id WHERE r.edited_steps NOT IN ('','[]')),
  EXISTS (SELECT 1 FROM chain WHERE id NOT IN (SELECT run_id FROM given))`,
		runID, approval.Used, operation.KindRevise).Scan(&history.Approvals, &edited, &unknown)
	if err != nil {
		return PlanHistory{}, fmt.Errorf("read the approvals of the plan of run %s: %w", runID, err)
	}
	if edited || !unknown {
		history.Edited = &edited
	}
	return history, nil
}
