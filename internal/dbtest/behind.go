package dbtest

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
)

// holdOpenTx starts a database transaction on another goroutine, runs work in
// it, and keeps it open until the returned release is called. release waits
// for the commit and fails the test on its error.
func holdOpenTx(t *testing.T, database *db.DB, work func(tx db.Queryer) error) (release func()) {
	t.Helper()
	started := make(chan error, 1)
	proceed := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- database.WithTx(t.Context(), func(tx db.Queryer) error {
			err := work(tx)
			started <- err
			if err != nil {
				return err
			}
			<-proceed
			return nil
		})
	}()
	if err := <-started; err != nil {
		t.Fatalf("work in the open transaction: %v", err)
	}
	return func() {
		close(proceed)
		if err := <-done; err != nil {
			t.Fatalf("commit of the open transaction: %v", err)
		}
	}
}

// RunBehindOpenTx runs op while another transaction holds the writer lock of
// the database, and returns op's error. It fails the test when op returns
// before that transaction ends: op must read and write in one transaction of
// its own, which waits for the writer lock.
func RunBehindOpenTx(t *testing.T, database *db.DB, work func(tx db.Queryer) error, op func() error) error {
	t.Helper()
	release := holdOpenTx(t, database, work)
	opDone := make(chan error, 1)
	go func() { opDone <- op() }()

	select {
	case err := <-opDone:
		release()
		t.Fatalf("the write ran while another transaction was open (error %v); it must wait for that transaction", err)
		return err
	case <-time.After(150 * time.Millisecond):
	}
	release()
	return <-opDone
}
