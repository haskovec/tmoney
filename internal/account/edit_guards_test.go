package account

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// editRule names the rule of an account edit that a field change breaks.
type editRule int

const (
	ruleCloseState editRule = iota // Active or ClosedDate changed
	ruleLocked                     // type, opening balance or opening date of a closed account changed
	ruleTrackLots                  // TrackLots changed on one ledger
)

// brokenBy reports whether err is the error of rule.
func brokenBy(err error, rule editRule) bool {
	switch rule {
	case ruleCloseState:
		_, ok := errors.AsType[*CloseStateEditError](err)
		return ok
	case ruleLocked:
		_, ok := errors.AsType[*LockedWhileClosedError](err)
		return ok
	case ruleTrackLots:
		_, ok := errors.AsType[*TrackLotsEditError](err)
		return ok
	}
	return false
}

// editWrites are the three doors of an account edit: Update, Revert (the
// undo of an edit), and Update on a copy bound to a caller's transaction (a
// loan edit, undo.PrepareCommand).
var editWrites = []struct {
	name  string
	write func(svc *Service, database *db.DB, a *Account) error
}{
	{"Update", func(svc *Service, _ *db.DB, a *Account) error { return svc.Update(a) }},
	{"Revert", func(svc *Service, _ *db.DB, a *Account) error { return svc.Revert(a) }},
	{"Update in a caller's transaction", func(svc *Service, database *db.DB, a *Account) error {
		return database.WithTx(func(tx db.Queryer) error { return svc.InTx(tx).Update(a) })
	}},
}

// storedFields is what an edit can change, as text, so that two accounts
// compare with ==.
func storedFields(a *Account) string {
	return fmt.Sprintf("name=%s type=%s currency=%s opening=%s/%s notes=%v active=%v closed=%v/%s lots=%v",
		a.Name, a.Type, a.Currency, a.OpeningBalance.String(), a.OpeningDate.String(), a.Notes,
		a.Active, a.ClosedDate.Valid, a.ClosedDate.Date.String(), a.TrackLots)
}

// randomEdit changes a random set of the fields of a copy of a, and returns
// the copy and the rules that the change breaks. Each type that it picks keeps
// the copy valid (lot tracking only on an investment type), so validation
// never refuses it.
func randomEdit(rng *rand.Rand, a *Account) (*Account, []editRule) {
	e := *a
	pick := func() bool { return rng.IntN(4) == 0 }

	if pick() {
		e.Name = a.Name + " Renamed"
	}
	if pick() {
		e.SetNotes(fmt.Sprintf("note %d", rng.IntN(1000)))
	}
	if pick() {
		e.OpeningBalance = types.MustNewMoney(fmt.Sprintf("%d.25", rng.IntN(900)+1))
	}
	if pick() {
		e.OpeningDate = types.NewDate(2023, time.Month(rng.IntN(12)+1), rng.IntN(28)+1)
	}
	if pick() {
		e.Active = !e.Active
	}
	if pick() {
		if e.ClosedDate.Valid && rng.IntN(2) == 0 {
			e.ClosedDate = types.NullableDate{}
		} else {
			e.ClosedDate = types.NullableDate{Date: types.NewDate(2024, time.Month(rng.IntN(6)+7), 15), Valid: true}
		}
	}
	if pick() {
		e.Type = []Type{TypeChecking, TypeSavings, TypeInvestment, TypeHSAInvestment}[rng.IntN(4)]
	}
	if pick() {
		e.TrackLots = !e.TrackLots
	}
	if !e.Type.IsInvestmentType() {
		e.TrackLots = false
	}

	var broken []editRule
	if e.Active != a.Active || e.ClosedDate.Valid != a.ClosedDate.Valid || e.ClosedDate.Date.String() != a.ClosedDate.Date.String() {
		broken = append(broken, ruleCloseState)
	}
	if a.IsClosed() && (!e.OpeningBalance.Equal(a.OpeningBalance) || e.OpeningDate.String() != a.OpeningDate.String() || e.Type != a.Type) {
		broken = append(broken, ruleLocked)
	}
	if e.TrackLots != a.TrackLots && e.Type.IsInvestmentType() == a.Type.IsInvestmentType() {
		broken = append(broken, ruleTrackLots)
	}
	return &e, broken
}

