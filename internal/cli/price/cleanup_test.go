package price

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	pricedom "github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// stubProvider is a fixed-quote price provider for the --refetch tests. It
// registers under "yahoo" so the command's default provider name resolves.
// It gives the close of the session daysBefore the requested date.
type stubProvider struct {
	price      types.Money
	daysBefore int
}

func (p stubProvider) FetchQuote(context.Context, string) (*pricedom.Quote, error) {
	return &pricedom.Quote{Price: p.price, Currency: "USD"}, nil
}
func (p stubProvider) FetchQuoteOn(_ context.Context, _ string, d types.Date) (*pricedom.Quote, error) {
	return &pricedom.Quote{Date: d.AddDays(-p.daysBefore), Price: p.price, Currency: "USD"}, nil
}
func (p stubProvider) Name() string { return "yahoo" }

// withStubProvider overrides the provider-registration hook so --refetch pulls
// from a fixed-quote stub instead of the network. Returns a cleanup func.
func withStubProvider(t *testing.T, quote types.Money) func() {
	t.Helper()
	prev := registerPriceProviders
	registerPriceProviders = func(svc *app.Services) {
		svc.Price.ProviderRegistry().Register(stubProvider{price: quote})
	}
	return func() { registerPriceProviders = prev }
}

// seedCleanupDB builds a DB whose VSIAX security has one income-only legacy
// price: a buy on 2023-06-15 (justified $71 transaction price), a reinvested
// dividend on 2023-06-22 (no auto-price under current policy), and a hand-seeded
// $60 source=transaction price on the reinvest date standing in for legacy data.
func seedCleanupDB(t *testing.T) string {
	t.Helper()
	database, dbPath := dbtest.NewFile(t, "cleanup.tdb")

	acctRepo := account.NewRepository(database)
	acct := account.NewAccount("Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := acctRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}

	secRepo := security.NewRepository(database)
	sec := security.NewSecurity("VSIAX", "Vanguard Small Cap Value", security.TypeStock)
	if err := secRepo.Create(t.Context(), sec); err != nil {
		t.Fatalf("create security: %v", err)
	}

	svc := app.NewServices(database)
	buyDate := types.NewDate(2023, time.June, 15)
	reinvestDate := types.NewDate(2023, time.June, 22)

	buyTotal := types.MustNewMoney("710.00") // 10 sh @ 71.00 → justified transaction price
	if _, err := svc.Investment.Buy(t.Context(), acct.ID, sec.ID, buyDate, types.MustNewQuantity("10"), &buyTotal, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("buy: %v", err)
	}
	rTotal := types.MustNewMoney("0.24")
	if _, err := svc.Investment.ReinvestDividend(t.Context(), acct.ID, sec.ID, reinvestDate, types.MustNewQuantity("0.004"), &rTotal, nil, ""); err != nil {
		t.Fatalf("reinvest: %v", err)
	}

	// Legacy income-only price: 0.24 / 0.004 = $60, but the real NAV was ~$71.
	priceRepo := pricedom.NewRepository(database)
	if err := priceRepo.Create(t.Context(), pricedom.NewPrice(sec.ID, reinvestDate, types.MustNewMoney("60.00"), pricedom.SourceTransaction)); err != nil {
		t.Fatalf("seed legacy price: %v", err)
	}

	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	return dbPath
}

func TestPriceCleanup_HelpListsCleanup(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := execPrice([]string{"price", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "cleanup") {
		t.Errorf("expected `price --help` to list `cleanup`; got:\n%s", stdout.String())
	}
}

func TestPriceCleanup_NoCandidates(t *testing.T) {
	// AAPL has a source=transaction price but no transactions backing it, so it
	// is not income-only and must be left alone.
	dbPath, _ := clitest.CreateTestDBWithSecurityAndPrices(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := execPrice([]string{"price", "cleanup", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price cleanup): %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(stdout.String(), "No income-only") {
		t.Errorf("expected a 'nothing to clean up' message, got:\n%s", stdout.String())
	}
}

func TestPriceCleanup_DryRunListsCandidateWithoutDeleting(t *testing.T) {
	dbPath := seedCleanupDB(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := execPrice([]string{"price", "cleanup", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price cleanup): %v\nstderr=%s", err, stderr)
	}
	out := stdout.String()
	for _, want := range []string{"VSIAX", "2023-06-22", "60.00", "1 candidate", "--confirm"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in dry-run output, got:\n%s", want, out)
		}
	}

	// Dry-run must not delete: the legacy price is still listed.
	stdout.Reset()
	if err := execPrice([]string{"price", "list", "VSIAX", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price list): %v", err)
	}
	if !strings.Contains(stdout.String(), "60.00") {
		t.Errorf("dry-run should not delete the price; expected 60.00 still listed, got:\n%s", stdout.String())
	}
}

func TestPriceCleanup_DeleteConfirm(t *testing.T) {
	dbPath := seedCleanupDB(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := execPrice([]string{"price", "cleanup", "--file", dbPath, "--confirm"}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price cleanup --confirm): %v\nstderr=%s", err, stderr)
	}
	out := stdout.String()
	for _, want := range []string{"deleted", "1 deleted"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in confirm output, got:\n%s", want, out)
		}
	}

	// The legacy $60 price is gone; the buy's $71 price survives.
	stdout.Reset()
	if err := execPrice([]string{"price", "list", "VSIAX", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price list): %v", err)
	}
	listing := stdout.String()
	if strings.Contains(listing, "60.00") {
		t.Errorf("deleted price 60.00 should be gone, got:\n%s", listing)
	}
	if !strings.Contains(listing, "71.00") {
		t.Errorf("the buy's 71.00 price should remain, got:\n%s", listing)
	}
}

func TestPriceCleanup_RefetchConfirm(t *testing.T) {
	restore := withStubProvider(t, types.MustNewMoney("70.50"))
	defer restore()

	dbPath := seedCleanupDB(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := execPrice([]string{"price", "cleanup", "--file", dbPath, "--refetch", "--confirm"}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price cleanup --refetch --confirm): %v\nstderr=%s", err, stderr)
	}
	out := stdout.String()
	for _, want := range []string{"refetched", "70.50", "1 refetched"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in refetch output, got:\n%s", want, out)
		}
	}

	// The legacy $60 price is replaced by the provider's $70.50.
	stdout.Reset()
	if err := execPrice([]string{"price", "list", "VSIAX", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price list): %v", err)
	}
	listing := stdout.String()
	if strings.Contains(listing, "60.00") {
		t.Errorf("legacy price 60.00 should be replaced, got:\n%s", listing)
	}
	if !strings.Contains(listing, "70.50") {
		t.Errorf("expected refetched 70.50 in listing, got:\n%s", listing)
	}
}

func TestPriceCleanup_TickerScoped(t *testing.T) {
	dbPath := seedCleanupDB(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := execPrice([]string{"price", "cleanup", "--file", dbPath, "--ticker", "VSIAX"}, stdout, stderr); err != nil {
		t.Fatalf("execPrice(price cleanup --ticker VSIAX): %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(stdout.String(), "VSIAX") || !strings.Contains(stdout.String(), "1 candidate") {
		t.Errorf("expected the VSIAX candidate when scoped by --ticker, got:\n%s", stdout.String())
	}
}

// openCleanup opens the file of seedCleanupDB and gives its one candidate.
func openCleanup(t *testing.T) (*db.DB, *app.Services, cleanupCandidate) {
	t.Helper()
	database, err := db.Open(t.Context(), seedCleanupDB(t))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	svc := app.NewServices(database)
	sec, err := svc.Security.Resolve(t.Context(), "VSIAX", "", "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	items, err := svc.Investment.ListIncomeOnlyTransactionPrices(t.Context(), sec.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("candidates = %d, error = %v, want 1", len(items), err)
	}
	return database, svc, cleanupCandidate{sec: sec, item: items[0]}
}

// TestApplyCleanup_FailedWriteChangesNothing: when the write for the second
// candidate fails, the row of the first one must stay as it was.
func TestApplyCleanup_FailedWriteChangesNothing(t *testing.T) {
	for _, refetch := range []bool{false, true} {
		t.Run(fmt.Sprintf("refetch=%v", refetch), func(t *testing.T) {
			defer withStubProvider(t, types.MustNewMoney("70.50"))()
			database, svc, good := openCleanup(t)

			// Neither the security nor the price of this candidate is stored.
			gone := security.NewSecurity("GONE", "Gone Inc.", security.TypeStock)
			bad := cleanupCandidate{sec: gone, item: investment.IncomeOnlyPrice{
				Price: pricedom.NewPrice(gone.ID, good.item.Price.Date, types.MustNewMoney("1"), pricedom.SourceTransaction),
			}}

			out := &bytes.Buffer{}
			opts := &priceCleanupOptions{confirm: true, refetch: refetch}
			if err := applyCleanup(t.Context(), out, io.Discard, database, svc, opts, []cleanupCandidate{good, bad}); err == nil {
				t.Fatal("applyCleanup gave no error for a row that is not stored")
			}
			if out.Len() != 0 {
				t.Errorf("output of a failed cleanup = %q, want none", out)
			}
			got, err := svc.Price.GetBySecurityAndDate(t.Context(), good.sec.ID, good.item.Price.Date)
			if err != nil {
				t.Fatalf("the first row is gone: %v", err)
			}
			if got.ID != good.item.Price.ID || !got.Price.Equal(good.item.Price.Price) || got.Source != pricedom.SourceTransaction {
				t.Errorf("the first row = %+v, want %+v", got, good.item.Price)
			}
		})
	}
}

// TestPriceCleanup_RefetchKeepsWhatItCannotReplace: a hidden security takes no
// new price, and a quote can be too small to store. Such a row is kept with the
// reason, and does not stop the cleanup of the other rows.
func TestPriceCleanup_RefetchKeepsWhatItCannotReplace(t *testing.T) {
	for _, tc := range []struct {
		name, quote, reason string
		hide                bool
	}{
		{"hidden security", "70.50", "hidden", true},
		{"quote that rounds to zero", "0.000000001", "invalid quote", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer withStubProvider(t, types.MustNewMoney(tc.quote))()
			database, svc, c := openCleanup(t)
			if tc.hide {
				// Only a security with no open position can be hidden.
				total := types.MustNewMoney("700")
				accounts, err := svc.Account.List(t.Context(), true)
				if err != nil || len(accounts) != 1 {
					t.Fatalf("accounts = %d, error = %v, want 1", len(accounts), err)
				}
				if _, err := svc.Investment.Sell(t.Context(), accounts[0].ID, c.sec.ID, types.NewDate(2023, time.July, 3), types.MustNewQuantity("10.004"), &total, nil, types.ZeroMoney, "", nil); err != nil {
					t.Fatalf("sell: %v", err)
				}
				if err := svc.Security.Hide(t.Context(), c.sec.ID); err != nil {
					t.Fatalf("hide: %v", err)
				}
				c.sec.Hidden = true
				plan := &bytes.Buffer{}
				printCleanupPlan(plan, []cleanupCandidate{c}, true)
				if !strings.Contains(plan.String(), "keep (hidden") {
					t.Errorf("plan = %q, want the row kept", plan)
				}
			}
			out := &bytes.Buffer{}
			opts := &priceCleanupOptions{confirm: true, refetch: true}
			if err := applyCleanup(t.Context(), out, io.Discard, database, svc, opts, []cleanupCandidate{c}); err != nil {
				t.Fatalf("applyCleanup: %v", err)
			}
			if !strings.Contains(out.String(), tc.reason) || !strings.Contains(out.String(), "0 refetched, 1 kept") {
				t.Errorf("output = %q, want the row kept because of %q", out, tc.reason)
			}
		})
	}
}

// TestPriceCleanup_RefetchOfAnEarlierSession: the provider gives the close of
// an earlier session. For a date that is over there was no session (a weekend
// or a holiday), so that close replaces the row. For today a session can still
// close: the row is kept, and nothing is written or backed up.
func TestPriceCleanup_RefetchOfAnEarlierSession(t *testing.T) {
	for _, tc := range []struct {
		name        string
		date        types.Date
		wantReplace bool
	}{
		{"date with no session", types.NewDate(2023, time.June, 25), true}, // a Sunday
		{"today", types.Today(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := registerPriceProviders
			defer func() { registerPriceProviders = prev }()
			registerPriceProviders = func(svc *app.Services) {
				svc.Price.ProviderRegistry().Register(stubProvider{price: types.MustNewMoney("70.50"), daysBefore: 2})
			}
			database, svc, c := openCleanup(t)
			c.item.Price = pricedom.NewPrice(c.sec.ID, tc.date, types.MustNewMoney("60"), pricedom.SourceTransaction)
			if err := pricedom.NewRepository(database).Create(t.Context(), c.item.Price); err != nil {
				t.Fatalf("seed: %v", err)
			}

			plan := &bytes.Buffer{}
			printCleanupPlan(plan, []cleanupCandidate{c}, true)
			if warned := strings.Contains(plan.String(), "kept if its session has not closed"); warned == tc.wantReplace {
				t.Errorf("plan = %q, want the warning: %v", plan, !tc.wantReplace)
			}

			path := database.Path()
			out := &bytes.Buffer{}
			opts := &priceCleanupOptions{confirm: true, refetch: true}
			if err := applyCleanup(t.Context(), out, io.Discard, database, svc, opts, []cleanupCandidate{c}); err != nil {
				t.Fatalf("applyCleanup: %v", err)
			}
			wantPrice, wantSource, wantOut := "60", pricedom.SourceTransaction, "0 refetched, 1 kept"
			if tc.wantReplace {
				wantPrice, wantSource, wantOut = "70.5", pricedom.SourceAPI, "1 refetched, 0 kept"
			}
			if !strings.Contains(out.String(), wantOut) {
				t.Errorf("output = %q, want %q", out, wantOut)
			}
			backups, err := backup.ListBackups(path)
			if err != nil {
				t.Fatalf("list backups: %v", err)
			}
			if got := len(backups) > 0; got != tc.wantReplace {
				t.Errorf("a backup was made: %v, want %v", got, tc.wantReplace)
			}

			_ = database.Close() // the backup of a write closed it before
			reopened, err := db.Open(t.Context(), path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer reopened.Close()
			got, err := app.NewServices(reopened).Price.GetBySecurityAndDate(t.Context(), c.sec.ID, tc.date)
			if err != nil {
				t.Fatalf("read the row: %v", err)
			}
			if got.Price.String() != wantPrice || got.Source != wantSource {
				t.Errorf("row = %s %s, want %s %s", got.Price, got.Source, wantPrice, wantSource)
			}
		})
	}
}
