package db

import (
	"context"
	"errors"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/ctxtest"
)

// longQuery runs for minutes when nothing stops it.
const longQuery = `SELECT count(*) FROM range(200000) a, range(200000) b WHERE hash(a.range, b.range) % 7 = 1`

// metadataKeys counts the metadata rows of the cancel tests.
func metadataKeys(t *testing.T, database *DB) int {
	t.Helper()
	var n int
	if err := database.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM _metadata WHERE key LIKE 'cancel-%'`).Scan(&n); err != nil {
		t.Fatalf("read after the cancel: %v", err)
	}
	return n
}

// TestWithTx_CancelStopsAStatement: a cancel ends a statement that runs, saves
// nothing, and leaves the same connection pool in use.
func TestWithTx_CancelStopsAStatement(t *testing.T) {
	t.Parallel()
	database := newMigratedDB(t)
	pool := database.Conn()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)

	err := database.WithTx(ctx, func(tx Queryer) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO _metadata (key, value) VALUES ('cancel-1', 'x')`); err != nil {
			return err
		}
		var n int
		return tx.QueryRowContext(ctx, longQuery).Scan(&n)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WithTx() = %v, want context.Canceled", err)
	}
	if n := metadataKeys(t, database); n != 0 {
		t.Errorf("%d rows after the cancel, want 0", n)
	}
	if database.Conn() != pool {
		t.Error("the cancel replaced the connection pool")
	}
	if err := database.SetMetadata(t.Context(), "cancel-2", "x"); err != nil {
		t.Errorf("write after the cancel: %v", err)
	}
}

// TestWithTx_CancelIsAllOrNothing cancels at a random point of a transaction
// whose fn ignores some errors. WithTx returns nil exactly when every row is
// saved, and else no row is.
func TestWithTx_CancelIsAllOrNothing(t *testing.T) {
	t.Parallel()
	database := newMigratedDB(t)
	pool := database.Conn()
	rng := rand.New(rand.NewPCG(2026, 12))
	for i := range 60 {
		n := 1 + rng.IntN(5)
		cancelAt := rng.IntN(n + 2) // n: after the last statement; n+1: never
		ignore := rng.IntN(2) == 0
		ctx, cancel := context.WithCancel(t.Context())
		err := database.WithTx(ctx, func(tx Queryer) error {
			for k := range n {
				if k == cancelAt {
					cancel()
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO _metadata (key, value) VALUES ('cancel-' || ?, 'x')`, k); err != nil && !ignore {
					return err
				}
			}
			if cancelAt == n {
				cancel()
			}
			return nil
		})
		cancel()

		want := 0
		if cancelAt > n {
			want = n
		}
		if got := metadataKeys(t, database); got != want || (err == nil) != (want == n) {
			t.Fatalf("case %d (%d statements, cancel at %d, errors ignored %v): WithTx() = %v with %d rows, want %d", i, n, cancelAt, ignore, err, got, want)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("case %d: WithTx() = %v, want context.Canceled", i, err)
		}
		if _, err := database.Conn().ExecContext(t.Context(), `DELETE FROM _metadata WHERE key LIKE 'cancel-%'`); err != nil {
			t.Fatal(err)
		}
	}
	if database.Conn() != pool {
		t.Error("a cancel replaced the connection pool")
	}
}

// TestWithTx_CancelInAStatement cancels at each check that the driver makes in
// the statements. The error is always that of the context: DuckDB reports some of
// these cancels only as "INTERRUPT Error".
func TestWithTx_CancelInAStatement(t *testing.T) {
	t.Parallel()
	database := newMigratedDB(t)
	for n := 1; ; n++ {
		ctx := ctxtest.CancelAtAnyCheck(t, n)
		err := database.WithTx(ctx, func(tx Queryer) error {
			var held int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM _metadata WHERE key = ?`, "cancel-1").Scan(&held); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO _metadata (key, value) VALUES ('cancel-1', 'x')`)
			return err
		})
		saved := metadataKeys(t, database)
		if err == nil && saved == 1 {
			if n < 5 {
				t.Errorf("only %d checks: the cancel did not reach the statement", n)
			}
			return
		}
		if saved != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel at check %d: %d rows with the error %v, want 0 rows and context.Canceled", n, saved, err)
		}
	}
}

// TestWithTx_CancelledBefore: fn does not run.
func TestWithTx_CancelledBefore(t *testing.T) {
	t.Parallel()
	database := newMigratedDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := database.WithTx(ctx, func(Queryer) error {
		t.Error("fn ran")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("WithTx() = %v, want context.Canceled", err)
	}
}

// TestCancelDoesNotStopHalfway: a cancel after the start of an operation that
// must not stop halfway does not stop it, and one before the start does
// nothing to the file.
func TestCancelDoesNotStopHalfway(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(ctx context.Context, t *testing.T) error{
		"Create": func(ctx context.Context, t *testing.T) error {
			path := filepath.Join(t.TempDir(), "new.tdb")
			database, err := Create(ctx, path)
			if err != nil {
				return err
			}
			defer database.Close()
			needs, verr := database.NeedsMigration(t.Context())
			if verr != nil || needs {
				t.Errorf("the new file needs a migration: %v, %v", needs, verr)
			}
			return nil
		},
		"Open": func(ctx context.Context, t *testing.T) error {
			old := newMigratedDB(t)
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			database, err := Open(ctx, old.Path())
			if err != nil {
				return err
			}
			return database.Close()
		},
		"Migrate": func(ctx context.Context, t *testing.T) error {
			return newMigratedDB(t).Migrate(ctx)
		},
		"Reindex": func(ctx context.Context, t *testing.T) error {
			database := newMigratedDB(t)
			before, err := listIndexes(t.Context(), database.Conn())
			if err != nil {
				t.Fatal(err)
			}
			_, err = database.Reindex(ctx)
			after, lerr := listIndexes(t.Context(), database.Conn())
			if lerr != nil || len(after) != len(before) {
				t.Errorf("%d indexes after Reindex, want %d (%v)", len(after), len(before), lerr)
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := run(ctxtest.CancelAtCheck(t, 1), t); err != nil {
				t.Errorf("cancel after the start: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := run(ctx, t); !errors.Is(err, context.Canceled) {
				t.Errorf("cancel before the start: %v, want context.Canceled", err)
			}
		})
	}
}
