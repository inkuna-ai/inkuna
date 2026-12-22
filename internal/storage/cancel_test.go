package storage

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestAWriteWhoseContextIsCancelledLeavesNoLock has writers whose contexts
// are cancelled at random moments, as stopping a service cancels its loops'
// writes, and then checks the write lock is free once every writer has
// stopped. Before modernc.org/sqlite v1.42.2, a cancelled context could
// interrupt the next statement on its connection, the ROLLBACK that ends
// the transaction among them, and a connection could keep the transaction
// and its lock after leaving the pool: every later write then failed with
// SQLITE_BUSY once the busy timeout ran out (#215).
func TestAWriteWhoseContextIsCancelledLeavesNoLock(t *testing.T) {
	t.Parallel()
	store, err := Open(filepath.Join(t.TempDir(), "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db := store.DB()
	if _, err := db.Exec(`CREATE TABLE writes (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for round := range 20 {
		var writers sync.WaitGroup
		for range 4 {
			writers.Go(func() {
				for range 20 {
					ctx, cancel := context.WithCancel(context.Background())
					go func() {
						time.Sleep(time.Duration(rand.IntN(400)) * time.Microsecond)
						cancel()
					}()
					if rows, err := db.QueryContext(ctx, `SELECT n FROM writes`); err == nil {
						_ = rows.Close()
					}
					if transaction, err := db.BeginTx(ctx, nil); err == nil {
						_, _ = transaction.ExecContext(ctx, `INSERT INTO writes VALUES (1)`)
						_, _ = transaction.ExecContext(ctx, `DELETE FROM writes WHERE n > 5`)
						_ = transaction.Commit()
					}
					cancel()
				}
			})
		}
		writers.Wait()
		// A transaction whose context ended is rolled back by database/sql
		// on a goroutine of its own, which may not have run yet.
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := tryWriteLock(db)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("round %d: with every writer stopped, the write lock is still held: %v", round, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// tryWriteLock takes the write lock and lets it go, waiting for it no more
// than a moment.
func tryWriteLock(db *sql.DB) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout=100`); err != nil {
		return err
	}
	// The connection goes back to the pool, so it gets the store's wait back.
	defer func() { _, _ = conn.ExecContext(ctx, `PRAGMA busy_timeout=5000`) }()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `ROLLBACK`)
	return err
}
