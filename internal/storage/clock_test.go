package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
)

// A store given a clock stamps what it writes with that clock, not the
// process's, so a test's records carry the times its fake clock gave.
func TestAStoreOnAClockStampsWithIt(t *testing.T) {
	t.Parallel()
	clock := fakeclock.New()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"), WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	before := clock.Peek()
	if err := store.UpsertProject(ctx, Project{ID: "project", Name: "Project", Repository: t.TempDir(), DefaultRuntime: domain.RuntimeCodex}); err != nil {
		t.Fatal(err)
	}
	project, err := store.Project(ctx, "project")
	if err != nil {
		t.Fatal(err)
	}
	if !project.CreatedAt.After(before) || project.CreatedAt.After(clock.Peek()) {
		t.Fatalf("the project was stamped %v, want a time the clock gave after %v", project.CreatedAt, before)
	}
}
