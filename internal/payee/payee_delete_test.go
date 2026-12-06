package payee

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// deleteFixture seeds one payee with n aliases and, as asked, a transaction
// and a scheduled transaction that reference it.
func deleteFixture(t *testing.T, database *db.DB, svc *Service, aliases int, withTxn, withSched bool) *Payee {
	t.Helper()

	p := NewPayee("Corner Bakery")
	if err := svc.Create(p); err != nil {
		t.Fatalf("Create payee error = %v", err)
	}
	for i := range aliases {
		if err := svc.CreateAlias(NewContainsAlias(p.ID, fmt.Sprintf("BAKERY-%d", i))); err != nil {
			t.Fatalf("CreateAlias %d error = %v", i, err)
		}
	}
	if !withTxn && !withSched {
		return p
	}

	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2020, time.January, 1))
	if err := account.NewRepository(database).Create(acct); err != nil {
		t.Fatalf("Create account error = %v", err)
	}
	if withTxn {
		if _, err := database.Conn().Exec(`
			INSERT INTO transactions (account_id, date, amount, payee_id, status)
			VALUES (?, DATE '2024-01-05', -12.50, ?, 'uncleared')
		`, acct.ID, p.ID); err != nil {
			t.Fatalf("insert transaction error = %v", err)
		}
	}
	if withSched {
		if _, err := database.Conn().Exec(`
			INSERT INTO scheduled_transactions (account_id, payee_id, amount, frequency, start_date, next_date)
			VALUES (?, ?, -12.50, 'monthly', DATE '2024-01-05', DATE '2024-02-05')
		`, acct.ID, p.ID); err != nil {
			t.Fatalf("insert scheduled transaction error = %v", err)
		}
	}
	return p
}

// aliasRows counts payee_aliases rows for a payee straight from the table, so
// an orphan alias (one whose payee is gone) is counted too.
func aliasRows(t *testing.T, database *db.DB, payeeID types.ID) int {
	t.Helper()
	var n int
	if err := database.Conn().QueryRow(
		`SELECT COUNT(*) FROM payee_aliases WHERE payee_id = CAST(? AS UUID)`, payeeID.String(),
	).Scan(&n); err != nil {
		t.Fatalf("count aliases error = %v", err)
	}
	return n
}

// TestService_Delete_AllOrNothing covers every combination of alias count and
// dependent kind. A payee with no dependents is deleted with all its aliases.
// A payee with any dependent is refused with HasDependentsError, and the payee
// and every alias stay. Before the fix, a payee that only a scheduled
// transaction referenced lost all its aliases and then failed on the FK.
func TestService_Delete_AllOrNothing(t *testing.T) {
	deps := []struct {
		name             string
		withTxn, withSch bool
		wantDependents   string
	}{
		{"no dependents", false, false, ""},
		{"transaction", true, false, "transactions"},
		{"scheduled transaction", false, true, "scheduled transactions"},
		{"both", true, true, "transactions"},
	}

	for _, aliases := range []int{0, 1, 3} {
		for _, dep := range deps {
			t.Run(fmt.Sprintf("%d aliases/%s", aliases, dep.name), func(t *testing.T) {
				database := createTestDB(t)
				svc := NewService(NewRepository(database), database)
				p := deleteFixture(t, database, svc, aliases, dep.withTxn, dep.withSch)

				err := svc.Delete(p.ID)

				if dep.wantDependents == "" {
					if err != nil {
						t.Fatalf("Delete() error = %v, want nil", err)
					}
					var nf *dberrors.NotFoundError
					if _, err := svc.GetByID(p.ID); !errors.As(err, &nf) {
						t.Errorf("GetByID after Delete error = %v, want NotFoundError", err)
					}
					if got := aliasRows(t, database, p.ID); got != 0 {
						t.Errorf("alias rows after Delete = %d, want 0", got)
					}
					return
				}

				var hd *dberrors.HasDependentsError
				if !errors.As(err, &hd) {
					t.Fatalf("Delete() error = %v, want HasDependentsError", err)
				}
				if hd.Dependents != dep.wantDependents {
					t.Errorf("Dependents = %q, want %q", hd.Dependents, dep.wantDependents)
				}
				if _, err := svc.GetByID(p.ID); err != nil {
					t.Errorf("payee should survive a refused Delete: %v", err)
				}
				if got := aliasRows(t, database, p.ID); got != aliases {
					t.Errorf("alias rows after refused Delete = %d, want %d", got, aliases)
				}
			})
		}
	}
}

// TestService_Delete_FaultRollsBack forces the payee DELETE to fail after the
// alias DELETE has run in the same transaction. The rollback must restore the
// aliases, so a failed Delete never loses them.
func TestService_Delete_FaultRollsBack(t *testing.T) {
	database := createTestDB(t)
	svc := NewService(NewRepository(database), database)
	p := deleteFixture(t, database, svc, 2, false, false)

	// Exec order in Repository.Delete: DELETE aliases (#1), DELETE payee (#2).
	err := database.WithTx(func(tx db.Queryer) error {
		return svc.InTx(&failingQueryer{inner: tx, failOn: 2}).Delete(p.ID)
	})
	if err == nil {
		t.Fatal("expected injected fault error, got nil")
	}

	if _, err := svc.GetByID(p.ID); err != nil {
		t.Errorf("payee should survive a failed Delete: %v", err)
	}
	if got := aliasRows(t, database, p.ID); got != 2 {
		t.Errorf("alias rows after failed Delete = %d, want 2", got)
	}
}

// TestService_AliasWrites_RejectMissingPayee pins the application check that
// replaces the payee_aliases FK dropped in migration 039: an alias cannot be
// created for, or moved to, a payee that does not exist.
func TestService_AliasWrites_RejectMissingPayee(t *testing.T) {
	database := createTestDB(t)
	svc := NewService(NewRepository(database), database)
	p := deleteFixture(t, database, svc, 1, false, false)
	missing := types.NewID()

	var nf *dberrors.NotFoundError
	if err := svc.CreateAlias(NewExactAlias(missing, "GHOST")); !errors.As(err, &nf) {
		t.Errorf("CreateAlias for missing payee error = %v, want NotFoundError", err)
	}

	aliases, err := svc.GetAliasesByPayee(p.ID)
	if err != nil || len(aliases) != 1 {
		t.Fatalf("GetAliasesByPayee = %v, %v; want 1 alias", aliases, err)
	}
	moved := *aliases[0]
	moved.PayeeID = missing
	if err := svc.UpdateAlias(&moved); !errors.As(err, &nf) {
		t.Errorf("UpdateAlias to missing payee error = %v, want NotFoundError", err)
	}
	if got := aliasRows(t, database, p.ID); got != 1 {
		t.Errorf("alias rows after refused UpdateAlias = %d, want 1", got)
	}

	var orphans int
	if err := database.Conn().QueryRow(`
		SELECT COUNT(*) FROM payee_aliases a
		WHERE NOT EXISTS (SELECT 1 FROM payees p WHERE p.id = a.payee_id)
	`).Scan(&orphans); err != nil {
		t.Fatalf("count orphans error = %v", err)
	}
	if orphans != 0 {
		t.Errorf("orphan alias rows = %d, want 0", orphans)
	}
}