// randomAccount makes an account with no rows in a random state: open or
// closed, regular or investment, with lot tracking on or off.
func randomAccount(rng *rand.Rand, n int) *Account {
	typ := []Type{TypeChecking, TypeSavings, TypeInvestment, TypeHSAInvestment}[rng.IntN(4)]
	a := NewAccount(fmt.Sprintf("Maple Account %d", n), typ, "USD",
		types.MustNewMoney(fmt.Sprintf("%d.50", rng.IntN(500))), types.NewDate(2024, time.January, 10))
	if typ.IsInvestmentType() && rng.IntN(2) == 0 {
		a.TrackLots = true
	}
	if rng.IntN(2) == 0 {
		a.Close(types.NewDate(2024, time.June, 30))
	}
	return a
}

// TestService_EditGuards_Property checks the rules of an account edit on
// random accounts and random edits, through each door of an edit:
//
//   - an edit cannot close or reopen the account, or change its close date
//     (Close, Reopen and RestoreClosed own them);
//   - an edit of a closed account cannot change its type, its opening
//     balance or its opening date;
//   - an edit cannot turn lot tracking on or off while the account stays on
//     one ledger (enable-lots and disable-lots own it).
//
// An edit that breaks a rule gets the error of a rule that it breaks and
// writes nothing. Any other edit writes each field.
func TestService_EditGuards_Property(t *testing.T) {
	seeds := uint64(8)
	if testing.Short() {
		seeds = 2
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 0x6d65643038))
			database := createTestDB(t)
			repo := NewRepository(database)
			svc := NewService(repo, database)

			for n := range 30 {
				a := randomAccount(rng, n)
				if err := repo.Create(a); err != nil {
					t.Fatalf("setup: %v", err)
				}
				before, err := repo.GetByID(a.ID)
				if err != nil {
					t.Fatal(err)
				}
				edited, broken := randomEdit(rng, before)
				door := editWrites[rng.IntN(len(editWrites))]

				err = door.write(svc, database, edited)
				after, gerr := repo.GetByID(a.ID)
				if gerr != nil {
					t.Fatal(gerr)
				}
				desc := fmt.Sprintf("%s of %s\n  to %s", door.name, storedFields(before), storedFields(edited))

				if len(broken) == 0 {
					if err != nil {
						t.Fatalf("%s: error = %v, want nil", desc, err)
					}
					if storedFields(after) != storedFields(edited) {
						t.Fatalf("%s: stored %s", desc, storedFields(after))
					}
					continue
				}
				matched := false
				for _, rule := range broken {
					matched = matched || brokenBy(err, rule)
				}
				if !matched {
					t.Fatalf("%s: error = %v (%T), want the error of one of the rules %v", desc, err, err, broken)
				}
				if storedFields(after) != storedFields(before) {
					t.Fatalf("%s: a refused edit wrote %s", desc, storedFields(after))
				}
			}
		})
	}
}

