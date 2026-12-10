package storage

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestADatabaseANewerBuildMigratedIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// What a newer build's migration leaves.
	if _, err := store.db.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES ('999_from_a_newer_build.sql', ?)`, timestamp(time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(path)
	var newer NewerDatabaseError
	if !errors.As(err, &newer) || !slices.Equal(newer.Unknown, []string{"999_from_a_newer_build.sql"}) {
		t.Fatalf("a database with a migration this build does not know must be refused: %v", err)
	}
	applied, err := AppliedMigrations(path)
	if err != nil || len(applied) != len(Migrations())+1 || applied[len(applied)-1] != "999_from_a_newer_build.sql" {
		t.Fatalf("applied migrations %v, err %v", applied, err)
	}
}

// A database from before a migration was removed still records it, and is
// not a newer build's: it opens, and gets the migrations it lacks.
func TestADatabaseWithARetiredMigrationOpens(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	database := migratedTo(t, path, "021_line_comments.sql")
	for _, name := range retiredMigrations {
		if _, err := database.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, name, timestamp(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatalf("a database with a retired migration must open: %v", err)
	}
	// Beside a retired migration, only the unknown one is reported.
	_, err = store.db.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES ('999_from_a_newer_build.sql', ?)`, timestamp(time.Now()))
	if closeErr := store.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	applied, err := AppliedMigrations(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range Migrations() {
		if !slices.Contains(applied, name) {
			t.Errorf("%s was not applied", name)
		}
	}
	_, err = Open(path)
	var newer NewerDatabaseError
	if !errors.As(err, &newer) || !slices.Equal(newer.Unknown, []string{"999_from_a_newer_build.sql"}) {
		t.Fatalf("a retired migration must not hide one this build does not know: %v", err)
	}
}

func TestARetiredMigrationsNameIsNotUsedAgain(t *testing.T) {
	t.Parallel()
	for _, name := range retiredMigrations {
		if slices.Contains(Migrations(), name) {
			t.Errorf("%s is retired: a database that applied it would skip this one, so give it the next number", name)
		}
	}
}

func TestAppliedMigrationsReadsWithoutCreatingOrMigrating(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "inkuna.db")
	if applied, err := AppliedMigrations(path); err != nil || applied != nil {
		t.Fatalf("a database that does not exist has none: %v %v", applied, err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if applied, err := AppliedMigrations(path); err != nil || !slices.Equal(applied, Migrations()) {
		t.Fatalf("applied %v, err %v", applied, err)
	}
	if LatestMigration() != Migrations()[len(Migrations())-1] {
		t.Fatalf("latest %s", LatestMigration())
	}
}

// Another process, as inkunactl beside the app, can apply a migration
// between Migrate's look and its transaction; the transaction checks again
// under the write lock and leaves it be.
func TestAMigrationAppliedMeanwhileIsNotAppliedAgain(t *testing.T) {
	t.Parallel()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	// Run twice, this would fail on the table that already exists.
	contents := `CREATE TABLE applied_once (id INTEGER PRIMARY KEY)`
	if err := store.applyMigration(ctx, "998_applied_once.sql", contents); err != nil {
		t.Fatal(err)
	}
	if err := store.applyMigration(ctx, "998_applied_once.sql", contents); err != nil {
		t.Fatalf("a migration applied meanwhile must be skipped: %v", err)
	}
}
