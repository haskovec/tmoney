package transaction

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// ledgerRows renders every row of the accounts with the fields that
// MarkImportMatch may change and those that it must not, and the splits of
// parentID, so a test can compare a whole ledger before and after.
func ledgerRows(t *testing.T, svc *Service, parentID types.ID, accountIDs ...types.ID) map[types.ID]string {
	t.Helper()
	rows := map[types.ID]string{}
	for _, acctID := range accountIDs {
		txns, err := svc.ListByAccount(t.Context(), acctID)
		if err != nil {
			t.Fatalf("ListByAccount: %v", err)
		}
		for _, txn := range txns {
			rows[txn.ID] = fmt.Sprintf("acct=%s date=%s amount=%s status=%s ref=%v/%q memo=%q category=%v transfer=%v/%v/%v",
				txn.AccountID, txn.Date, txn.Amount, txn.Status, txn.BankReferenceID.Valid, txn.BankReferenceID.String,
				txn.Memo.String, txn.CategoryID, txn.TransferID.Valid, txn.TransferID.ID, txn.TransferAccountID.ID)
		}
	}
	splits, err := svc.GetSplits(t.Context(), parentID)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	var b strings.Builder
	for _, s := range splits {
		fmt.Fprintf(&b, "split %s amount=%s category=%s target=%v transfer=%v\n", s.ID, s.Amount, s.CategoryID, s.TransferAccountID, s.TransferID)
	}
	rows[types.NilID] = b.String()
	return rows
}

