package transfer

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// harness bundles the transfer service under test with the two ledger services
// used to seed fixtures, plus the repositories tests poke directly.
//
// It deliberately does NOT go through internal/app: app imports internal/transfer,
// so an app import here would be a cycle. Wiring by hand also keeps the test
// honest about what transfer.NewService actually needs.
type harness struct {
	t *testing.T

	db  *db.DB
	svc *Service

	txnSvc *transaction.Service
	invSvc *investment.Service

	accountRepo  *account.Repository
	txnRepo      *transaction.Repository
	invRepo      *investment.Repository
	splitRepo    *transaction.SplitRepository
	categoryRepo *category.Repository
	securityRepo *security.Repository

	// Fixture accounts, one per type the four transfer shapes exercise.
	checking  *account.Account
	savings   *account.Account
	brokerage *account.Account
	ira       *account.Account
	hsa       *account.Account
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	database := dbtest.New(t)

	h := &harness{
		t:            t,
		db:           database,
		accountRepo:  account.NewRepository(database),
		txnRepo:      transaction.NewRepository(database),
		invRepo:      investment.NewRepository(database),
		splitRepo:    transaction.NewSplitRepository(database),
		categoryRepo: category.NewRepository(database),
		securityRepo: security.NewRepository(database),
	}

	payeeRepo := payee.NewRepository(database)
	positionRepo := investment.NewPositionRepository(database)
	lotRepo := investment.NewLotRepository(database)
	transactionLotRepo := investment.NewTransactionLotRepository(database)
	priceRepo := price.NewRepository(database)
	corporateActionRepo := investment.NewCorporateActionRepository(database)

	// Investment first, then transaction with investment as its counterpart port
	// — the same order app.NewServices now uses. Without the port a transfer LINE
	// targeting an investment account is refused.
	h.invSvc = investment.NewService(h.invRepo, h.accountRepo, positionRepo, lotRepo,
		transactionLotRepo, priceRepo, corporateActionRepo, database)
	h.txnSvc = transaction.NewService(h.txnRepo, h.splitRepo, payeeRepo, h.accountRepo,
		investment.NewCounterpartService(h.invRepo, h.accountRepo), database)

	h.svc = NewService(h.txnRepo, h.invRepo, h.splitRepo, h.accountRepo, h.categoryRepo, database)

	open := types.NewDate(2000, time.January, 1)
	h.checking = h.newAccount("Checking", account.TypeChecking, "10000.00", open)
	h.savings = h.newAccount("Savings", account.TypeSavings, "5000.00", open)
	h.brokerage = h.newAccount("Brokerage", account.TypeInvestment, "0.00", open)
	h.ira = h.newAccount("Rollover IRA", account.TypeInvestment, "0.00", open)
	h.hsa = h.newAccount("HSA", account.TypeHSAInvestment, "0.00", open)

	return h
}

func (h *harness) newAccount(name string, t account.Type, opening string, openDate types.Date) *account.Account {
	h.t.Helper()
	a := account.NewAccount(name, t, "USD", types.MustNewMoney(opening), openDate)
	if err := h.accountRepo.Create(h.t.Context(), a); err != nil {
		h.t.Fatalf("setup: create account %q: %v", name, err)
	}
	return a
}

func (h *harness) newCategory(name string, t category.Type) *category.Category {
	h.t.Helper()
	c := category.NewCategory(name, t)
	if err := h.categoryRepo.Create(h.t.Context(), c); err != nil {
		h.t.Fatalf("setup: create category %q: %v", name, err)
	}
	return c
}

// bind points the harness's fixture helpers at t, a subtest of the test that
// made the harness, and returns the function that points them back. A harness
// shared by subtests must report a setup failure through the subtest that is
// running: t.Fatalf stops the goroutine of its own test only.
func (h *harness) bind(t *testing.T) (unbind func()) {
	prev := h.t
	h.t = t
	return func() { h.t = prev }
}

// forceLegStatus writes one leg's status straight through its ledger's
// repository, the way internal/reconciliation writes reconciled. SetLegStatus
// sets only cleared and uncleared, so a test that needs a reconciled leg, or
// the half-void pair that SetLegStatus used to make, sets the status here.
func (h *harness) forceLegStatus(ledger Ledger, rowID types.ID, status transaction.Status) {
	h.t.Helper()
	if ledger == LedgerInvestment {
		invStatus, err := StatusFromRegular(status)
		if err != nil {
			h.t.Fatalf("setup: status %q on investment leg %s: %v", status, rowID, err)
		}
		if err := h.invRepo.UpdateStatus(h.t.Context(), rowID, invStatus); err != nil {
			h.t.Fatalf("setup: set investment leg %s status: %v", rowID, err)
		}
		return
	}
	if err := h.txnRepo.UpdateStatus(h.t.Context(), rowID, status); err != nil {
		h.t.Fatalf("setup: set regular leg %s status: %v", rowID, err)
	}
}

// closeAccount closes an account the way the guard matrix does: Active is the
// source of truth for IsClosed.
func (h *harness) closeAccount(a *account.Account) {
	h.t.Helper()
	a.Active = false
	if err := h.accountRepo.Update(h.t.Context(), a); err != nil {
		h.t.Fatalf("setup: close account %q: %v", a.Name, err)
	}
}

// testDate is a fixed date inside every fixture account's open window.
func testDate() types.Date { return types.NewDate(2024, time.June, 15) }

