package account

import "github.com/haskovec/tmoney/internal/types"

// CheckEdit refuses an edit of an account that changes a field that another
// operation owns. before is the account as it is stored, and edited is the
// account that the edit writes. Service.Update and Service.Revert call it, and
// so does transfer.Service.ChangeAccountType, which writes the edit of a type
// change that moves rows to the other ledger.
//
//   - Active and ClosedDate belong to Close, Reopen and RestoreClosed. Close
//     refuses an account that is not empty and a close date outside its
//     window; an edit that closed the account skipped both checks
//     (CloseStateEditError).
//   - The type, the opening balance and the opening date of a closed account
//     are locked (LockedWhileClosedError). A closed account is frozen at a
//     zero balance, and its close date is not before its opening date. A type
//     change can move the account's rows to the other ledger, which rewrites
//     rows of a frozen account (transfer.Service.PlanAccountTypeChange
//     refuses it too). The CLI and the TUI lock these fields too; this is the
//     rule for every caller.
//   - TrackLots belongs to investment enable-lots and disable-lots, which make
//     or remove the lots and the positions with the flag (TrackLotsEditError).
//     A type change to the other ledger can change it: the ledger that the
//     account leaves must be empty (Service.Update refuses with a
//     LedgerChangeError otherwise), so no lot or position depends on it.
//
// Every other field is the edit's to change. CheckEdit does not compare the
// opening date of an open account with the account's rows, so an edit can
// move it after the first row (for that reason the undo of a row does not
// check its date against the opening date: transaction.validateRestored).
// The user kept this rule on 2026-12-21 (MED-08).
func CheckEdit(before, edited *Account) error {
	id := edited.ID.String()
	if edited.Active != before.Active || !sameNullableDate(edited.ClosedDate, before.ClosedDate) {
		return &CloseStateEditError{ID: id}
	}
	if before.IsClosed() {
		if edited.Type != before.Type {
			return &LockedWhileClosedError{ID: id, Field: "type"}
		}
		if !edited.OpeningBalance.Equal(before.OpeningBalance) {
			return &LockedWhileClosedError{ID: id, Field: "opening balance"}
		}
		if !sameDay(edited.OpeningDate, before.OpeningDate) {
			return &LockedWhileClosedError{ID: id, Field: "opening date"}
		}
	}
	if edited.TrackLots != before.TrackLots && edited.Type.IsInvestmentType() == before.Type.IsInvestmentType() {
		return &TrackLotsEditError{ID: id}
	}
	return nil
}

// sameDay reports whether a and b are the same calendar day. The column is a
// DATE, so a time of day that a caller's value carries is not stored.
func sameDay(a, b types.Date) bool {
	return a.String() == b.String()
}

// sameNullableDate reports whether a and b store the same value: both NULL,
// or both the same day.
func sameNullableDate(a, b types.NullableDate) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || sameDay(a.Date, b.Date)
}
