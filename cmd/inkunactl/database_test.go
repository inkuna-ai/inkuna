package main

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	inkuna "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// holdDataDir takes the data directory lock as a running app holds it,
// until the test ends.
func holdDataDir(t *testing.T) string {
	t.Helper()
	dataDir := os.Getenv("INKUNA_DATA_DIR")
	unlock, err := inkuna.LockDataDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	return dataDir
}

// unmigrate removes this build's newest migration from the database's
// record, as a database an older build last opened has it, and returns
// what the database then records.
func unmigrate(t *testing.T, path string) []string {
	t.Helper()
	database, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	if _, err := database.Exec(`DELETE FROM schema_migrations WHERE version = ?`, storage.LatestMigration()); err != nil {
		t.Fatal(err)
	}
	applied, err := storage.AppliedMigrations(path)
	if err != nil {
		t.Fatal(err)
	}
	return applied
}

func TestTasksDeleteRefusesWhileTheAppHoldsTheDataDirectory(t *testing.T) {
	_, worktree := tasksFixture(t)
	dataDir := holdDataDir(t)
	path := filepath.Join(dataDir, "inkuna.db")
	before := unmigrate(t, path)
	var output bytes.Buffer
	err := run([]string{"tasks", "delete", "--remove-worktrees", "task-done"}, strings.NewReader("y\n"), &output)
	if !errors.Is(err, inkuna.ErrDataDirInUse) || !strings.Contains(err.Error(), dataDir) {
		t.Fatalf("delete beside the app: %v, want ErrDataDirInUse naming %s", err, dataDir)
	}
	if output.Len() > 0 {
		t.Fatalf("a refused delete printed a preview:\n%s", output.String())
	}
	// The store was never opened: nothing migrated it.
	if after, err := storage.AppliedMigrations(path); err != nil || !slices.Equal(before, after) {
		t.Fatalf("the applied migrations went from %v to %v (%v)", before, after, err)
	}
	database, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	var tasks int
	if err := database.QueryRow(`SELECT count(*) FROM tasks WHERE id = 'task-done'`).Scan(&tasks); err != nil || tasks != 1 {
		t.Fatalf("the task is still there: %d, %v", tasks, err)
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("the worktree is still there: %v", err)
	}
}

func TestReadCommandsReadBesideTheAppAndMigrateNothing(t *testing.T) {
	tasksFixture(t)
	dataDir := holdDataDir(t)
	// The fixture's runs made no model calls, so cost lists no task.
	for _, command := range []struct {
		args []string
		want string
	}{
		{[]string{"tasks", "list"}, "task-done"},
		{[]string{"cost"}, "0 tasks: no cost"},
	} {
		var output bytes.Buffer
		if err := run(command.args, nil, &output); err != nil || !strings.Contains(output.String(), command.want) {
			t.Fatalf("%s beside the app: %v\n%s", strings.Join(command.args, " "), err, output.String())
		}
	}
	// A database an older build left is refused, not migrated under the
	// app that holds it.
	path := filepath.Join(dataDir, "inkuna.db")
	before := unmigrate(t, path)
	var older storage.OlderDatabaseError
	if err := run([]string{"tasks", "list"}, nil, &bytes.Buffer{}); !errors.As(err, &older) {
		t.Fatalf("list an older database: %v, want OlderDatabaseError", err)
	}
	if after, err := storage.AppliedMigrations(path); err != nil || !slices.Equal(before, after) {
		t.Fatalf("the applied migrations went from %v to %v (%v)", before, after, err)
	}
}
