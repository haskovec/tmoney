package transaction

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// TestWritePaths_CheckInTheTransactionThatWrites pins one rule for every
// write of the service: it reads what it checks in the database transaction
// that writes (MED-07 and its review). A write that checked first and wrote
// later, or that wrote outside a transaction, passed its checks on a state
// that changed before its write.
//
// The test makes that change at a fixed point. A second database transaction
// closes the account and waits before it commits. The write starts while it
// waits: a check that reads outside the write's transaction sees the account
// open (the close is not committed). Then the close commits. A write whose
// checks read in its own transaction waits for the close (WithTx serializes
// writers) and then sees the account closed, so it is refused with an
// AccountClosedError. A write that checked before it waited wrote to the
// closed account.
func TestWritePaths_CheckInTheTransactionThatWrites(t *testing.T) {
	cases := []struct {
		name string
		// write runs the write; f gives the rows that setup made.
		write func(svc *Service, f checkInTxFixture) error
	}{
		{"Create", func(svc *Service, f checkInTxFixture) error {
			return svc.Create(t.Context(), NewTransaction(f.acctID, f.date, types.MustNewMoney("-5.00")))
		}},
		{"CreateWithSplits", func(svc *Service, f checkInTxFixture) error {
			parent := NewTransaction(f.acctID, f.date, types.MustNewMoney("-5.00"))
			return svc.CreateWithSplits(t.Context(), parent, []*Split{NewSplit(parent.ID, f.catID, types.MustNewMoney("-5.00"))})
		}},
		{"RecreateWithSplits", func(svc *Service, f checkInTxFixture) error {
			parent := NewTransaction(f.acctID, f.date, types.MustNewMoney("-5.00"))
			return svc.RecreateWithSplits(t.Context(), parent, []*Split{NewSplit(parent.ID, f.catID, types.MustNewMoney("-5.00"))}, nil)
		}},
		{"Update", func(svc *Service, f checkInTxFixture) error {
			row, err := svc.GetByID(t.Context(), f.plainID)
			if err != nil {
				return err
			}
			row.SetMemo("Fictional Bakery")
			return svc.Update(t.Context(), row)
		}},
		{"Delete", func(svc *Service, f checkInTxFixture) error { return svc.Delete(t.Context(), f.plainID) }},
		{"VoidTransaction", func(svc *Service, f checkInTxFixture) error { return svc.VoidTransaction(t.Context(), f.plainID) }},
		{"ClearTransaction", func(svc *Service, f checkInTxFixture) error { return svc.ClearTransaction(t.Context(), f.plainID) }},
		{"MarkTransactionUncleared", func(svc *Service, f checkInTxFixture) error {
			return svc.MarkTransactionUncleared(t.Context(), f.clearedID)
		}},
		{"MarkImportMatch", func(svc *Service, f checkInTxFixture) error {
			_, err := svc.MarkImportMatch(t.Context(), f.plainID, "FICTIONAL-REF-1")
			return err
		}},
		{"ReplaceSplits", func(svc *Service, f checkInTxFixture) error {
			return svc.ReplaceSplits(t.Context(), f.splitID, []*Split{
				NewSplit(f.splitID, f.catID, types.MustNewMoney("-70.00")),
				NewSplit(f.splitID, f.catID, types.MustNewMoney("-30.00")),
			})
		}},
		{"RestoreVoidedTransaction", func(svc *Service, f checkInTxFixture) error {
			return svc.RestoreVoidedTransaction(t.Context(), f.voidID, types.MustNewMoney("-20.00"), types.NullableString{}, StatusUncleared)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, accountRepo, f := newCheckInTxFixture(t)
			before := snapshotAccountRows(t, svc, f.acctID)

			err := closeWhileWriting(t, svc.db, accountRepo, f.acctID, func() error { return tc.write(svc, f) })
			assertAccountClosed(t, err)
			if after := snapshotAccountRows(t, svc, f.acctID); after != before {
				t.Errorf("rows of the closed account changed:\nbefore %s\n after %s", before, after)
			}
		})
	}
}

