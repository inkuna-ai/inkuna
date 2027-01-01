package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// Planning is what planning decided about a plan that its workflow does not
// hold, kept with the plan for its approval screen.
type Planning struct {
	// Decision is the orchestrator's staffing decision, as it wrote it; empty
	// when the orchestrator was not asked. The store keeps it as JSON, so it
	// does not depend on the orchestrator's types.
	Decision json.RawMessage `json:"decision,omitempty"`
	// Events are what planning emitted, as the plan screen shows them.
	Events []domain.RunEvent `json:"events,omitempty"`
	// StaffingReused is when the decision this plan reused was made, in RFC
	// 3339; empty when none was reused.
	StaffingReused string `json:"staffingReused,omitempty"`
	// StartedAt is when the plan was asked for, and FinishedAt when it was
	// saved; nil for a plan made before they were kept.
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// ConfigurationHash is the configuration the plan was made under
	// (ADR-022); empty for a plan made before it was kept, or when it could
	// not be read.
	ConfigurationHash string `json:"configurationHash,omitempty"`
}

// SavePlanning keeps what planning decided with the plan workflowID.
func (store *Store) SavePlanning(ctx context.Context, workflowID string, planning Planning) error {
	data, err := json.Marshal(planning)
	if err != nil {
		return fmt.Errorf("encode the planning of plan %s: %w", workflowID, err)
	}
	result, err := store.db.ExecContext(ctx, `UPDATE workflows SET planning_json=? WHERE id=?`, string(data), workflowID)
	if err != nil {
		return fmt.Errorf("save the planning of plan %s: %w", workflowID, err)
	}
	if changed, err := result.RowsAffected(); err == nil && changed == 0 {
		return fmt.Errorf("%w: plan %s", domain.ErrNotFound, workflowID)
	}
	return nil
}

// Planning reads what planning decided about the plan workflowID. A plan
// made before planning was kept reads as an empty Planning.
func (store *Store) Planning(ctx context.Context, workflowID string) (Planning, error) {
	var data string
	err := store.db.QueryRowContext(ctx, `SELECT planning_json FROM workflows WHERE id=?`, workflowID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return Planning{}, fmt.Errorf("%w: plan %s", domain.ErrNotFound, workflowID)
	}
	if err != nil {
		return Planning{}, fmt.Errorf("read the planning of plan %s: %w", workflowID, err)
	}
	var planning Planning
	if err := json.Unmarshal([]byte(data), &planning); err != nil {
		return Planning{}, fmt.Errorf("decode the planning of plan %s: %w", workflowID, err)
	}
	return planning, nil
}
