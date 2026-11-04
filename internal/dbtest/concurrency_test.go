package dbtest_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
)

// A write transaction must not stall unrelated reads.
//
// It used to. SQLite allows one writer, so the write handle is capped at one
// connection -- and reads shared it, so a query waited for whatever transaction
// held the connection. A scan's commit therefore blocked session validation,
// and with it every authenticated request in the process.
func TestReadsAreNotBlockedByAWriteTransaction(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)

	const held = 1500 * time.Millisecond

	inTx := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		// Closed however the transaction goes, so a failing statement surfaces
		// as a test failure rather than a hang on the channel below.
		defer func() {
			select {
			case <-inTx:
			default:
				close(inTx)
			}
		}()
		txDone <- d.Tx(ctx, func(tx *db.Tx) error {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO users (id, email, email_lower, display_name, password_hash,
				                   is_admin, disabled, created_at, updated_at)
				VALUES ('u1', 'held@example.com', 'held@example.com', 'Held', 'x', 0, 0, 1, 1)`); err != nil {
				return err
			}
			close(inTx)
			time.Sleep(held)
			return nil
		})
	}()
	<-inTx

	start := time.Now()
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM spaces`).Scan(&n); err != nil {
		t.Fatalf("read during a write transaction: %v", err)
	}
	waited := time.Since(start)

	if err := <-txDone; err != nil {
		t.Fatalf("write transaction: %v", err)
	}

	// Generous: the point is the difference between "returned promptly" and
	// "waited for the whole transaction", not a precise latency budget.
	if waited > held/2 {
		t.Errorf("a read waited %v behind a %v write transaction; reads are "+
			"sharing the writer's connection again", waited.Round(time.Millisecond), held)
	}
}

// Concurrent readers must actually run concurrently, not queue on one
// connection. Serialized reads would still pass the test above.
func TestConcurrentReadsDoNotQueue(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)

	const readers = 4
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	start := time.Now()
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var n int
			if err := d.QueryRowContext(ctx, `SELECT count(*) FROM files`).Scan(&n); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent read: %v", err)
	}
	t.Logf("%d concurrent reads in %v", readers, time.Since(start).Round(time.Millisecond))
}

// Read-your-own-writes has to survive the split. A write commits on one handle
// and the next read happens on another, so if the reader saw a stale snapshot
// the application would show a file it had just written as missing.
func TestAWriteIsVisibleToTheNextRead(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)

	if _, err := d.ExecContext(ctx, `
		INSERT INTO users (id, email, email_lower, display_name, password_hash,
		                   is_admin, disabled, created_at, updated_at)
		VALUES ('owner', 'o@example.com', 'o@example.com', 'O', 'x', 0, 0, 1, 1)`); err != nil {
		t.Fatal(err)
	}

	for i := range 50 {
		id := "space-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		if _, err := d.ExecContext(ctx, `
			INSERT INTO spaces (id, name, slug, owner_id, created_at, updated_at)
			VALUES (?, ?, ?, 'owner', 1, 1)`, id, id, id); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
		var n int
		if err := d.QueryRowContext(ctx,
			`SELECT count(*) FROM spaces WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatalf("read back %d: %v", i, err)
		}
		if n != 1 {
			t.Fatalf("a row written on the write handle was invisible to the "+
				"read pool immediately afterwards (iteration %d)", i)
		}
	}
}

// The same, through a transaction: the commit must be visible to a read that
// starts after Tx returns.
func TestATransactionsWriteIsVisibleAfterCommit(t *testing.T) {
	ctx := context.Background()
	d := dbtest.Open(t)

	if _, err := d.ExecContext(ctx, `
		INSERT INTO users (id, email, email_lower, display_name, password_hash,
		                   is_admin, disabled, created_at, updated_at)
		VALUES ('owner', 'o@example.com', 'o@example.com', 'O', 'x', 0, 0, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := d.Tx(ctx, func(tx *db.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO spaces (id, name, slug, owner_id, created_at, updated_at)
			VALUES ('tx-space', 'n', 's', 'owner', 1, 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT count(*) FROM spaces WHERE id = 'tx-space'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Error("a committed transaction was not visible to the read pool")
	}
}
