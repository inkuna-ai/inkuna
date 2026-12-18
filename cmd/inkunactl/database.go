package main

import (
	"fmt"
	"os"
	"path/filepath"

	inkuna "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// readDatabase opens Inkuna's database, from the configured data directory,
// for reading only, and returns its path for messages. It takes no lock
// and migrates nothing, so it reads beside a running Inkuna, and it refuses
// a database whose schema is not this build's rather than migrate it.
func readDatabase() (*storage.Store, string, error) {
	_, path, err := databasePath()
	if err != nil {
		return nil, "", err
	}
	store, err := storage.OpenReadOnly(path)
	if err != nil {
		return nil, "", fmt.Errorf("open %s: %w", path, err)
	}
	return store, path, nil
}

// writeDatabase takes the data directory lock, then opens Inkuna's database
// as the app does, migrating it, so a command that changes history never
// writes beside a running Inkuna or migrates a database under it. While the
// app runs it fails with inkuna.ErrDataDirInUse and opens nothing. A
// database it would migrate but cannot back up first is migrated only if
// upgrade says so, given why (storage.WithBackupFailure). done closes the
// store and releases the lock.
func writeDatabase(upgrade func(reason error) bool) (store *storage.Store, path string, done func(), err error) {
	dataDir, path, err := databasePath()
	if err != nil {
		return nil, "", nil, err
	}
	unlock, err := inkuna.LockDataDir(dataDir)
	if err != nil {
		return nil, "", nil, err
	}
	store, err = storage.Open(path, storage.WithBackupFailure(upgrade))
	if err != nil {
		unlock()
		return nil, "", nil, fmt.Errorf("open %s: %w", path, err)
	}
	return store, path, func() {
		_ = store.Close()
		unlock()
	}, nil
}

// databasePath finds the configured data directory and the database in it.
// The database must exist: opening one creates it, and so would taking the
// lock create the directory, which would hide a wrong data directory behind
// an empty answer.
func databasePath() (dataDir, path string, err error) {
	configuration, err := config.Load()
	if err != nil {
		return "", "", fmt.Errorf("load configuration: %w", err)
	}
	path = filepath.Join(configuration.DataDir, "inkuna.db")
	if _, err := os.Stat(path); err != nil {
		return "", "", fmt.Errorf("no Inkuna database at %s: %w", path, err)
	}
	return configuration.DataDir, path, nil
}