// seed creates a transfer through the service under test and returns its
// transfer_id plus both leg row IDs in (From, To) order.
//
// These used to call four different methods across two services — CreateTransfer,
// TransferCash, DepositFromAccount, TransferCashBetweenInvestments — each with a
// different argument order and result shape. That is the duplication this package
// exists to delete, so the fixtures go through the one door too.
func (h *harness) seed(from, to *account.Account, amount string, memo string, categoryID types.NullableID) (types.ID, types.ID, types.ID) {
	h.t.Helper()
	res, err := h.svc.Create(h.t.Context(), Spec{
		FromAccountID: from.ID,
		ToAccountID:   to.ID,
		Date:          testDate(),
		Amount:        types.MustNewMoney(amount),
		Memo:          memo,
		CategoryID:    categoryID,
	})
	if err != nil {
		h.t.Fatalf("seed transfer %s→%s: %v", from.Name, to.Name, err)
	}
	return res.TransferID, res.From.RowID, res.To.RowID
}

// seedRegToReg creates a bank↔bank transfer (Checking → Savings).
func (h *harness) seedRegToReg(amount string, categoryID types.NullableID) (types.ID, types.ID, types.ID) {
	h.t.Helper()
	return h.seed(h.checking, h.savings, amount, "rent reserve", categoryID)
}

// seedInvToReg creates a brokerage→checking cash transfer and returns
// transfer_id, investment leg ID, regular leg ID.
func (h *harness) seedInvToReg(amount string, categoryID types.NullableID) (types.ID, types.ID, types.ID) {
	h.t.Helper()
	return h.seed(h.brokerage, h.checking, amount, "cash sweep out", categoryID)
}

// seedRegToInv creates a checking→brokerage cash transfer and returns
// transfer_id, regular leg ID, investment leg ID.
func (h *harness) seedRegToInv(amount string, categoryID types.NullableID) (types.ID, types.ID, types.ID) {
	h.t.Helper()
	return h.seed(h.checking, h.brokerage, amount, "monthly contribution", categoryID)
}

// seedInvToInv creates a brokerage→IRA cash transfer and returns transfer_id,
// source leg ID, destination leg ID.
func (h *harness) seedInvToInv(amount string) (types.ID, types.ID, types.ID) {
	h.t.Helper()
	return h.seed(h.brokerage, h.ira, amount, "IRA rollover", types.NullableID{})
}

// seedShareTransferPair writes a transfer_shares pair straight through the
// investment repository.
//
// It bypasses investment.Service.TransferShares deliberately: the unit under
// test is Movement classification in the read model, and going through the
// service would drag in positions, lots and FIFO allocation without making the
// two rows under test any different.
func (h *harness) seedShareTransferPair() (types.ID, types.ID, types.ID) {
	h.t.Helper()

	sec := security.NewSecurity("VTI", "Vanguard Total Stock Market ETF", security.TypeETF)
	if err := h.securityRepo.Create(h.t.Context(), sec); err != nil {
		h.t.Fatalf("seed share transfer: create security: %v", err)
	}

	transferID := types.NewID()
	shares := types.MustNewQuantity("10")

	src := investment.NewTransactionWithSecurity(h.brokerage.ID, testDate(),
		investment.TransactionTypeTransferShares, types.MustNewMoney("-1500.00"), sec.ID, shares)
	src.TransferID = types.NullableID{ID: transferID, Valid: true}
	src.TransferAccountID = types.NullableID{ID: h.ira.ID, Valid: true}
	if err := h.invRepo.Create(h.t.Context(), src); err != nil {
		h.t.Fatalf("seed share transfer: create source row: %v", err)
	}

	dst := investment.NewTransactionWithSecurity(h.ira.ID, testDate(),
		investment.TransactionTypeTransferShares, types.MustNewMoney("1500.00"), sec.ID, shares)
	dst.TransferID = types.NullableID{ID: transferID, Valid: true}
	dst.TransferAccountID = types.NullableID{ID: h.brokerage.ID, Valid: true}
	if err := h.invRepo.Create(h.t.Context(), dst); err != nil {
		h.t.Fatalf("seed share transfer: create dest row: %v", err)
	}

	return transferID, src.ID, dst.ID
}

// seedSplitTransferLine creates a real multi-line split in Checking whose
// second line is a transfer line targeting Savings, and returns the minted
// transfer_id, the counterpart leg's row ID, and the parent transaction ID.
func (h *harness) seedSplitTransferLine() (types.ID, types.ID, types.ID) {
	h.t.Helper()

	salary := h.newCategory("Salary", category.TypeIncome)
	savingsCat := h.newCategory("Savings Contribution", category.TypeExpense)

	parent := transaction.NewTransaction(h.checking.ID, testDate(), types.MustNewMoney("1000.00"))
	earnings := transaction.NewSplit(parent.ID, salary.ID, types.MustNewMoney("1200.00"))
	xfer := transaction.NewSplit(parent.ID, savingsCat.ID, types.MustNewMoney("-200.00"))
	xfer.TransferAccountID = types.NullableID{ID: h.savings.ID, Valid: true}

	if err := h.txnSvc.CreateWithSplits(h.t.Context(), parent, []*transaction.Split{earnings, xfer}); err != nil {
		h.t.Fatalf("seed split transfer line: %v", err)
	}

	splits, err := h.txnSvc.GetSplits(h.t.Context(), parent.ID)
	if err != nil {
		h.t.Fatalf("seed split transfer line: GetSplits: %v", err)
	}
	for _, s := range splits {
		if s.TransferID.Valid {
			legs, err := h.txnRepo.ListByTransferID(h.t.Context(), s.TransferID.ID)
			if err != nil {
				h.t.Fatalf("seed split transfer line: list legs: %v", err)
			}
			if len(legs) == 0 {
				h.t.Fatalf("seed split transfer line: no counterpart leg minted")
			}
			return s.TransferID.ID, legs[0].ID, parent.ID
		}
	}
	h.t.Fatalf("seed split transfer line: no transfer line found among %d splits", len(splits))
	return types.ID{}, types.ID{}, types.ID{}
}