// checkInTxFixture names the rows that newCheckInTxFixture made, all in one
// open account.
type checkInTxFixture struct {
	acctID    types.ID
	catID     types.ID
	date      types.Date
	plainID   types.ID // an uncleared row
	clearedID types.ID // a cleared row
	splitID   types.ID // a -100.00 row with two lines
	voidID    types.ID // a void row (it was -20.00)
}

func newCheckInTxFixture(t *testing.T) (*Service, *account.Repository, checkInTxFixture) {
	t.Helper()
	svc, accountRepo, categoryRepo, _ := createTestTransactionServiceWithCategories(t)
	acct := createTestAccount(t, accountRepo, "Fictional Checking")
	cat := category.NewCategory("Groceries", category.TypeExpense)
	if err := categoryRepo.Create(t.Context(), cat); err != nil {
		t.Fatalf("setup: create category: %v", err)
	}
	f := checkInTxFixture{acctID: acct.ID, catID: cat.ID, date: types.NewDate(2000, time.March, 1)}

	newRow := func(amount string) types.ID {
		row := NewTransaction(acct.ID, f.date, types.MustNewMoney(amount))
		if err := svc.Create(t.Context(), row); err != nil {
			t.Fatalf("setup: Create: %v", err)
		}
		return row.ID
	}
	f.plainID = newRow("-10.00")
	f.clearedID = newRow("-15.00")
	if err := svc.ClearTransaction(t.Context(), f.clearedID); err != nil {
		t.Fatalf("setup: ClearTransaction: %v", err)
	}
	f.voidID = newRow("-20.00")
	if err := svc.VoidTransaction(t.Context(), f.voidID); err != nil {
		t.Fatalf("setup: VoidTransaction: %v", err)
	}
	parent := NewTransaction(acct.ID, f.date, types.MustNewMoney("-100.00"))
	if err := svc.CreateWithSplits(t.Context(), parent, []*Split{
		NewSplit(parent.ID, cat.ID, types.MustNewMoney("-60.00")),
		NewSplit(parent.ID, cat.ID, types.MustNewMoney("-40.00")),
	}); err != nil {
		t.Fatalf("setup: CreateWithSplits: %v", err)
	}
	f.splitID = parent.ID
	return svc, accountRepo, f
}

// closeWhileWriting closes the account acctID in a database transaction that
// waits before it commits, runs write while it waits, lets it commit, and
// returns the error of write.
func closeWhileWriting(t *testing.T, database *db.DB, accountRepo *account.Repository, acctID types.ID, write func() error) error {
	t.Helper()
	held, release, closed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		closed <- database.WithTx(t.Context(), func(tx db.Queryer) error {
			repo := accountRepo.WithTx(tx)
			acct, err := repo.GetByID(t.Context(), acctID)
			if err != nil {
				return err
			}
			acct.Close(types.NewDate(2000, time.April, 1))
			if err := repo.Update(t.Context(), acct); err != nil {
				return err
			}
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-closed:
		t.Fatalf("setup: close the account: %v", err)
	}

	wrote := make(chan error, 1)
	go func() { wrote <- write() }()
	// A check that reads outside the write's transaction runs now, while the
	// close is not committed. A write that waits for the close is still
	// waiting when the close commits.
	time.Sleep(300 * time.Millisecond)
	close(release)
	if err := <-closed; err != nil {
		t.Fatalf("setup: commit the close: %v", err)
	}
	return <-wrote
}

// snapshotAccountRows renders every row of acctID, with its splits.
func snapshotAccountRows(t *testing.T, svc *Service, acctID types.ID) string {
	t.Helper()
	rows, err := svc.ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	out := ""
	for _, r := range rows {
		out += r.ID.String() + " " + r.Amount.String() + " " + string(r.Status) + " " + r.Memo.String
		splits, err := svc.GetSplits(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetSplits: %v", err)
		}
		for _, s := range splits {
			out += " [" + s.Amount.String() + "]"
		}
		out += "; "
	}
	return out
}
