package imexport

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// Transfers in an import.
//
// A transfer has two sides, and a file of all accounts has a row for each
// one. An import writes the rows of one account, so the first side that comes
// in writes both legs, and the second side must find its leg on file and not
// write the transfer again. That is so with every duplicate handling, also
// with none: "none" is about two rows of one account that look the same, and
// the two sides of a transfer are one transaction, not a duplicate.

// recordTransfers holds the accounts that the records of an import transfer
// to or from. Each slice has one entry for each record.
type recordTransfers struct {
	// other is the other account of a record that is a transfer.
	other []types.NullableID
	// unknown marks a record that names an account that is not on file.
	unknown []bool
	// lines is the target account of each split line; a line that is not a
	// transfer, or whose account is not on file, has none.
	lines [][]types.NullableID
	// named is the accounts that a record names, whole or in its split lines,
	// with the nil ID for one that is not on file. It is empty for a record that
	// is not a transfer and has no transfer line.
	named [][]types.ID
}

// any reports whether a record is a transfer, or has a transfer line.
func (t recordTransfers) any() bool {
	for i, other := range t.other {
		if other.Valid {
			return true
		}
		for _, line := range t.lines[i] {
			if line.Valid {
				return true
			}
		}
	}
	return false
}

// resolveTransfers finds the accounts that the records name. accountID is the
// account that the import writes to.
//
// A record that names its own account is not a transfer: Quicken writes the
// opening balance of an account so. The own account can have another name in
// the file, so the name is checked too.
func (s *ImportService) resolveTransfers(ctx context.Context, records []ImportRecord, accountID types.ID) (recordTransfers, error) {
	t := recordTransfers{
		other:   make([]types.NullableID, len(records)),
		unknown: make([]bool, len(records)),
		lines:   make([][]types.NullableID, len(records)),
		named:   make([][]types.ID, len(records)),
	}
	for i := range records {
		rec := &records[i]
		if rec.IsSplit() {
			t.lines[i] = make([]types.NullableID, len(rec.Splits))
			for j, line := range rec.Splits {
				if line.TransferAccount == "" {
					continue
				}
				id, err := s.resolveTransferAccount(ctx, line.TransferAccount)
				if err != nil {
					return t, fmt.Errorf("row %d: %w", rec.SourceLine, err)
				}
				t.lines[i][j] = id
				t.named[i] = append(t.named[i], id.ID)
			}
			continue
		}
		if rec.TransferAccount == "" || rec.TransferAccount == rec.Account {
			continue
		}
		id, err := s.resolveTransferAccount(ctx, rec.TransferAccount)
		if err != nil {
			return t, fmt.Errorf("row %d: %w", rec.SourceLine, err)
		}
		switch {
		case !id.Valid:
			t.unknown[i] = true
			t.named[i] = []types.ID{types.NilID}
		case id.ID != accountID:
			t.other[i] = id
			t.named[i] = []types.ID{id.ID}
		}
	}
	return t, nil
}

// resolveTransferAccount finds the account of a transfer by its name, and
// gives no ID when it is not on file.
func (s *ImportService) resolveTransferAccount(ctx context.Context, name string) (types.NullableID, error) {
	if s.accountResolver == nil {
		return types.NullableID{}, nil
	}
	id, err := s.accountResolver.ResolveAccountByName(ctx, strings.TrimSpace(name))
	if err != nil {
		return types.NullableID{}, fmt.Errorf("failed to find transfer account %q: %w", name, err)
	}
	return types.NullableID{ID: id, Valid: !id.IsNil()}, nil
}

// matchRecords matches the records with the rows on file. A transfer whose leg
// is on file matches that leg, and onFile marks it (matchTransferLegs). The
// other records go to the matcher, with the rows that are left, unless there
// is no duplicate detection.
//
// A record that names a transfer account does not match a row that names
// different ones (sameOtherAccounts): the two are two transfers, and a match
// would drop the one in the file with no message. A record or a row that names
// no account matches as before: the statement of a bank gives a transfer as a
// plain row.
func (s *ImportService) matchRecords(ctx context.Context, records []ImportRecord, transfers recordTransfers, existing []ExistingTransaction, handling DuplicateHandling) (results []MatchResult, onFile []bool, err error) {
	results = make([]MatchResult, len(records))
	onFile = make([]bool, len(records))
	legs := matchTransferLegs(records, transfers, existing)

	used := make(map[int]bool, len(legs))
	var rest []ImportRecord
	var restOf []int // restOf[k] is the index in records of rest[k]
	for i := range records {
		results[i] = MatchResult{ImportRecord: &records[i], Confidence: MatchConfidenceNone}
		if e, ok := legs[i]; ok {
			used[e] = true
			onFile[i] = true
			results[i].MatchedTransaction = existing[e].Transaction
			results[i].Confidence = MatchConfidenceHigh
			results[i].Score = 1
			continue
		}
		rest = append(rest, records[i])
		restOf = append(restOf, i)
	}
	if handling == DuplicateHandlingNone {
		return results, onFile, nil
	}

	others, err := s.otherAccounts(ctx, records, transfers, existing)
	if err != nil {
		return nil, nil, err
	}
	var free []ExistingTransaction
	var freeOf []int // freeOf[k] is the index in existing of free[k]
	for e := range existing {
		if !used[e] {
			free = append(free, existing[e])
			freeOf = append(freeOf, e)
		}
	}
	canMatch := func(record, row int) bool {
		i := restOf[record]
		return len(transfers.named[i]) == 0 || sameOtherAccounts(transfers.named[i], others[freeOf[row]])
	}
	for k, result := range s.matcher.MatchAll(rest, free, canMatch) {
		result.ImportRecord = &records[restOf[k]]
		results[restOf[k]] = result
	}
	return results, onFile, nil
}

