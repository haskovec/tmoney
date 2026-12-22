package transfer

import (
	"fmt"
	"math"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// ImportWindowDays is how many days apart the two sides of a transfer can be
// posted for an import to take them as one transfer. It is the window that
// `tmoney transfer link` uses by default.
const ImportWindowDays = 5

// OtherSideError refuses an imported transfer because the other account holds
// a row, not linked to a transfer, that can already be its other side. A new
// leg beside that row would count the money two times in that account, and the
// import cannot decide what the row is.
type OtherSideError struct {
	Account string
	Amount  types.Money // as the row in Account has it
	Date    types.Date  // of the row nearest to the imported one
	Rows    int
}

func (e *OtherSideError) Error() string {
	rows := "a row"
	if e.Rows > 1 {
		rows = fmt.Sprintf("%d rows", e.Rows)
	}
	return fmt.Sprintf("account %q already has %s of %s on or near %s that can be the other side of this transfer; "+
		"enter this transfer by hand, or delete the row in %q if it is the same transfer, then import again",
		e.Account, rows, e.Amount, e.Date, e.Account)
}

// CreateFromRow writes row, a new row of a bank account, as one leg of a
// transfer with the account otherID, in one database transaction. It is the
// transfer create of an import: row keeps every field that the file gives it
// (its payee, memo, check number and status), which a Spec cannot hold.
//
// The sign of row's amount gives the direction. The checks are those of Create
// (guardSpec), but row can be reconciled, as a plain imported row can be.
//
// The other account can already hold the other side, when its own statement
// was imported before: a row with the opposite amount, within ImportWindowDays,
// that is not linked to a transfer.
//   - One such row nearest in date, in a bank account: it becomes the other
//     leg (LinkExisting), and no new row is written there.
//   - Two or more at the same distance, or one in an investment account:
//     *OtherSideError.
//   - None: the other leg is a new, uncleared row. Each side of a transfer
//     clears on its own, so the status of row says nothing about it.
func (s *Service) CreateFromRow(row *transaction.Transaction, otherID types.ID) (*Result, error) {
	fromID, toID, mine := row.AccountID, otherID, 0
	if row.Amount.IsPositive() {
		fromID, toID, mine = otherID, row.AccountID, 1
	}
	spec := Spec{
		FromAccountID: fromID,
		ToAccountID:   toID,
		Date:          row.Date,
		Amount:        row.Amount.Abs(),
		Memo:          row.Memo.String,
		CategoryID:    row.CategoryID,
		Status:        row.Status,
	}
	if row.IsReconciled() {
		spec.Status = transaction.StatusCleared // guardSpec takes no reconciled leg
	}

	var res *Result
	if err := s.runInTx(func(b *Service) error {
		from, to, err := b.guardSpec(spec, guardWrite)
		if err != nil {
			return err
		}
		accts := [2]*account.Account{from, to}
		own, other := accts[mine], accts[1-mine]
		if err := transaction.CheckRegisterAccount(own); err != nil {
			return err
		}
		if errs := row.Validate(); errs.HasErrors() {
			return &types.ServiceValidationError{Errors: errs}
		}

		partner, err := b.findOtherSide(other, row.Amount.Neg(), row.Date)
		if err != nil {
			return err
		}
		res = &Result{Kind: ClassifyKind(from.Type, to.Type)}
		refs := [2]LegRef{}
		refs[mine] = LegRef{Ledger: LedgerRegular, RowID: row.ID, AccountID: own.ID}

		if partner != nil {
			if err := b.txnRepo.Create(row); err != nil {
				return fmt.Errorf("failed to create transfer leg: %w", err)
			}
			res.TransferID, err = b.LinkExisting(row.ID, partner.id)
			if err != nil {
				return err
			}
			refs[1-mine] = LegRef{Ledger: LedgerRegular, RowID: partner.id, AccountID: other.ID}
		} else {
			res.TransferID = types.NewID()
			plans := planLegs(from, to, spec, res.TransferID)
			plans[1-mine].status = transaction.StatusUncleared
			row.SetTransfer(res.TransferID, other.ID)
			if err := b.txnRepo.Create(row); err != nil {
				return fmt.Errorf("failed to create transfer leg: %w", err)
			}
			refs[1-mine], err = b.insertLeg(res.TransferID, plans[1-mine])
			if err != nil {
				return err
			}
			if err := validatePair(res.TransferID, refs[0], refs[1], plans); err != nil {
				return err
			}
		}
		res.From, res.To = refs[0], refs[1]
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// CheckImportLine refuses the transfer line of an imported split when the
// line's target account already holds a row that can be the other side of the
// line (*OtherSideError). The split writes a counterpart of its own for each
// transfer line, and cannot take a row on file as one. lineAmount is the amount
// of the line, so the other side has the opposite one.
func (s *Service) CheckImportLine(targetID types.ID, lineAmount types.Money, date types.Date) error {
	target, err := s.accountRepo.GetByID(targetID)
	if err != nil {
		return fmt.Errorf("failed to load the account of a transfer line: %w", err)
	}
	rows, err := s.listOtherSides(target, lineAmount.Neg(), date)
	if err != nil || len(rows) == 0 {
		return err
	}
	return newOtherSideError(target, lineAmount.Neg(), rows)
}

// otherSide is a row that can be the other side of an imported transfer.
type otherSide struct {
	id   types.ID
	date types.Date
	days int // from the date of the imported row
}

// findOtherSide gives the row of acct that is the other side of an imported
// transfer, nil when there is none, and an *OtherSideError when it cannot tell
// (see CreateFromRow).
func (s *Service) findOtherSide(acct *account.Account, amount types.Money, date types.Date) (*otherSide, error) {
	rows, err := s.listOtherSides(acct, amount, date)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	nearest := rows[0]
	ties := 0
	for _, r := range rows {
		switch {
		case r.days < nearest.days:
			nearest, ties = r, 1
		case r.days == nearest.days:
			ties++
		}
	}
	if ties > 1 || LedgerFor(acct.Type) == LedgerInvestment {
		return nil, newOtherSideError(acct, amount, rows)
	}
	return &nearest, nil
}

func newOtherSideError(acct *account.Account, amount types.Money, rows []otherSide) error {
	nearest := rows[0]
	for _, r := range rows {
		if r.days < nearest.days {
			nearest = r
		}
	}
	return &OtherSideError{Account: acct.Name, Amount: amount, Date: nearest.date, Rows: len(rows)}
}

// listOtherSides gives the rows of acct with amount, within ImportWindowDays
// of date, that no transfer holds: in a bank account the rows that
// LinkExisting takes (not void, with no splits and no system category), and in
// an investment account the deposits and the withdrawals.
func (s *Service) listOtherSides(acct *account.Account, amount types.Money, date types.Date) ([]otherSide, error) {
	first, last := date.AddDays(-ImportWindowDays), date.AddDays(ImportWindowDays)
	var out []otherSide
	add := func(id types.ID, d types.Date) {
		days := int(math.Round(math.Abs(d.Time().Sub(date.Time()).Hours()) / 24))
		out = append(out, otherSide{id: id, date: d, days: days})
	}

	if LedgerFor(acct.Type) == LedgerInvestment {
		rows, err := s.invRepo.ListByAccount(acct.ID, investment.TransactionFilter{FromDate: &first, ToDate: &last})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			cash := r.Type == investment.TransactionTypeDeposit || r.Type == investment.TransactionTypeWithdrawal
			if cash && !r.TransferID.Valid && !r.TransferAccountID.Valid && r.TotalAmount.Equal(amount) {
				add(r.ID, r.Date)
			}
		}
		return out, nil
	}

	rows, err := s.txnRepo.ListByAccountAndDateRange(acct.ID, first, last)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.IsTransfer() || r.IsVoid() || !r.Amount.Equal(amount) {
			continue
		}
		splits, err := s.splitRepo.CountByTransaction(r.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to count the splits of transaction %s: %w", r.ID, err)
		}
		if splits > 0 {
			continue
		}
		if r.HasCategory() {
			cat, err := s.categoryRepo.GetByID(r.CategoryID.ID)
			if err != nil {
				return nil, fmt.Errorf("failed to load the category of transaction %s: %w", r.ID, err)
			}
			if cat.IsSystem {
				continue
			}
		}
		add(r.ID, r.Date)
	}
	return out, nil
}
