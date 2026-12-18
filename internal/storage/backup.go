package storage

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// backupsKept is how many of the copies made before migrating the store
// keeps; it deletes older ones as it makes a new one.
const backupsKept = 3

// backupTime is how a backup's name says when it was made: UTC, to the
// millisecond, and fixed in width, so names sort by age.
const backupTime = "20060102T150405.000Z"

// BackupError is a migration refused because the database could not be
// backed up first, and no one chose to migrate it without a copy
// (WithBackupFailure).
type BackupError struct {
	Err error
}

func (err *BackupError) Error() string {
	return "back up the database before migrating it: " + err.Err.Error()
}

func (err *BackupError) Unwrap() error { return err.Err }

// BackupDirectory is where the store keeps the copies of a database it makes
// before migrating it: a backups directory beside the database. Going back
// to an older build means replacing the database with one of them.
func BackupDirectory(databasePath string) string {
	return filepath.Join(filepath.Dir(databasePath), "backups")
}

// backUp writes a consistent copy of the database, which applied
// migrations up to last, to the backup directory, and deletes all but the
// newest backupsKept copies there. VACUUM INTO reads one snapshot, so the
// copy is whole even while another connection writes.
func (store *Store) backUp(ctx context.Context, last string) (string, error) {
	directory := BackupDirectory(store.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", fmt.Errorf("make the backup directory: %w", err)
	}
	name := "inkuna-" + store.now().UTC().Format(backupTime) + "-" + strings.TrimSuffix(last, ".sql") + ".db"
	path := filepath.Join(directory, name)
	if _, err := store.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("copy the database to %s: %w", path, err)
	}
	// The copy holds what the database does, so only its owner reads it.
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("restrict the backup %s: %w", path, err)
	}
	pruneBackups(directory)
	return path, nil
}

// pruneBackups deletes all but the newest backupsKept backups in directory.
// A backup it cannot delete stays; the next one tries again.
func pruneBackups(directory string) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	var backups []string
	for _, entry := range entries {
		if name := entry.Name(); entry.Type().IsRegular() && strings.HasPrefix(name, "inkuna-") && strings.HasSuffix(name, ".db") {
			backups = append(backups, name)
		}
	}
	slices.Sort(backups)
	for len(backups) > backupsKept {
		if err := os.Remove(filepath.Join(directory, backups[0])); err != nil {
			log.Printf("inkuna: delete an old database backup: %v", err)
		}
		backups = backups[1:]
	}
}