// otherAccounts gives, for each row of existing, the accounts on the other
// side: the one of a transfer leg, or those of the transfer lines of a split.
// It reads the lines only of a row with the amount of a record that names a
// transfer account, as no other row is compared.
func (s *ImportService) otherAccounts(ctx context.Context, records []ImportRecord, transfers recordTransfers, existing []ExistingTransaction) ([][]types.ID, error) {
	var amounts []types.Money
	for i := range records {
		if len(transfers.named[i]) > 0 {
			amounts = append(amounts, records[i].Amount)
		}
	}
	others := make([][]types.ID, len(existing))
	for e := range existing {
		txn := existing[e].Transaction
		if txn.TransferAccountID.Valid {
			others[e] = []types.ID{txn.TransferAccountID.ID}
			continue
		}
		if !slices.ContainsFunc(amounts, txn.Amount.Equal) {
			continue
		}
		splits, err := s.transactionStore.GetSplits(ctx, txn.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to load the splits of transaction %s: %w", txn.ID, err)
		}
		for _, split := range splits {
			if split.TransferAccountID.Valid {
				others[e] = append(others[e], split.TransferAccountID.ID)
			}
		}
	}
	return others, nil
}

// sameOtherAccounts reports whether a record with the other accounts named can
// be a row on file with the other accounts onFile. A row with none can be: it
// is a transfer that is not linked. An account in named that is not on file is
// the nil ID, which is different from each account of a row.
func sameOtherAccounts(named, onFile []types.ID) bool {
	if len(onFile) == 0 {
		return true
	}
	notIn := func(list []types.ID) func(types.ID) bool {
		return func(id types.ID) bool { return !slices.Contains(list, id) }
	}
	return !slices.ContainsFunc(named, notIn(onFile)) && !slices.ContainsFunc(onFile, notIn(named))
}

// matchTransferLegs gives, for each record that is a transfer on file, the
// index in existing of its leg: a row with the same other account, amount and
// date. Each leg is the leg of one record, so two equal transfers in the file
// need two on file.
func matchTransferLegs(records []ImportRecord, transfers recordTransfers, existing []ExistingTransaction) map[int]int {
	legs := make(map[int]int)
	used := make(map[int]bool)
	for i := range records {
		if !transfers.other[i].Valid {
			continue
		}
		for e := range existing {
			if !used[e] && isLegWith(existing[e], transfers.other[i].ID, records[i].Amount) &&
				existing[e].Transaction.Date.Equal(records[i].Date) {
				legs[i] = e
				used[e] = true
				break
			}
		}
	}
	return legs
}

// isLegWith reports whether the row e is a leg of a transfer with the account
// other, or the counterpart of a split's transfer line there, with amount. A
// void leg has the amount 0, which no transfer has.
func isLegWith(e ExistingTransaction, other types.ID, amount types.Money) bool {
	txn := e.Transaction
	return !txn.IsVoid() && txn.TransferAccountID.Valid && txn.TransferAccountID.ID == other && txn.Amount.Equal(amount)
}

// refuseSimilarTransfers refuses each row that would write a transfer, whole
// or in a split line, when a leg on file that no row of the import matched can
// be the same transfer (SimilarTransferError): the same other account and
// amount, within transfer.ImportWindowDays.
func refuseSimilarTransfers(rows []ImportRow, transfers recordTransfers, existing []ExistingTransaction) {
	matched := make(map[types.ID]bool)
	for i := range rows {
		if !rows[i].creates() && rows[i].Match.MatchedTransaction != nil {
			matched[rows[i].Match.MatchedTransaction.ID] = true
		}
	}
	similar := func(rec *ImportRecord, other types.ID, amount types.Money) (types.Date, bool) {
		for _, e := range existing {
			if !matched[e.Transaction.ID] && isLegWith(e, other, amount) &&
				absDaysDiff(rec.Date, e.Transaction.Date) <= transfer.ImportWindowDays {
				return e.Transaction.Date, true
			}
		}
		return types.Date{}, false
	}
	for i := range rows {
		row := &rows[i]
		if !row.creates() {
			continue
		}
		rec := row.Record
		if row.TransferAccountID.Valid {
			if date, ok := similar(rec, row.TransferAccountID.ID, rec.Amount); ok {
				row.transferErr = &SimilarTransferError{Account: rec.TransferAccount, Amount: rec.Amount, Date: date}
			}
			continue
		}
		for j, target := range transfers.lines[i] {
			if !target.Valid {
				continue
			}
			line := rec.Splits[j]
			if date, ok := similar(rec, target.ID, line.Amount); ok {
				row.transferErr = &SimilarTransferError{Account: line.TransferAccount, Amount: line.Amount, Date: date, Line: true}
				break
			}
		}
	}
}
