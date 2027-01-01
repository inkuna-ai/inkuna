package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
)

// olderDatabase is a database at path as the build before this one's last
// migration left it, with a project in it.
// beforeRerunPlanConfiguration undoes migration 055.
var beforeRerunPlanConfiguration = []string{`ALTER TABLE rerun_plans DROP COLUMN configuration_hash`}

// beforeRunConfigurations undoes migration 054.
var beforeRunConfigurations = []string{
	`DROP TABLE run_configurations`, `ALTER TABLE commits DROP COLUMN patch_sha256`, `ALTER TABLE commits DROP COLUMN tree`,
	`ALTER TABLE executions DROP COLUMN uncommitted`,
}

// beforeRunLimitUse puts back the executions and run_events tables as
// migration 052 found them, without the calls a run started, the limit it
// stopped at, and run.limited's figures.
var beforeRunLimitUse = []string{
	`ALTER TABLE executions DROP COLUMN calls`, `ALTER TABLE executions DROP COLUMN limited_name`, `ALTER TABLE executions DROP COLUMN limited_max`,
	`ALTER TABLE executions DROP COLUMN limited_used`, `ALTER TABLE executions DROP COLUMN limited_unpriced`,
	`ALTER TABLE run_events DROP COLUMN limit_name`, `ALTER TABLE run_events DROP COLUMN limit_max`, `ALTER TABLE run_events DROP COLUMN limit_used`, `ALTER TABLE run_events DROP COLUMN limit_unpriced`,
}

// beforeEvents puts back the outbox tables as migration 048 found them,
// without the event kind.
const beforeEvents = `
CREATE TABLE outbox_before (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL CHECK (kind IN ('audit', 'usage')),
  usage_id INTEGER UNIQUE,
  record_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);
INSERT INTO outbox_before SELECT * FROM outbox;
DROP TABLE outbox;
ALTER TABLE outbox_before RENAME TO outbox;
CREATE INDEX outbox_kind_idx ON outbox(kind, id);
CREATE TABLE outbox_sinks_before (
  name TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('audit', 'usage')),
  delivered_through INTEGER NOT NULL DEFAULT 0,
  delivered_at TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  failed_at TEXT NOT NULL DEFAULT '',
  failures INTEGER NOT NULL DEFAULT 0,
  first_failed_at TEXT NOT NULL DEFAULT '',
  failing_record INTEGER NOT NULL DEFAULT 0,
  discarded INTEGER NOT NULL DEFAULT 0,
  kinds_json TEXT NOT NULL DEFAULT '[]',
  registered INTEGER NOT NULL DEFAULT 1
);
INSERT INTO outbox_sinks_before SELECT * FROM outbox_sinks;
DROP TABLE outbox_sinks;
ALTER TABLE outbox_sinks_before RENAME TO outbox_sinks;`

// usageBeforeUnits is the usage table as migration 045 found it, with
// fractional costs and premium requests.
const usageBeforeUnits = `
DROP TABLE usage;
CREATE TABLE usage (
  id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT NOT NULL, execution_id TEXT REFERENCES executions(id), step_id TEXT NOT NULL, call_id TEXT NOT NULL,
  turn INTEGER NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('worker', 'peer', 'orchestrator')), agent TEXT NOT NULL, runtime TEXT NOT NULL, model TEXT NOT NULL,
  model_used TEXT NOT NULL DEFAULT '', auth_mode TEXT NOT NULL DEFAULT '', input_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL,
  long_cache_write_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL,
  reported_cents REAL NOT NULL DEFAULT 0, premium_requests REAL NOT NULL DEFAULT 0, cost_cents REAL NOT NULL DEFAULT 0,
  cost_source TEXT NOT NULL DEFAULT 'unknown' CHECK (cost_source IN ('reported', 'estimated', 'unknown')), estimated_cents REAL NOT NULL DEFAULT 0,
  pricing_version INTEGER NOT NULL DEFAULT 0, turns INTEGER NOT NULL, prompt_bytes INTEGER NOT NULL, prompt_sections_json TEXT NOT NULL DEFAULT '[]',
  prompt_digest TEXT NOT NULL DEFAULT '', outcome TEXT NOT NULL, started_at TEXT NOT NULL, finished_at TEXT NOT NULL);
CREATE INDEX usage_execution ON usage(execution_id, id);
CREATE INDEX usage_task_time ON usage(task_id, finished_at);`

