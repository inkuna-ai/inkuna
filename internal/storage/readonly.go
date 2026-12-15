package storage

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// OlderDatabaseError is a database that lacks migrations this build has. A
// store opened read-only cannot apply them, and this build's queries may
// name tables or columns they add.
type OlderDatabaseError struct {
	// Missing are this build's migrations the database has not applied,
	// oldest first.
	Missing []string
}

func (err OlderDatabaseError) Error() string {
	return fmt.Sprintf("the database is older than this build of Inkuna: it lacks %s; start Inkuna at this build once to migrate it", strings.Join(err.Missing, ", "))
}

// readOnlyDSN opens the database at path with SQLite's mode=ro, so the
// driver refuses every write, whatever a query tries.
func readOnlyDSN(path string) string {
	return "file:" + url.PathEscape(path) + "?mode=ro&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
}

// OpenReadOnly opens the existing database at path for reading only. Unlike
// Open it creates nothing, migrates nothing, and can write nothing, so it
// needs no data directory lock and can read a database a running Inkuna
// holds: WAL lets it read beside that Inkuna's writes. Because it cannot
// migrate, it refuses a database whose migrations are not exactly this
// build's, with NewerDatabaseError or OlderDatabaseError.
func OpenReadOnly(path string) (*Store, error) {
	// mode=ro would fail on a missing file too, but with SQLite's "unable to
	// open database file", which does not say the file is missing.
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	database, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return nil, err
	}
	database.SetMaxOpenConns(8)
	store := &Store{db: database}
	if err := store.checkSchema(context.Background()); err != nil {
		_ = database.Close()
		return nil, err
	}
	return store, nil
}

// checkSchema refuses a database whose applied migrations are not this
// build's.
func (store *Store) checkSchema(ctx context.Context) error {
	applied, err := recordedMigrations(ctx, store.db)
	if err != nil {
		return err
	}
	if unknown := unknownMigrations(applied); len(unknown) > 0 {
		return NewerDatabaseError{Unknown: unknown}
	}
	done := make(map[string]bool, len(applied))
	for _, name := range applied {
		done[name] = true
	}
	var missing []string
	for _, name := range Migrations() {
		if !done[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return OlderDatabaseError{Missing: missing}
	}
	return nil
}
