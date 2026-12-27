package price

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// TestPriceWrites_SeeASecurityHiddenMeanwhile: a price add and a price edit
// refuse a security that another transaction hid while they ran (ARCH-03).
// They read the security before their transaction, so they wrote the price.
func TestPriceWrites_SeeASecurityHiddenMeanwhile(t *testing.T) {
	t.Parallel()
	jan, feb := types.NewDate(2024, time.January, 2), types.NewDate(2024, time.February, 2)
	for _, tc := range []struct {
		name  string
		write func(svc *Service, stored *Price) error
	}{
		{"AddPrice", func(svc *Service, stored *Price) error {
			return svc.AddPrice(t.Context(), NewPrice(stored.SecurityID, feb, types.MustNewMoney("12.00"), SourceManual))
		}},
		{"EditPrice", func(svc *Service, stored *Price) error {
			edited := *stored
			edited.Price = types.MustNewMoney("12.00")
			return svc.EditPrice(t.Context(), &edited)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := dbtest.New(t)
			secRepo := security.NewRepository(database)
			svc := NewService(NewRepository(database), secRepo, database)
			sec := security.NewSecurity("FICT", "Fictional Industries", security.TypeStock)
			if err := secRepo.Create(t.Context(), sec); err != nil {
				t.Fatal(err)
			}
			stored := NewPrice(sec.ID, jan, types.MustNewMoney("10.00"), SourceManual)
			if err := svc.AddPrice(t.Context(), stored); err != nil {
				t.Fatal(err)
			}

			err := dbtest.RunBehindOpenTx(t, database, func(tx db.Queryer) error {
				hidden := *sec
				hidden.Hide()
				return secRepo.WithTx(tx).Update(t.Context(), &hidden)
			}, func() error { return tc.write(svc, stored) })
			if _, ok := errors.AsType[*HiddenSecurityError](err); !ok {
				t.Fatalf("%s() = %v (%T), want *HiddenSecurityError", tc.name, err, err)
			}
			history, err := svc.GetPriceHistory(t.Context(), sec.ID, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(history) != 1 || !history[0].Price.Equal(stored.Price) {
				t.Errorf("the refused write changed the prices: %+v", history)
			}
		})
	}
}