// TestService_Update_CannotCloseAnAccountThatIsNotEmpty pins the case that
// made the close rule matter: an edit that set Active to false closed an
// account with money in it, with no check of its balance or close date.
func TestService_Update_CannotCloseAnAccountThatIsNotEmpty(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	svc := NewService(repo, database)
	a := NewAccount("Maple Checking", TypeChecking, "USD", types.MustNewMoney("500.00"), types.NewDate(2024, time.January, 10))
	if err := svc.Create(a); err != nil {
		t.Fatal(err)
	}

	edited := *a
	edited.Close(types.NewDate(2023, time.March, 1)) // before the opening date, too
	if err := svc.Update(&edited); !brokenBy(err, ruleCloseState) {
		t.Fatalf("Update error = %v, want CloseStateEditError", err)
	}
	got, err := svc.GetByID(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.IsClosed() || got.ClosedDate.Valid {
		t.Errorf("the account was closed: active=%v closed=%v", got.Active, got.ClosedDate)
	}
}

// TestService_GetBalance_UnknownAccount pins that GetBalance of an ID with no
// account gives the NotFoundError that GetByID gives, not a wrapped
// sql.ErrNoRows.
func TestService_GetBalance_UnknownAccount(t *testing.T) {
	database := createTestDB(t)
	svc := NewService(NewRepository(database), database)

	id := types.NewID()
	_, err := svc.GetBalance(id)
	nf, ok := errors.AsType[*dberrors.NotFoundError](err)
	if !ok {
		t.Fatalf("GetBalance error = %v (%T), want *dberrors.NotFoundError", err, err)
	}
	if nf.Entity != "account" || nf.ID != id.String() {
		t.Errorf("NotFoundError = %+v, want entity account and ID %s", nf, id)
	}
}

// holdOpenTx starts a database transaction on another goroutine, runs work in
// it, and keeps it open until the returned release is called. release waits
// for the commit and fails the test on its error.
func holdOpenTx(t *testing.T, database *db.DB, work func(tx db.Queryer) error) (release func()) {
	t.Helper()
	started := make(chan error, 1)
	proceed := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- database.WithTx(func(tx db.Queryer) error {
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

// runBehindOpenTx runs op while another transaction holds the writer lock of
// the database, and returns op's error. It fails the test when op returns
// before that transaction ends: op must read and write in one transaction of
// its own, which waits for the writer lock.
func runBehindOpenTx(t *testing.T, database *db.DB, work func(tx db.Queryer) error, op func() error) error {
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

// TestService_Close_ReadsAndWritesInOneTransaction pins that Close checks the
// balance and writes the close in one transaction. A register row that
// another transaction wrote while Close ran was not seen by Close, which then
// closed an account with money in it.
func TestService_Close_ReadsAndWritesInOneTransaction(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	svc := NewService(repo, database)
	a := NewAccount("Maple Checking", TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 10))
	if err := svc.Create(a); err != nil {
		t.Fatal(err)
	}

	err := runBehindOpenTx(t, database, func(tx db.Queryer) error {
		_, err := tx.Exec(`INSERT INTO transactions (id, account_id, date, amount, status) VALUES (?, ?, ?, ?, 'uncleared')`,
			types.NewID(), a.ID, types.NewDate(2024, time.February, 1), types.MustNewMoney("42.00"))
		return err
	}, func() error { return svc.Close(a.ID, types.Today()) })

	if _, ok := errors.AsType[*HasBalanceError](err); !ok {
		t.Fatalf("Close error = %v (%T), want HasBalanceError", err, err)
	}
	assertStillOpen(t, svc, a.ID)
}

// TestService_Update_ReadsAndWritesInOneTransaction pins that Update reads
// the ledger and writes the type in one transaction. A register row that
// another transaction wrote while Update ran was not seen by the ledger
// guard, and the row was left on the regular ledger of an investment account.
func TestService_Update_ReadsAndWritesInOneTransaction(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	svc := NewService(repo, database)
	a := NewAccount("Maple Checking", TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 10))
	if err := svc.Create(a); err != nil {
		t.Fatal(err)
	}

	edited := *a
	edited.Type = TypeInvestment
	err := runBehindOpenTx(t, database, func(tx db.Queryer) error {
		_, err := tx.Exec(`INSERT INTO transactions (id, account_id, date, amount, status) VALUES (?, ?, ?, ?, 'uncleared')`,
			types.NewID(), a.ID, types.NewDate(2024, time.February, 1), types.MustNewMoney("42.00"))
		return err
	}, func() error { return svc.Update(&edited) })

	if _, ok := errors.AsType[*LedgerChangeError](err); !ok {
		t.Fatalf("Update error = %v (%T), want LedgerChangeError", err, err)
	}
	got, err := svc.GetByID(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != TypeChecking {
		t.Errorf("type = %s, want checking", got.Type)
	}
}

// TestService_AccountWritesWaitForOpenTransaction pins that each write of
// the service that reads the account first runs in one transaction of its
// own: it waits while another transaction is open, so no write can come
// between its read and its write.
func TestService_AccountWritesWaitForOpenTransaction(t *testing.T) {
	cases := []struct {
		name   string
		closed bool
		op     func(svc *Service, a *Account) error
	}{
		{"Update", false, func(svc *Service, a *Account) error {
			e := *a
			e.SetNotes("edited")
			return svc.Update(&e)
		}},
		{"Revert", false, func(svc *Service, a *Account) error {
			e := *a
			e.SetNotes("reverted")
			return svc.Revert(&e)
		}},
		{"Close", false, func(svc *Service, a *Account) error { return svc.Close(a.ID, types.Today()) }},
		{"Reopen", true, func(svc *Service, a *Account) error { return svc.Reopen(a.ID) }},
		{"RestoreClosed", true, func(svc *Service, a *Account) error {
			return svc.RestoreClosed(a.ID, types.NullableDate{Date: types.NewDate(2024, time.May, 1), Valid: true})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := createTestDB(t)
			repo := NewRepository(database)
			svc := NewService(repo, database)
			a := NewAccount("Maple Savings", TypeSavings, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 10))
			if tc.closed {
				a.Close(types.NewDate(2024, time.June, 30))
			}
			if err := repo.Create(a); err != nil {
				t.Fatal(err)
			}
			err := runBehindOpenTx(t, database,
				func(tx db.Queryer) error { _, err := tx.Exec(`SELECT 1`); return err },
				func() error { return tc.op(svc, a) })
			if err != nil {
				t.Fatalf("%s error = %v", tc.name, err)
			}
		})
	}
}