// TestMarkImportMatch checks the whole space of the rows that an import can
// match (HIGH-33): a plain row, a leg of a whole transfer, a split parent with
// a transfer line and the counterpart of that line; each status; with and
// without a bank reference ID on file; and with and without one in the file.
//
// An uncleared row must become cleared, and a row with no bank reference ID
// must get the file's. A void or a reconciled row must stay as it is. The
// result must be true exactly when the row changed, and no other row or split
// may change: the other leg of a transfer keeps its own status, and the link
// stays. A row in a closed account is refused when it must change, and left
// alone with no error when it need not.
func TestMarkImportMatch(t *testing.T) {
	type shape string
	const (
		plain       shape = "plain"
		leg         shape = "transfer leg"
		parent      shape = "split parent"
		counterpart shape = "line counterpart"
	)
	statuses := []Status{StatusUncleared, StatusCleared, StatusReconciled, StatusVoid}
	sawChanged, sawUnchanged := 0, 0
	for _, sh := range []shape{plain, leg, parent, counterpart} {
		for _, status := range statuses {
			if status == StatusVoid && sh != plain {
				continue // only a plain row can be void with its splits and link whole
			}
			for _, onFile := range []string{"", "FIT-OLD"} {
				for _, inFile := range []string{"", "FIT-NEW"} {
					for _, closed := range []bool{false, true} {
						name := fmt.Sprintf("%s/%s/onFile=%q/inFile=%q/closed=%v", sh, status, onFile, inFile, closed)
						t.Run(name, func(t *testing.T) {
							f := setupBankXfer(t)
							svc := f.svc
							parentRow, err := svc.GetByID(t.Context(), f.parentID)
							if err != nil {
								t.Fatal(err)
							}
							checkingID := parentRow.AccountID

							// A plain row, and a whole transfer from Checking to Savings.
							plainRow := NewTransaction(checkingID, types.Today(), types.MustNewMoney("-7.00"))
							if err := svc.Create(t.Context(), plainRow); err != nil {
								t.Fatal(err)
							}
							xfer := types.NewID()
							legOut := NewTransaction(checkingID, types.Today(), types.MustNewMoney("-25.00"))
							legOut.SetTransfer(xfer, f.savingsID)
							legIn := NewTransaction(f.savingsID, types.Today(), types.MustNewMoney("25.00"))
							legIn.SetTransfer(xfer, checkingID)
							for _, l := range []*Transaction{legOut, legIn} {
								if err := svc.txnRepo.Create(t.Context(), l); err != nil {
									t.Fatal(err)
								}
							}

							targetID := map[shape]types.ID{plain: plainRow.ID, leg: legOut.ID, parent: f.parentID, counterpart: f.counterpartID}[sh]
							target, err := svc.txnRepo.GetByID(t.Context(), targetID)
							if err != nil {
								t.Fatal(err)
							}
							if onFile != "" {
								target.SetBankReferenceID(onFile)
								if err := svc.txnRepo.Update(t.Context(), target); err != nil {
									t.Fatalf("set the bank reference ID on file: %v", err)
								}
							}
							if err := svc.txnRepo.UpdateStatus(t.Context(), targetID, status); err != nil {
								t.Fatal(err)
							}
							if closed {
								acct, err := f.accountRepo.GetByID(t.Context(), target.AccountID)
								if err != nil {
									t.Fatal(err)
								}
								closeTestAccount(t, f.accountRepo, acct)
							}

							before := ledgerRows(t, svc, f.parentID, checkingID, f.savingsID)
							changed, err := svc.MarkImportMatch(t.Context(), targetID, inFile)

							locked := status == StatusVoid || status == StatusReconciled
							wantStatus := status
							if !locked && status == StatusUncleared {
								wantStatus = StatusCleared
							}
							wantRef := onFile
							if !locked && onFile == "" && inFile != "" {
								wantRef = inFile
							}
							wantChanged := wantStatus != status || wantRef != onFile

							after := ledgerRows(t, svc, f.parentID, checkingID, f.savingsID)
							if closed && wantChanged {
								if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
									t.Fatalf("MarkImportMatch in a closed account = %v, %v; want an AccountClosedError", changed, err)
								}
								if changed {
									t.Error("a refused mark reported a change")
								}
								wantStatus, wantRef, wantChanged = status, onFile, false
							} else {
								if err != nil {
									t.Fatalf("MarkImportMatch: %v", err)
								}
								if changed != wantChanged {
									t.Errorf("changed = %v, want %v", changed, wantChanged)
								}
							}
							if wantChanged {
								sawChanged++
							} else {
								sawUnchanged++
							}

							got, err := svc.GetByID(t.Context(), targetID)
							if err != nil {
								t.Fatal(err)
							}
							if got.Status != wantStatus || got.BankReferenceID.String != wantRef || got.BankReferenceID.Valid != (wantRef != "") {
								t.Errorf("row after = status %s, ref %v; want status %s, ref %q", got.Status, got.BankReferenceID, wantStatus, wantRef)
							}
							// Every other row and split, and every other field of the row, as before.
							for id, row := range before {
								if id == targetID {
									continue
								}
								if after[id] != row {
									t.Errorf("another row changed:\nbefore %s\nafter  %s", row, after[id])
								}
							}
							if len(after) != len(before) {
								t.Errorf("rows after = %d, want %d", len(after), len(before))
							}
							wantTarget := strings.Replace(before[targetID], fmt.Sprintf("status=%s ", status), fmt.Sprintf("status=%s ", wantStatus), 1)
							wantTarget = strings.Replace(wantTarget, fmt.Sprintf("ref=%v/%q", onFile != "", onFile), fmt.Sprintf("ref=%v/%q", wantRef != "", wantRef), 1)
							if after[targetID] != wantTarget {
								t.Errorf("the row changed in another field:\nwant %s\ngot  %s", wantTarget, after[targetID])
							}
						})
					}
				}
			}
		}
	}
	if sawChanged == 0 || sawUnchanged == 0 {
		t.Errorf("cases: %d changed, %d unchanged; want both", sawChanged, sawUnchanged)
	}
}

// TestMarkImportMatch_NotFound: a row that is no longer on file is an error.
func TestMarkImportMatch_NotFound(t *testing.T) {
	svc, _ := createTestTransactionService(t)
	if changed, err := svc.MarkImportMatch(t.Context(), types.NewID(), "FIT"); err == nil || changed {
		t.Fatalf("MarkImportMatch of no row = %v, %v; want an error", changed, err)
	}
}
