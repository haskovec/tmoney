package tui

import (
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// Reopening an account from the menu while its investment register is on
// screen must unfreeze that register, so Enter edits the row again.
func TestReopenAccount_UnfreezesInvestmentRegister(t *testing.T) {
	a := NewApp(dbtest.New(t), nil)
	a.width, a.height = 120, 40

	acct := account.NewAccount("Northwind Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	if err := a.services.Account.Close(t.Context(), acct.ID, types.Today()); err != nil {
		t.Fatal(err)
	}

	runCmd(t, a, a.loadSidebarData(), 1)
	if !a.sidebar.SetCursorToAccount(acct.ID) || !a.sidebar.Select() {
		t.Fatal("account not in the sidebar")
	}
	a.switchView(ViewInvestmentRegister)
	runCmd(t, a, a.investmentRegister.load(a.investmentRegisterDeps(), acct.ID), 1)
	if !a.investmentRegister.data.account.IsClosed() {
		t.Fatal("setup: register should show the account as closed")
	}

	_, cmd := a.handleMenuAction(widget.MenuActionReopenAccount, "")
	runCmd(t, a, cmd, 3)

	if a.investmentRegister.data.account.IsClosed() {
		t.Error("register still holds the account as closed after reopen")
	}
}

// The dialog names what keeps the account open. For a brokerage that still
// holds shares, "the balance must be zero" is wrong: its cash can be zero.
func TestCloseAccountErrorMessage_NamesTheCause(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&account.HasBalanceError{Balance: types.MustNewMoney("5")}, "Cannot close: the account balance must be zero."},
		{&account.HasBalanceError{HoldsShares: true, InvestmentCash: true}, "Cannot close: the account still holds shares."},
		{&account.HasBalanceError{Balance: types.MustNewMoney("5"), HoldsShares: true, InvestmentCash: true}, "Cannot close: the account still holds shares and cash of $5.00."},
		{&account.HasBalanceError{Balance: types.MustNewMoney("5"), InvestmentCash: true}, "Cannot close: the account has cash of $5.00. Move the cash out first."},
		{&account.HasBalanceError{Balance: types.MustNewMoney("-40"), RegisterRows: true}, "Cannot close: the account has register transactions that total -$40.00. Delete or move them first."},
	}
	for _, tc := range cases {
		if got := closeAccountErrorMessage(tc.err, ""); got != tc.want {
			t.Errorf("closeAccountErrorMessage(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
