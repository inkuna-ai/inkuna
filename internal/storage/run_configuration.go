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

// RunConfiguration is the configuration a run took when it started or was
// continued (ADR-022).
type RunConfiguration struct {
	ID          int64
	ExecutionID string
	// Round is the round it took effect in. An approved review goes on in
	// the round it paused in, so a round can have more than one.
	Round int
	// InkunaVersion is the build of Inkuna that ran the run from then on.
	InkunaVersion string
	// Hash is over Parts, each named part's digest. Both are empty when the
	// configuration could not be read.
	Hash  string
	Parts map[string]string
	// Runtimes are the runtimes the plan uses, nil until they were asked.
	Runtimes   []RuntimeVersion
	RecordedAt time.Time
}

// RuntimeVersion is the version a runtime's CLI answered with.
type RuntimeVersion struct {
	Name domain.Runtime `json:"name"`
	// Version is nil when the CLI did not answer in time, or not with one.
	Version *string `json:"version"`
}

// SaveRunConfiguration records the configuration a run is about to run
// under and returns the record's ID. The run is going again, so whether its
// workspace had uncommitted changes when it last stopped no longer holds.
func (store *Store) SaveRunConfiguration(ctx context.Context, taken RunConfiguration) (int64, error) {
	if taken.ExecutionID == "" {
		return 0, errors.New("a run configuration needs its run")
	}
	if taken.RecordedAt.IsZero() {
		taken.RecordedAt = store.now()
	}
	var hash, parts sql.NullString
	if taken.Hash != "" {
		data, err := json.Marshal(taken.Parts)
		if err != nil {
			return 0, err
		}
		hash, parts = sql.NullString{String: taken.Hash, Valid: true}, sql.NullString{String: string(data), Valid: true}
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = transaction.Rollback() }()
	result, err := transaction.ExecContext(ctx, `INSERT INTO run_configurations(execution_id,round,inkuna_version,hash,parts,recorded_at) VALUES(?,?,?,?,?,?)`,
		taken.ExecutionID, max(taken.Round, 1), taken.InkunaVersion, hash, parts, timestamp(taken.RecordedAt))
	if err != nil {
		return 0, fmt.Errorf("record the configuration of run %s: %w", taken.ExecutionID, err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := transaction.ExecContext(ctx, `UPDATE executions SET uncommitted=NULL WHERE id=?`, taken.ExecutionID); err != nil {
		return 0, err
	}
	return id, transaction.Commit()
}

// SetRuntimeVersions records what the runtimes answered for the
// configuration with this ID.
func (store *Store) SetRuntimeVersions(ctx context.Context, id int64, versions []RuntimeVersion) error {
	if versions == nil {
		versions = []RuntimeVersion{}
	}
	data, err := json.Marshal(versions)
	if err != nil {
		return err
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE run_configurations SET runtimes=? WHERE id=?`, string(data), id); err != nil {
		return fmt.Errorf("record runtime versions: %w", err)
	}
	return nil
}

// RunConfigurations are the configurations a run took, in order. A run from
// before they were recorded has none.
func (store *Store) RunConfigurations(ctx context.Context, runID string) ([]RunConfiguration, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT id,execution_id,round,inkuna_version,COALESCE(hash,''),COALESCE(parts,''),COALESCE(runtimes,''),recorded_at FROM run_configurations WHERE execution_id=? ORDER BY id`, runID)
	if err != nil {
		return nil, fmt.Errorf("read the configurations of run %s: %w", runID, err)
	}
	defer func() { _ = rows.Close() }()
	taken := make([]RunConfiguration, 0)
	for rows.Next() {
		var one RunConfiguration
		var parts, runtimes, recorded string
		if err := rows.Scan(&one.ID, &one.ExecutionID, &one.Round, &one.InkunaVersion, &one.Hash, &parts, &runtimes, &recorded); err != nil {
			return nil, err
		}
		if parts != "" {
			if err := json.Unmarshal([]byte(parts), &one.Parts); err != nil {
				return nil, fmt.Errorf("read the configuration parts of run %s: %w", runID, err)
			}
		}
		if runtimes != "" {
			if err := json.Unmarshal([]byte(runtimes), &one.Runtimes); err != nil {
				return nil, fmt.Errorf("read the runtime versions of run %s: %w", runID, err)
			}
		}
		one.RecordedAt, _ = time.Parse(time.RFC3339Nano, recorded)
		taken = append(taken, one)
	}
	return taken, rows.Err()
}

// RunConfigurationHash is the hash of the configuration a run took last,
// empty when it took none that could be read.
func (store *Store) RunConfigurationHash(ctx context.Context, runID string) (string, error) {
	var hash string
	err := store.db.QueryRowContext(ctx, `SELECT COALESCE(hash,'') FROM run_configurations WHERE execution_id=? ORDER BY id DESC LIMIT 1`, runID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the configuration of run %s: %w", runID, err)
	}
	return hash, nil
}

// SetUncommitted records whether a run that stopped left uncommitted changes
// in its workspace, or nil when that is not known.
func (store *Store) SetUncommitted(ctx context.Context, runID string, uncommitted *bool) error {
	var value sql.NullBool
	if uncommitted != nil {
		value = sql.NullBool{Bool: *uncommitted, Valid: true}
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE executions SET uncommitted=? WHERE id=?`, value, runID); err != nil {
		return fmt.Errorf("record whether run %s left uncommitted changes: %w", runID, err)
	}
	return nil
}

// Uncommitted is whether a run left uncommitted changes in its workspace
// when it last stopped: nil while it runs, for a run without a workspace,
// and when it is not known.
func (store *Store) Uncommitted(ctx context.Context, runID string) (*bool, error) {
	var value sql.NullBool
	err := store.db.QueryRowContext(ctx, `SELECT uncommitted FROM executions WHERE id=?`, runID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: run %s", domain.ErrNotFound, runID)
	}
	if err != nil {
		return nil, fmt.Errorf("read whether run %s left uncommitted changes: %w", runID, err)
	}
	if !value.Valid {
		return nil, nil
	}
	return &value.Bool, nil
}
