package transfer_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/transaction"
	xfer "github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

func TestTransferEdit_RefusesTransferLineSplit(t *testing.T) {
	dbPath, checking, brokerage, _, _ := clitest.SetupTransferDispatchAccounts(t)

	var invLegID types.ID
	func() {
		svc := clitest.OpenSvc(t, dbPath)
		parent := transaction.NewTransaction(checking.ID, types.Today(), types.MustNewMoney("-200.00"))
		line := transaction.NewSplit(parent.ID, types.NilID, types.MustNewMoney("-200.00"))
		line.TransferAccountID = types.NullableID{ID: brokerage.ID, Valid: true}
		if err := svc.Transaction.CreateWithSplits(t.Context(), parent, []*transaction.Split{line}); err != nil {
			t.Fatalf("CreateWithSplits: %v", err)
		}
		invLegID = clitest.FindInvestmentLegForTest(t, svc, brokerage.ID)
	}()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"transfer", "edit", "--file", dbPath, "--txn-id", invLegID.String(), "--amount", "100.00"}, stdout, stderr)
	if err == nil {
		t.Fatal("transfer edit on a transfer-line split should refuse")
	}
	if !strings.Contains(err.Error(), "multi-line split") {
		t.Errorf("expected 'multi-line split' refusal, got: %v", err)
	}
}

// TestTransferEdit_StatusSetsTheNamedLegOnly checks that `transfer edit`
// changes only the status of the leg that --txn-id names, and that an edit
// without --status keeps both legs' statuses. Each side of a transfer clears
// on its own; the command used to write the From leg's status to both legs, so
// a memo edit cleared or un-cleared the To side.
func TestTransferEdit_StatusSetsTheNamedLegOnly(t *testing.T) {
	dbPath, checking, savings := clitest.SetupTransferAccounts(t)
	svc := clitest.OpenSvc(t, dbPath)

	for _, named := range []string{"from", "to"} {
		for _, flag := range []string{"", "cleared", "uncleared"} {
			t.Run(named+"/"+flag, func(t *testing.T) {
				// Start half cleared: the From side cleared, the To side not.
				res, err := svc.Transfer.Create(t.Context(), xfer.Spec{
					FromAccountID: checking.ID, ToAccountID: savings.ID,
					Date: types.Today(), Amount: types.MustNewMoney("80.00"),
				})
				if err != nil {
					t.Fatalf("setup: Create: %v", err)
				}
				if _, err := svc.Transfer.SetLegStatus(t.Context(), res.From.RowID, transaction.StatusCleared); err != nil {
					t.Fatalf("setup: SetLegStatus: %v", err)
				}
				wantFrom, wantTo := transaction.StatusCleared, transaction.StatusUncleared

				legID := res.From.RowID
				if named == "to" {
					legID = res.To.RowID
				}
				args := []string{"transfer", "edit", "--file", dbPath, "--txn-id", legID.String(), "--memo", "edited"}
				if flag != "" {
					args = append(args, "--status", flag)
					if named == "from" {
						wantFrom = transaction.Status(flag)
					} else {
						wantTo = transaction.Status(flag)
					}
				}

				stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
				if err := cli.ExecuteWith(args, stdout, stderr); err != nil {
					t.Fatalf("transfer edit: %v (stderr %q)", err, stderr.String())
				}

				got, err := svc.Transfer.Get(t.Context(), res.TransferID)
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				if got.From.Status != wantFrom || got.To.Status != wantTo {
					t.Errorf("legs = %s/%s, want %s/%s", got.From.Status, got.To.Status, wantFrom, wantTo)
				}
				// The output reports the status of the leg the command named.
				wantShown := wantFrom
				if named == "to" {
					wantShown = wantTo
				}
				if want := "Status:   " + string(wantShown); !strings.Contains(stdout.String(), want) {
					t.Errorf("output does not contain %q:\n%s", want, stdout.String())
				}
			})
		}
	}
}