func olderDatabase(t *testing.T, path string) {
	t.Helper()
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertProject(context.Background(), Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeClaude}); err != nil {
		t.Fatal(err)
	}
	// What the latest migration changed, put back as it was.
	if _, err := store.db.Exec(`DELETE FROM schema_migrations WHERE version = ?`, LatestMigration()); err != nil {
		t.Fatal(err)
	}
	for _, statement := range beforeRerunPlanConfiguration {
		if _, err := store.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

// backupsIn lists the backups in the directory beside path, oldest first.
func backupsIn(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(BackupDirectory(path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

// A database an older build used is copied before it is migrated: the copy
// is the database as that build left it, only its owner reads it, and it
// is made once. A new database is not copied.
func TestADatabaseIsBackedUpBeforeItIsMigrated(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	olderDatabase(t, path)
	if backups := backupsIn(t, path); backups != nil {
		t.Fatalf("a new database was backed up: %v", backups)
	}
	previous := Migrations()[len(Migrations())-2]
	clock := fakeclock.At(time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC), time.Millisecond)
	store, err := Open(path, WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// Named for when it was made, in UTC, and the last migration it had.
	backups := backupsIn(t, path)
	if len(backups) != 1 || !strings.HasPrefix(backups[0], "inkuna-20261218T0930") || !strings.HasSuffix(backups[0], "Z-"+strings.TrimSuffix(previous, ".sql")+".db") {
		t.Fatalf("the backups are %v, want one made at 09:30 after %s", backups, previous)
	}
	backup := filepath.Join(BackupDirectory(path), backups[0])
	applied, err := AppliedMigrations(backup)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(applied, LatestMigration()) || !slices.Contains(applied, previous) {
		t.Fatalf("the backup applied %v, want up to %s", applied, previous)
	}
	copied, err := sql.Open("sqlite", "file:"+backup+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copied.Close() }()
	var projects int
	if err := copied.QueryRow(`SELECT count(*) FROM projects WHERE id = 'project'`).Scan(&projects); err != nil || projects != 1 {
		t.Fatalf("the backup holds %d of the project, %v", projects, err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(backup); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("the backup's mode = %v, %v; want 0600", info.Mode().Perm(), err)
		}
	}
	if applied, err := AppliedMigrations(path); err != nil || !slices.Contains(applied, LatestMigration()) {
		t.Fatalf("the database applied %v, %v; want every migration", applied, err)
	}

	// Nothing left to migrate, nothing to copy.
	store, err = Open(path, WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if backups := backupsIn(t, path); len(backups) != 1 {
		t.Fatalf("opening a migrated database backed it up again: %v", backups)
	}
}

// Only the newest backups are kept, and a file that is not one stays.
func TestOnlyTheNewestBackupsAreKept(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	clock := fakeclock.At(time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC), time.Millisecond)
	store, err := Open(path, WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := os.MkdirAll(BackupDirectory(path), 0o700); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(BackupDirectory(path), "notes.txt")
	if err := os.WriteFile(notes, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	var made []string
	for range backupsKept + 2 {
		backup, err := store.backUp(context.Background(), LatestMigration())
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, filepath.Base(backup))
		clock.Advance(time.Hour)
	}
	want := append(made[len(made)-backupsKept:], "notes.txt")
	if got := backupsIn(t, path); !slices.Equal(got, want) {
		t.Fatalf("the backup directory holds %v, want %v", got, want)
	}
}

// A database whose backup cannot be written is migrated only when someone
// chose to, told why: by default, or when they say no, it is left as it
// was, and when they say yes, it is migrated without a copy.
func TestADatabaseThatCannotBeBackedUpIsMigratedOnlyWhenChosen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	olderDatabase(t, path)
	// A file where the backup directory goes.
	if err := os.WriteFile(BackupDirectory(path), []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	migrated := func() bool {
		t.Helper()
		applied, err := AppliedMigrations(path)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(applied, LatestMigration())
	}

	_, err := Open(path)
	var refused *BackupError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "back up the database before migrating it") || migrated() {
		t.Fatalf("opening a database that cannot be backed up, with no one to ask = %v; want refused and left as it was", err)
	}

	var told error
	_, err = Open(path, WithBackupFailure(func(reason error) bool { told = reason; return false }))
	if !errors.As(err, &refused) || told == nil || !errors.Is(refused, told) || migrated() {
		t.Fatalf("opening it when told %v and answering no = %v; want refused for that reason", told, err)
	}

	store, err := Open(path, WithBackupFailure(func(error) bool { return true }))
	if err != nil {
		t.Fatalf("opening it when answering yes = %v; want it migrated", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if !migrated() {
		t.Fatal("a database whose upgrade without a backup was chosen was not migrated")
	}
}
