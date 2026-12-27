package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// The lot part of the Sell and Transfer Shares forms. Both take shares from
// lots in an account that tracks lots.
//
// A new row shows no lot fields: it takes its shares FIFO from the lots that
// are open on its date (the service chooses them). An edit shows a field for
// each lot that the edit can take shares from, filled with what the row took
// from it; with all of them empty, the service chooses the lots. These lots are
// those that are open after the edit reverses the row (LotsForEdit). The form
// used to show the lots that are open now. A lot that the row closed was not
// there, and a lot that the row took shares from showed only the shares left,
// so an edit could not enter the row's own allocation again and was refused
// (HIGH-42).

// readEditLots reads the lots of an edit of the row editTxnID in acct, an
// account that tracks lots: the lots that the edit can take shares of the
// row's security from, the first date on which each can give shares, what
// the row took from them (LotsForEdit), and that security. It reads nothing
// for a new row (editTxnID is NilID), for an account that does not track
// lots, and for a row that names no security. An error is one that the save
// of the edit gives too, so the form does not open.
func readEditLots(svc app.Services, acct *account.Account, editTxnID types.ID) (lots investment.EditLots, read types.ID, err error) {
	if acct == nil || !acct.TrackLots || editTxnID.IsNil() || svc.InvestmentValuation == nil || svc.InvestmentEdit == nil {
		return investment.EditLots{}, types.NilID, nil
	}
	editTxn, err := svc.InvestmentValuation.GetTransaction(context.TODO(), editTxnID)
	if err != nil {
		return investment.EditLots{}, types.NilID, fmt.Errorf("failed to load transaction for editing: %w", err)
	}
	if !editTxn.SecurityID.Valid {
		return investment.EditLots{}, types.NilID, nil
	}
	if lots, err = svc.InvestmentEdit.LotsForEdit(context.TODO(), editTxnID, acct.ID, editTxn.SecurityID.ID); err != nil {
		return investment.EditLots{}, types.NilID, err
	}
	return lots, editTxn.SecurityID.ID, nil
}

// lotFormInput is what a Sell or Transfer Shares form gives for its lot part.
type lotFormInput struct {
	// lotFields holds one field for each lot of lots, in the same order.
	lotFields []*dialog.Field
	// lots are the lots that the form shows a field for. A new row has none.
	lots []*investment.Lot
	// openedOn gives the first date on which each lot of lots can give
	// shares (EditLots.OpenedOn).
	openedOn map[types.ID]types.Date
	// lotsRead is the security whose lots the form read for an edit
	// (LotsForEdit), or NilID when it read none. It tells an edit whose
	// security has no open lot from a new row, which reads its lots on Save.
	lotsRead types.ID

	securityField, sharesField *dialog.Field
	securityID                 types.ID
	date                       types.Date
	shares                     types.Quantity
}

// lotsOfSecurity reports whether the lots of the form are those of the
// security that the form sells or sends now.
func (in lotFormInput) lotsOfSecurity() bool {
	if len(in.lots) > 0 {
		return in.lots[0].SecurityID == in.securityID
	}
	return !in.lotsRead.IsNil() && in.lotsRead == in.securityID
}

