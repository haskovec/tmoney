package app

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// TestHideSecurity_SeesABuyMadeMeanwhile: Hide refuses a security that another
// transaction bought while Hide ran, in an account with lots and in one
// without (ARCH-03). Its checks read before its write, in no transaction, so
// it hid a security that an account holds.
func TestHideSecurity_SeesABuyMadeMeanwhile(t *testing.T) {
	for _, trackLots := range []bool{true, false} {
		t.Run(fmt.Sprintf("trackLots=%v", trackLots), func(t *testing.T) {
			e := newCloseEnvWithOpening(t, trackLots, "500")
			err := dbtest.RunBehindOpenTx(t, e.db, func(tx db.Queryer) error {
				total := types.MustNewMoney("500.00")
				_, err := e.svc.Investment.InTx(tx).Buy(t.Context(), e.acct.ID, e.secID, types.NewDate(2024, time.February, 1),
					types.MustNewQuantity("5"), &total, nil, types.ZeroMoney, "")
				return err
			}, func() error { return e.svc.Security.Hide(t.Context(), e.secID) })
			if _, ok := errors.AsType[*security.HasOpenPositionsError](err); !ok {
				t.Fatalf("Hide() = %v (%T), want *security.HasOpenPositionsError", err, err)
			}
			sec, err := e.svc.Security.GetByID(t.Context(), e.secID)
			if err != nil {
				t.Fatal(err)
			}
			if sec.Hidden {
				t.Error("the security is hidden, and an account holds it")
			}
		})
	}
}
