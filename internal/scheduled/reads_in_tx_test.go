package scheduled

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestScheduleWrites_ReadInTheWriteTransaction runs each write that advances a
// schedule while another transaction posts the same schedule (ARCH-03). The
// write must act on the schedule as that transaction left it. Each one read
// the schedule before its own transaction, so it posted the same occurrence a
// second time, or lost the advance of the other post.
func TestScheduleWrites_ReadInTheWriteTransaction(t *testing.T) {
	t.Parallel()
	start := types.NewDate(2024, time.January, 15)
	february, march := types.NewDate(2024, time.February, 15), types.NewDate(2024, time.March, 15)
	for _, tc := range []struct {
		name  string
		write func(svc *Service, st *Transaction) error
		dates []types.Date // the rows after the write
	}{
		{"Post", func(svc *Service, st *Transaction) error {
			_, err := svc.Post(t.Context(), st.ID, nil)
			return err
		}, []types.Date{start, february}},
		{"PostWithEdits", func(svc *Service, st *Transaction) error {
			_, err := svc.PostWithEdits(t.Context(), st.ID, transaction.NewTransaction(st.AccountID, february, types.MustNewMoney("-20.00")), nil)
			return err
		}, []types.Date{start, february}},
		{"Skip", func(svc *Service, st *Transaction) error {
			return svc.Skip(t.Context(), st.ID)
		}, []types.Date{start}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, accounts, _, _ := createTestScheduledTransactionService(t)
			acct := createTestAccountForScheduled(t, accounts, "Fictional Checking")
			st := NewTransactionWithAmount(acct.ID, FrequencyMonthly, start, types.MustNewMoney("-20.00"))
			if err := svc.Create(t.Context(), st); err != nil {
				t.Fatal(err)
			}

			if err := dbtest.RunBehindOpenTx(t, svc.db, func(tx db.Queryer) error {
				_, err := svc.InTx(tx).Post(t.Context(), st.ID, nil)
				return err
			}, func() error { return tc.write(svc, st) }); err != nil {
				t.Fatalf("%s() = %v", tc.name, err)
			}

			got, err := svc.GetByID(t.Context(), st.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !got.NextDate.Equal(march) {
				t.Errorf("next date = %s, want %s: both advances must count", got.NextDate, march)
			}
			assertRowDates(t, svc, acct.ID, tc.dates)
		})
	}
}

// TestAutoPost_ReadsTheScheduleInTheWriteTransaction runs AutoPost while
// another transaction posts, deletes, or turns off the auto-post of the one due
// schedule, or skips it and closes its account. The list of due schedules is
// read before, and names it; AutoPost must then post nothing for it, and report
// nothing.
func TestAutoPost_ReadsTheScheduleInTheWriteTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(b *Service, st *Transaction) error
		rows   int
	}{
		{"posted", func(b *Service, st *Transaction) error {
			_, err := b.AutoPost(t.Context())
			return err
		}, 1},
		{"deleted", func(b *Service, st *Transaction) error { return b.Delete(t.Context(), st.ID) }, 0},
		{"auto-post off", func(b *Service, st *Transaction) error {
			off := st.Clone()
			off.SetAutoPost(false)
			return b.Update(t.Context(), off)
		}, 0},
		// Not due now, so the closed account is no reason to report a skip.
		{"skipped, account closed", func(b *Service, st *Transaction) error {
			if err := b.Skip(t.Context(), st.ID); err != nil {
				return err
			}
			acct, err := b.accountRepo.GetByID(t.Context(), st.AccountID)
			if err != nil {
				return err
			}
			acct.Close(types.Today())
			return b.accountRepo.Update(t.Context(), acct)
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, accounts, _, _ := createTestScheduledTransactionService(t)
			acct := createTestAccountForScheduled(t, accounts, "Fictional Checking")
			today := types.Today()
			st := NewTransactionWithAmount(acct.ID, FrequencyMonthly, today, types.MustNewMoney("-20.00"))
			st.SetAutoPost(true)
			if err := svc.Create(t.Context(), st); err != nil {
				t.Fatal(err)
			}

			var summary *AutoPostSummary
			if err := dbtest.RunBehindOpenTx(t, svc.db, func(tx db.Queryer) error {
				return tc.change(svc.InTx(tx), st)
			}, func() error {
				var err error
				summary, err = svc.AutoPost(t.Context())
				return err
			}); err != nil {
				t.Fatalf("AutoPost() = %v", err)
			}
			if summary.PostedCount != 0 || summary.SkippedCount != 0 || len(summary.Results) != 0 {
				t.Errorf("summary = %+v, want nothing posted or skipped", *summary)
			}
			var dates []types.Date
			for range tc.rows {
				dates = append(dates, today)
			}
			assertRowDates(t, svc, acct.ID, dates)
		})
	}
}

// TestHealTransferCategories_RunsInOneTransaction: the heal waits for an open
// transaction before it reads, so it does not write back a stale schedule.
func TestHealTransferCategories_RunsInOneTransaction(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := createTestScheduledTransactionService(t)
	if err := dbtest.RunBehindOpenTx(t, svc.db, func(db.Queryer) error { return nil }, func() error {
		_, err := svc.HealTransferCategories(t.Context())
		return err
	}); err != nil {
		t.Fatalf("HealTransferCategories() = %v", err)
	}
}

// assertRowDates checks the dates of the account's rows, in any order.
func assertRowDates(t *testing.T, svc *Service, acctID types.ID, want []types.Date) {
	t.Helper()
	rows, err := svc.txnRepo.ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, d := range want {
		count[d.String()]++
	}
	for _, r := range rows {
		count[r.Date.String()]--
	}
	for d, n := range count {
		if n != 0 {
			t.Errorf("%d too few rows on %s; rows: %d, want %d", n, d, len(rows), len(want))
		}
	}
}