// readLotAllocation gives the lot allocation of a Sell or Transfer Shares
// form, or false when it puts an error on a field. valid is false when
// another field of the form has an error: the lot fields are still checked,
// but no lots are read, as the date or the shares can be wrong.
//
// The lot fields of an edit are for the security of the row in edit. When the
// user picks another security, a value in a lot field is an error, as those
// lots cannot give shares of the other security.
//
// With no value in a lot field (a new row shows no lot fields), the form
// names no lots and gives nil. The service then chooses the lots, with the
// rules that the CLI uses too (HIGH-42, from the owner's decision): a new row
// takes its shares first in, first out from the lots open on its date, and an
// edit keeps the row's own lots as far as they go and takes the rest first
// in, first out. The form closes before the save, so it checks here that the
// lots hold the shares and puts the error on the Shares field; the service
// makes the full check.
func (a *App) readLotAllocation(in lotFormInput, valid bool) ([]investment.SellLotAllocation, bool) {
	own := in.lotsOfSecurity()
	if slices.ContainsFunc(in.lotFields, lotFieldSet) {
		if own {
			return readLotFields(in, valid)
		}
		in.securityField.Error = "The lots below are of the row's own security: clear them to pick another"
		return nil, false
	}
	if !valid {
		return nil, true
	}
	reg := a.investmentRegister.data
	if reg == nil || reg.account == nil || !reg.account.TrackLots || a.services.InvestmentValuation == nil {
		return nil, true
	}
	// The lots of an edit of the row's own security are those that are open
	// after the reversal of the row (LotsForEdit). The lots that are open now
	// do not have the shares that the row took, and have the lot of a buy
	// that the type selector turns into a sell, which the edit deletes. Of
	// them, only those that the account has on the date count: a lot that a
	// share transfer, a merger or a spin-off opened has an older purchase
	// date than the row that opened it (openedOn, the rule of the service).
	available := types.ZeroQuantity
	if own {
		for _, lot := range in.lots {
			if opened, ok := in.openedOn[lot.ID]; ok && !opened.After(in.date) {
				available = available.Add(lot.Shares)
			}
		}
	} else {
		open, err := a.services.InvestmentValuation.ListOpenLotsOn(context.TODO(), reg.account.ID, in.securityID, in.date)
		if err != nil {
			in.sharesField.Error = "Could not load lots for allocation"
			return nil, false
		}
		for _, lot := range open {
			available = available.Add(lot.Shares)
		}
	}
	if available.Cmp(in.shares) < 0 {
		in.sharesField.Error = fmt.Sprintf("Only %s shares available in the open lots", available.String())
		return nil, false
	}
	return nil, true
}

func readLotFields(in lotFormInput, valid bool) ([]investment.SellLotAllocation, bool) {
	ok := true
	total := types.ZeroQuantity
	var allocs []investment.SellLotAllocation
	for i, lot := range in.lots {
		f := in.lotFields[i]
		if !lotFieldSet(f) {
			continue
		}
		q, err := types.NewQuantity(strings.TrimSpace(f.Value))
		switch {
		case err != nil:
			f.Error = "Invalid shares amount"
			ok = false
			continue
		case q.IsNegative():
			f.Error = "Shares must be positive"
			ok = false
			continue
		case q.IsZero():
			continue
		case lot.Shares.Cmp(q) < 0:
			f.Error = fmt.Sprintf("Only %s shares available", lot.Shares.String())
			ok = false
			continue
		}
		total = total.Add(q)
		allocs = append(allocs, investment.SellLotAllocation{LotID: lot.ID, Shares: q})
	}
	if ok && valid && !in.shares.IsZero() && total.Cmp(in.shares) != 0 {
		in.sharesField.Error = fmt.Sprintf("Lot allocations total %s, need %s", total.String(), in.shares.String())
		ok = false
	}
	return allocs, ok
}

// lotFieldSet reports whether a lot field names shares: it has a value that
// is not a spelling of zero ("0", "0.0", "0.00"). A value that does not parse
// is set, so that readLotFields shows its error (HIGH-42, from the PR
// review).
func lotFieldSet(f *dialog.Field) bool {
	v := strings.TrimSpace(f.Value)
	if v == "" {
		return false
	}
	q, err := types.NewQuantity(v)
	return err != nil || !q.IsZero()
}

// prefillLotFields puts in each lot field what the row in edit took from its
// lot (taken, from LotsForEdit), so that a Save that changes no lot keeps the
// row's own allocation.
func prefillLotFields(lotFields []*dialog.Field, lots []*investment.Lot, taken []investment.SellLotAllocation) {
	for i, lot := range lots {
		for _, t := range taken {
			if t.LotID == lot.ID {
				prefillField(lotFields[i], t.Shares.String())
			}
		}
	}
}
