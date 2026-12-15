package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func TestOpenReadOnlyReadsBesideAWriterAndCannotWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if err := writer.UpsertProject(ctx, Project{ID: "p1", Name: "first", Repository: "/repo/one", DefaultRuntime: domain.RuntimeCodex}); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only beside a writer: %v", err)
	}
	defer func() { _ = reader.Close() }()
	// A write the writer commits after the reader opened is read too.
	if err := writer.UpsertProject(ctx, Project{ID: "p2", Name: "second", Repository: "/repo/two", DefaultRuntime: domain.RuntimeCodex}); err != nil {
		t.Fatal(err)
	}
	projects, err := reader.AllProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 {
		t.Fatalf("read %d projects, want 2", len(projects))
	}
	if err := reader.UpsertProject(ctx, Project{ID: "p3", Name: "third", Repository: "/repo/three", DefaultRuntime: domain.RuntimeCodex}); err == nil {
		t.Fatal("a read-only store wrote a project")
	}
	if _, err := reader.db.ExecContext(ctx, `CREATE TABLE written (a)`); err == nil {
		t.Fatal("a read-only store created a table")
	}
}

func TestOpenReadOnlyReadsAClosedDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.UpsertProject(ctx, Project{ID: "p1", Name: "first", Repository: "/repo/one", DefaultRuntime: domain.RuntimeCodex}); err != nil {
		t.Fatal(err)
	}
	// Closing the last connection checkpoints the WAL and removes it, so the
	// reader opens a database no other connection holds.
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if projects, err := reader.AllProjects(ctx); err != nil || len(projects) != 1 {
		t.Fatalf("read %v, %v; want one project", projects, err)
	}
}

func TestOpenReadOnlyCreatesNoDatabase(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	if _, err := OpenReadOnly(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("open a missing database read-only: %v, want fs.ErrNotExist", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("opening read-only created %s: %v", path, err)
	}
}

func TestOpenReadOnlyRefusesAnOlderDatabaseAndMigratesNothing(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	latest := LatestMigration()
	// What an older build leaves: everything but this build's newest
	// migration.
	if _, err := store.db.Exec(`DELETE FROM schema_migrations WHERE version = ?`, latest); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := AppliedMigrations(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = OpenReadOnly(path)
	var older OlderDatabaseError
	if !errors.As(err, &older) || !slices.Equal(older.Missing, []string{latest}) {
		t.Fatalf("open an older database read-only: %v, want OlderDatabaseError for %s", err, latest)
	}
	after, err := AppliedMigrations(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, after) {
		t.Fatalf("opening read-only changed the applied migrations from %v to %v", before, after)
	}
}

func TestOpenReadOnlyRefusesANewerDatabase(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES ('999_from_a_newer_build.sql', '2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = OpenReadOnly(path)
	var newer NewerDatabaseError
	if !errors.As(err, &newer) || !slices.Equal(newer.Unknown, []string{"999_from_a_newer_build.sql"}) {
		t.Fatalf("open a newer database read-only: %v, want NewerDatabaseError", err)
	}
}
