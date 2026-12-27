package transfer

import (
	"cmp"
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Edit is the mutable field set of an existing transfer. Accounts are absent
// deliberately: an Edit never moves a transfer between accounts.
//
// Delete + Create is the correct way to re-account a transfer — it is
// observable and undoable as two steps. A silent re-account would have to reason
// about opening dates and closed state across four accounts at once. That is
// the complexity UpdateTransferShares carries: before it may reverse anything it
// must prove the pair intact, check four accounts, and heal four
// account/security pairs.
// investment.UpdateTransferCash's signature accepts new account IDs, so the
// capability exists in the service layer today even though no front end can
// reach it.
//
// The two legs have a status each, because each side clears on its own: your
// bank posting the transfer says nothing about the other account's bank.
// FromStatus and ToStatus set one leg each, and an empty one keeps that leg's
// status. A single status for the pair wrote the From leg's status over the To
// leg on every edit, which cleared or un-cleared a side nobody touched.
type Edit struct {
	Date       types.Date
	Amount     types.Money // positive magnitude
	Memo       string
	CategoryID types.NullableID
	FromStatus transaction.Status
	ToStatus   transaction.Status
}

// Update rewrites both legs of an existing transfer in place.
//
// In place matters. investment.Service.UpdateTransferCash deletes both legs and
// recreates them under a BRAND-NEW transfer_id, so anything referencing the old
// id is silently orphaned, and the TUI's post-save cursor restore stashes a row
// ID that the update just deleted.
func (s *Service) Update(ctx context.Context, transferID types.ID, edit Edit) (*Result, error) {
	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		// The read happens INSIDE the transaction. The reconciled and void
		// guards this adds for investment-involving transfers have no backstop
		// underneath them — UpdateTransferCash has none — so a read-then-write
		// across the transaction boundary would be a genuine TOCTOU on a rule
		// nothing else enforces.
		before, err := b.Get(ctx, transferID)
		if err != nil {
			return err
		}
		if err := checkMutable(before); err != nil {
			return err
		}

		// checkMutable passed, so each leg's own status is cleared or
		// uncleared, and keeping it is always valid.
		fromStatus := cmp.Or(edit.FromStatus, before.From.Status)
		toStatus := cmp.Or(edit.ToStatus, before.To.Status)
		spec := Spec{
			FromAccountID: before.From.AccountID,
			ToAccountID:   before.To.AccountID,
			Date:          edit.Date,
			Amount:        edit.Amount,
			Memo:          edit.Memo,
			CategoryID:    edit.CategoryID,
			Status:        fromStatus,
		}

		// guardSpec checks the From leg's status as its last step; the To
		// leg's status is checked here, after it.
		from, to, err := b.guardSpec(ctx, spec, guardWrite)
		if err != nil {
			return err
		}
		if err := checkLegStatus(toStatus); err != nil {
			return err
		}
		plans := planLegs(from, to, spec, transferID)
		plans[1].status = toStatus

		// Plans are ordered (From, To) and so are the legs, so each plan lands
		// on the leg it describes.
		if err := b.updateLeg(ctx, before.From, plans[0]); err != nil {
			return err
		}
		if err := b.updateLeg(ctx, before.To, plans[1]); err != nil {
			return err
		}

		res = &Result{
			TransferID: transferID,
			Kind:       ClassifyKind(from.Type, to.Type),
			From:       LegRef{Ledger: before.From.Ledger, RowID: before.From.RowID, AccountID: before.From.AccountID},
			To:         LegRef{Ledger: before.To.Ledger, RowID: before.To.RowID, AccountID: before.To.AccountID},
			Before:     before,
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// Revert writes back a transfer as it was before an edit: the undo of Update.
// before is the snapshot that Update returned as Result.Before.
//
// Each leg gets back its own date, memo, category and status. Update writes
// one date and one memo onto both legs, but the legs of a linked pair
// (LinkExisting) can have had their own, and a second Update could not give
// them back.
//
// It runs the checks of Update but those that guardRestore leaves out: the
// transfer was as before says, so the undo must be able to write it back, or
// it stays on top of the undo stack and stops every undo under it.
func (s *Service) Revert(ctx context.Context, before *Transfer) (*Result, error) {
	if before == nil {
		return nil, &InvalidSnapshotError{Reason: "no snapshot was given"}
	}
	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		current, err := b.Get(ctx, before.TransferID)
		if err != nil {
			return err
		}
		if err := checkMutable(current); err != nil {
			return err
		}
		if current.From.RowID != before.From.RowID || current.To.RowID != before.To.RowID {
			return &InvalidSnapshotError{Reason: "the snapshot names other rows than the transfer has"}
		}
		// Update never moves a transfer between accounts, so the accounts are
		// the same too. guardSpec checks the accounts of the snapshot, and the
		// write goes to the current legs: they must be the same accounts.
		if current.From.AccountID != before.From.AccountID || current.To.AccountID != before.To.AccountID {
			return &InvalidSnapshotError{Reason: "the snapshot names other accounts than the transfer has"}
		}
		spec := restoreSpec(before)
		from, to, err := b.guardSpec(ctx, spec, guardRestore)
		if err != nil {
			return err
		}
		plans, err := planRestoredLegs(from, to, spec, before)
		if err != nil {
			return err
		}
		for i, leg := range current.Legs() {
			if err := b.updateLeg(ctx, leg, plans[i]); err != nil {
				return err
			}
		}
		res = resultFrom(current)
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// SetLegStatus sets the status of ONE leg, leaving the other alone.
//
// This is what the register's cleared toggle needs: clearing your side of a
// transfer says your bank has posted it, which is independent of whether the
// other account's side has. The toggle reaches transaction.Service.Update today,
// which rewrites the whole row and has no transfer-aware path at all.
//
// The status must be cleared or uncleared (checkLegStatus). A voided transfer
// is refused: a void leg given a live status is a $0 transfer, and a live leg
// beside a void one is half a transfer.
//
// Reconciled legs are refused, but a reconciled leg on the OTHER side does not
// block this one — the two sides reconcile independently. A closed account
// works the same way: this leg's account must be open, the other side's need
// not be, because only this leg's row changes. A transfer to an account that
// was then closed must still clear on the open side, or the open account could
// not be reconciled.
//
// The counterpart of a transfer line inside a split is a leg too: it is a row
// of its own account, and its status is its own (the line's side has the
// status of the parent row). So it clears as any other leg does. The other
// verbs refuse a split line (SplitLineError), because they change the line,
// which only the parent's splits can do. A status write changes only the
// counterpart's row. Before this, the register's cleared toggle refused the
// counterpart, so the account that holds it could not mark it cleared.
func (s *Service) SetLegStatus(ctx context.Context, legRowID types.ID, status transaction.Status) (*Result, error) {
	if err := checkLegStatus(status); err != nil {
		return nil, err
	}

	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		before, err := b.Resolve(ctx, legRowID)
		if err != nil {
			return err
		}
		if before.Movement == MovementShares {
			return &ShareTransferError{TransferID: before.TransferID}
		}

		var target Leg
		found := false
		for _, leg := range before.Legs() {
			if leg.RowID == legRowID {
				target, found = leg, true
				break
			}
		}
		if !found {
			return fmt.Errorf("leg %s not found on transfer %s", legRowID.String(), before.TransferID.String())
		}
		if target.Ledger == LedgerSplit {
			// The line's side has the parent's status, which is the parent
			// row's own. Resolve reads only ledger rows, so this guard only
			// keeps a split row from ever getting a status write.
			return &SplitLineError{TransferID: before.TransferID, ParentID: before.ParentTransactionID}
		}
		if target.Status == transaction.StatusReconciled {
			return &ReconciledLegError{TransferID: before.TransferID, RowID: target.RowID}
		}
		if err := checkNoVoidLeg(before); err != nil {
			return err
		}
		if err := checkOpen(before.accountOf(target)); err != nil {
			return err
		}

		if err := b.setLegStatus(ctx, target, status); err != nil {
			return err
		}
		res = resultFrom(before)
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// Void zeroes both legs of a transfer while keeping the rows, so the transfer
// stays visible in the register as a voided entry and can be restored. Each
// leg's memo becomes transaction.VoidMemo, as VoidTransaction does for a plain
// row. The result's Before has the memo that each leg had, which Restore writes
// back.
//
// Only bank↔bank transfers can be voided: investment_transactions' status CHECK
// has no `void` value. The refusal is typed, replacing the misleading "expected 2
// transactions for transfer, found 1" a user gets today when voiding the bank leg
// of an inv↔reg transfer. A transfer with a closed account on either side is
// refused (checkMutable), because the void changes both accounts' balances.
func (s *Service) Void(ctx context.Context, transferID types.ID) (*Result, error) {
	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		before, err := b.Get(ctx, transferID)
		if err != nil {
			return err
		}
		if err := checkMutable(before); err != nil {
			return err
		}
		if before.HasInvestmentLeg() {
			return &VoidNotSupportedError{TransferID: transferID, Kind: before.Kind}
		}

		for _, leg := range before.Legs() {
			row, err := b.txnRepo.GetByID(ctx, leg.RowID)
			if err != nil {
				return fmt.Errorf("failed to load leg %s for void: %w", leg.RowID.String(), err)
			}
			row.Amount = types.ZeroMoney
			row.SetMemo(transaction.VoidMemo)
			row.Status = transaction.StatusVoid
			if err := b.txnRepo.Update(ctx, row); err != nil {
				return fmt.Errorf("failed to void leg %s: %w", leg.RowID.String(), err)
			}
		}

		res = resultFrom(before)
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// Restore puts a voided transfer's amounts, memos and statuses back.
//
// The values come from the caller's snapshot rather than being re-derived,
// because voiding destroys them. Snapshots are RowID-addressed: a voided pair has
// both amounts zeroed, so orientation cannot be recovered from the sign, and
// TransferPair.Validate's cross-references are a symmetric mutual pointer that
// cannot orient any pair either.
//
// Restore is the undo of Void, so it accepts only what Void leaves and what a
// void can have destroyed: both legs void, and two snapshots, one per leg, that
// make a live transfer (non-zero amounts, equal and opposite, each status
// cleared or uncleared, because Void refuses a reconciled leg). Anything else
// would overwrite a live or a reconciled leg, or write a pair that is not a
// transfer. Both accounts must be open, as for Void.
func (s *Service) Restore(ctx context.Context, transferID types.ID, legs []RestoreLeg) (*Result, error) {
	if err := checkRestoreLegs(legs); err != nil {
		return nil, err
	}

	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		before, err := b.Get(ctx, transferID)
		if err != nil {
			return err
		}
		if before.Shape == ShapeSplitLine {
			return &SplitLineError{TransferID: transferID, ParentID: before.ParentTransactionID}
		}
		if before.Movement == MovementShares {
			return &ShareTransferError{TransferID: transferID}
		}
		if before.HasInvestmentLeg() {
			return &VoidNotSupportedError{TransferID: transferID, Kind: before.Kind}
		}
		for _, leg := range before.Legs() {
			if leg.Status != transaction.StatusVoid {
				return &NotVoidError{TransferID: transferID, RowID: leg.RowID, Status: leg.Status}
			}
		}
		if err := checkOpen(before.FromAccount, before.ToAccount); err != nil {
			return err
		}

		// The two snapshots name two different rows (checkRestoreLegs), so if
		// each is a leg of this transfer, together they name both legs.
		for _, snap := range legs {
			if snap.RowID != before.From.RowID && snap.RowID != before.To.RowID {
				return fmt.Errorf("restore snapshot names row %s, which is not a leg of transfer %s",
					snap.RowID.String(), transferID.String())
			}
		}
		for _, snap := range legs {
			row, err := b.txnRepo.GetByID(ctx, snap.RowID)
			if err != nil {
				return fmt.Errorf("failed to load leg %s for restore: %w", snap.RowID.String(), err)
			}
			row.Amount = snap.Amount
			row.Memo = snap.Memo
			row.Status = snap.Status
			if err := b.txnRepo.Update(ctx, row); err != nil {
				return fmt.Errorf("failed to restore leg %s: %w", snap.RowID.String(), err)
			}
		}

		res = resultFrom(before)
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// RestoreLeg is one leg's pre-void state, addressed by row ID.
type RestoreLeg struct {
	RowID  types.ID
	Amount types.Money
	Memo   types.NullableString
	Status transaction.Status
}

// checkRestoreLegs checks the snapshots Restore is to write, before any read:
// two of them, on two different rows, each with a status that a live leg may
// have, and with amounts that make a transfer (non-zero, equal and opposite).
func checkRestoreLegs(legs []RestoreLeg) error {
	if len(legs) != 2 {
		return fmt.Errorf("restore needs exactly 2 leg snapshots, got %d", len(legs))
	}
	if legs[0].RowID == legs[1].RowID {
		return fmt.Errorf("restore snapshots both name row %s; a transfer has two legs", legs[0].RowID.String())
	}
	for _, snap := range legs {
		if err := checkLegStatus(snap.Status); err != nil {
			return err
		}
	}
	if legs[0].Amount.IsZero() {
		return &InvalidAmountError{Amount: legs[0].Amount}
	}
	if !legs[0].Amount.Neg().Equal(legs[1].Amount) {
		return fmt.Errorf("restore snapshot amounts %s and %s are not equal and opposite",
			legs[0].Amount.String(), legs[1].Amount.String())
	}
	return nil
}

// Delete removes both legs of a transfer. checkMutable refuses a transfer with
// a closed account on either side, because the delete changes both accounts'
// balances, and a void transfer, because Recreate could not write it back.
func (s *Service) Delete(ctx context.Context, transferID types.ID) (*Result, error) {
	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		before, err := b.Get(ctx, transferID)
		if err != nil {
			return err
		}
		if err := checkMutable(before); err != nil {
			return err
		}
		for _, leg := range []*Leg{&before.From, &before.To} {
			if err := b.keepColumns(ctx, leg); err != nil {
				return err
			}
			if err := b.deleteLeg(ctx, *leg); err != nil {
				return err
			}
		}
		res = resultFrom(before)
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// Recreate re-creates a deleted transfer from before, the snapshot that Delete
// returned as Result.Before. The pair gets back its transfer_id, and each leg
// every column that it had (its row ID, date, memo, category, status, payee,
// check number and bank reference), so undo history and anything that names the
// transfer or one of its legs stay valid. A later undo step that clears one leg
// names that leg's row: with a new row ID, its redo found nothing and stuck.
//
// transaction.Service.RecreateTransferPair routes through Service.Create per leg
// today and therefore skips pair validation entirely; this runs validatePair.
//
// It runs the checks of Create but those that guardRestore leaves out: it
// writes back a transfer that existed. It also refuses what
// Delete cannot have removed, so that it writes back only a transfer that is
// gone:
//
//   - a snapshot that names no transfer (InvalidSnapshotError): a nil one,
//     or one with the nil transfer_id. No row has the nil UUID as its
//     transfer_id, so checkGone passed it, and the legs were written with
//     it;
//   - a split line (SplitLineError) or a transfer of shares
//     (ShareTransferError): Delete refuses both, and Recreate writes two cash
//     legs;
//   - a leg status other than cleared or uncleared (LegStatusError): Delete
//     refuses a reconciled and a void transfer, and each leg has a status of
//     its own, which guardSpec does not check;
//   - a transfer that is still there (LiveTransferError): a row of either
//     ledger or a split line that still has the transfer_id, or a row that has
//     the row ID of a leg. A snapshot with other row IDs wrote a second pair
//     under the transfer_id, which no verb can read or change.
//
// The checks read in the database transaction that writes, so the state that
// they check is the state that the write changes.
func (s *Service) Recreate(ctx context.Context, before *Transfer) (*Result, error) {
	if before == nil {
		return nil, &InvalidSnapshotError{Reason: "no snapshot was given"}
	}
	if before.TransferID.IsNil() {
		return nil, &InvalidSnapshotError{Reason: "the snapshot has no transfer_id"}
	}
	if before.Shape == ShapeSplitLine {
		return nil, &SplitLineError{TransferID: before.TransferID, ParentID: before.ParentTransactionID}
	}
	if before.Movement == MovementShares {
		return nil, &ShareTransferError{TransferID: before.TransferID}
	}
	transferID := before.TransferID
	spec := restoreSpec(before)

	var res *Result
	if err := s.runInTx(ctx, func(b *Service) error {
		from, to, err := b.guardSpec(ctx, spec, guardRestore)
		if err != nil {
			return err
		}
		plans, err := planRestoredLegs(from, to, spec, before)
		if err != nil {
			return err
		}
		if err := b.checkGone(ctx, transferID, before.Legs()); err != nil {
			return err
		}

		fromRef, err := b.insertLeg(ctx, transferID, plans[0])
		if err != nil {
			return err
		}
		toRef, err := b.insertLeg(ctx, transferID, plans[1])
		if err != nil {
			return err
		}
		if err := validatePair(transferID, fromRef, toRef, plans); err != nil {
			return err
		}
		res = &Result{
			TransferID: transferID,
			Kind:       ClassifyKind(from.Type, to.Type),
			From:       fromRef,
			To:         toRef,
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// checkGone refuses, with a *LiveTransferError, a transfer that Recreate is to
// write back when any part of it is still there: a row of either ledger or a
// split line with transferID, or a row of either ledger with the row ID of
// one of legs.
func (s *Service) checkGone(ctx context.Context, transferID types.ID, legs [2]Leg) error {
	var rows int
	if err := s.q().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (`+legSelect+`) legs WHERE legs.transfer_id = ?`, transferID.String(),
	).Scan(&rows); err != nil {
		return fmt.Errorf("failed to check whether transfer %s is still there: %w", transferID.String(), err)
	}
	if rows > 0 {
		return &LiveTransferError{TransferID: transferID}
	}
	line, err := s.splitRepo.GetByTransferID(ctx, transferID)
	if err != nil {
		return fmt.Errorf("failed to check whether transfer %s is a split line: %w", transferID.String(), err)
	}
	if line != nil {
		return &LiveTransferError{TransferID: transferID}
	}
	for _, leg := range legs {
		if leg.RowID.IsNil() {
			continue
		}
		exists, err := s.rowExists(ctx, leg.RowID)
		if err != nil {
			return err
		}
		if exists {
			return &LiveTransferError{TransferID: transferID, RowID: leg.RowID}
		}
	}
	return nil
}

// LinkExisting turns two pre-existing, unlinked rows into a transfer pair by
// stamping a shared transfer_id and mutual transfer_account_ids.
//
// This is what transferlink needs: imported rows that are the two halves of one
// transfer. The rows are read and checked inside the transaction that writes
// them, so no check passes on a state that changed before the write
// (transferlink's candidates come from a scan that ran before). The checks keep
// the result a transfer that every other verb can read and change. They run in
// a fixed order (guardLink):
//
//  1. neither row is a transfer leg already  -> *NotLinkableError
//  2. neither row is void                    -> *NotLinkableError
//  3. neither row has splits                 -> *NotLinkableError
//  4. neither row has a system category      -> *transaction.SystemCategoryTransferError
//  5. neither account is an investment one   -> *NotLinkableError
//  6. neither account is closed              -> account.AccountClosedError
//  7. the accounts differ                    -> *SameAccountError
//  8. the accounts keep one currency         -> *account.CurrencyMismatchError
//  9. the amounts are not zero               -> *InvalidAmountError
//  10. the amounts are equal and opposite    -> *UnmatchedAmountsError
//
// Steps 1 to 6 check the From row, then the To row. Without them, a link
// relinked a leg of another transfer and orphaned its partner, and made
// transfers that no verb could change: void, split, frozen or lopsided pairs,
// or pairs labeled with a system category. Without step 8, -100 in a USD
// account and +100 in a EUR account became one transfer at a rate of 1.
//
// It deliberately does NOT check the date or the status as Create does:
// transferlink links rows that are already reconciled and rows dated before
// their account's opening date. A link moves no money and changes no date, so
// a reconciled balance stays right.
//
// Both legs get one category (linkCategory): the outflow row's if it has one,
// else the inflow row's. The sign of the amounts orients the pair, as Get reads
// it, so the order of the two IDs does not matter.
func (s *Service) LinkExisting(ctx context.Context, fromRowID, toRowID types.ID) (types.ID, error) {
	if fromRowID == toRowID {
		return types.NilID, fmt.Errorf("cannot link a transaction to itself")
	}

	transferID := types.NewID()
	if err := s.runInTx(ctx, func(b *Service) error {
		fromRow, err := b.txnRepo.GetByID(ctx, fromRowID)
		if err != nil {
			return fmt.Errorf("failed to load transaction %s: %w", fromRowID.String(), err)
		}
		toRow, err := b.txnRepo.GetByID(ctx, toRowID)
		if err != nil {
			return fmt.Errorf("failed to load transaction %s: %w", toRowID.String(), err)
		}
		shared, err := b.guardLink(ctx, fromRow, toRow)
		if err != nil {
			return err
		}

		fromRow.SetTransfer(transferID, toRow.AccountID)
		toRow.SetTransfer(transferID, fromRow.AccountID)
		if shared.Valid {
			fromRow.SetCategory(shared.ID)
			toRow.SetCategory(shared.ID)
		}

		if err := b.txnRepo.Update(ctx, fromRow); err != nil {
			return fmt.Errorf("failed to link transaction %s: %w", fromRowID.String(), err)
		}
		if err := b.txnRepo.Update(ctx, toRow); err != nil {
			return fmt.Errorf("failed to link transaction %s: %w", toRowID.String(), err)
		}
		return nil
	}); err != nil {
		return types.NilID, err
	}
	return transferID, nil
}

// resultFrom builds a Result describing a transfer that was mutated in place,
// carrying its pre-mutation state as Before.
func resultFrom(before *Transfer) *Result {
	return &Result{
		TransferID: before.TransferID,
		Kind:       before.Kind,
		From:       LegRef{Ledger: before.From.Ledger, RowID: before.From.RowID, AccountID: before.From.AccountID},
		To:         LegRef{Ledger: before.To.Ledger, RowID: before.To.RowID, AccountID: before.To.AccountID},
		Before:     before,
	}
}
