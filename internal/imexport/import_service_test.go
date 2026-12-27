package imexport

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// --- Mock implementations ---

type mockCategoryResolver struct {
	categories map[string]types.ID
}

func (m *mockCategoryResolver) ResolveCategoryByName(_ context.Context, name string) (types.ID, error) {
	if id, ok := m.categories[name]; ok {
		return id, nil
	}
	return types.ID{}, nil
}

type mockPayeeFinder struct {
	payees map[string]struct {
		id         types.ID
		defaultCat types.NullableID
	}
}

func (m *mockPayeeFinder) FindPayee(_ context.Context, name string) (types.ID, types.NullableID, error) {
	if p, ok := m.payees[name]; ok {
		return p.id, p.defaultCat, nil
	}
	return types.ID{}, types.NullableID{}, nil
}

type mockTransactionStore struct {
	transactions []*transaction.Transaction
	payeeNames   map[string]string // payeeID string -> name
	payeeErr     error             // when set, GetPayeeName fails with it
	bankRefs     map[string]string // txnID string -> bank ref
}

func (m *mockTransactionStore) ListByAccount(_ context.Context, _ types.ID) ([]*transaction.Transaction, error) {
	return m.transactions, nil
}

func (m *mockTransactionStore) GetPayeeName(_ context.Context, payeeID types.ID) (string, error) {
	if m.payeeErr != nil {
		return "", m.payeeErr
	}
	return m.payeeNames[payeeID.String()], nil
}

func (m *mockTransactionStore) GetSplits(context.Context, types.ID) ([]*transaction.Split, error) {
	return nil, nil
}

func (m *mockTransactionStore) GetBankReferenceID(txn *transaction.Transaction) string {
	if ref, ok := m.bankRefs[txn.ID.String()]; ok {
		return ref
	}
	if txn.BankReferenceID.Valid {
		return txn.BankReferenceID.String
	}
	return ""
}

type mockTransactionCreator struct {
	created   []*transaction.Transaction
	splits    map[string][]*transaction.Split // txnID -> splits
	newPayees map[string]string               // txnID -> new payee name
	marked    []markCall
	unchanged map[types.ID]bool  // MarkMatched reports no change for these rows
	markErr   map[types.ID]error // MarkMatched fails for these rows
	failOn    int                // fail on the Nth create (1-based, 0 = don't fail)
	createN   int
}

// markCall is one call of MarkMatched.
type markCall struct {
	id              types.ID
	bankReferenceID string
}

func (m *mockTransactionCreator) CreateTransaction(_ context.Context, txn *transaction.Transaction, splits []*transaction.Split, newPayee string) error {
	m.createN++
	if m.failOn > 0 && m.createN == m.failOn {
		return &types.ValidationError{Field: "test", Message: "deliberate failure"}
	}
	m.created = append(m.created, txn)
	if len(splits) > 0 {
		if m.splits == nil {
			m.splits = make(map[string][]*transaction.Split)
		}
		m.splits[txn.ID.String()] = splits
	}
	if newPayee != "" {
		if m.newPayees == nil {
			m.newPayees = make(map[string]string)
		}
		m.newPayees[txn.ID.String()] = newPayee
	}
	return nil
}

// The mock service has no account resolver, so no row is a transfer.
func (m *mockTransactionCreator) CreateTransferRow(context.Context, *transaction.Transaction, types.ID, string) error {
	return errors.New("unexpected CreateTransferRow")
}

func (m *mockTransactionCreator) FillTransferRow(context.Context, types.ID, *transaction.Transaction, string) (bool, error) {
	return false, errors.New("unexpected FillTransferRow")
}

func (m *mockTransactionCreator) CheckTransaction(context.Context, *transaction.Transaction, []*transaction.Split, string, map[types.ID]bool) error {
	return nil
}

func (m *mockTransactionCreator) CheckTransferRow(context.Context, *transaction.Transaction, types.ID, string, map[types.ID]bool) (types.ID, error) {
	return types.NilID, errors.New("unexpected CheckTransferRow")
}

func (m *mockTransactionCreator) CheckFillTransferRow(_ context.Context, _, _ *transaction.Transaction, _ string) (bool, error) {
	return false, errors.New("unexpected CheckFillTransferRow")
}

func (m *mockTransactionCreator) CheckMarkMatched(_ context.Context, matched *transaction.Transaction, _ string) error {
	return m.markErr[matched.ID]
}

func (m *mockTransactionCreator) MarkMatched(_ context.Context, id types.ID, bankReferenceID string) (bool, error) {
	if err := m.markErr[id]; err != nil {
		return false, err
	}
	m.marked = append(m.marked, markCall{id: id, bankReferenceID: bankReferenceID})
	return !m.unchanged[id], nil
}

// --- Helper functions ---

func makeTestImportService(
	categories map[string]types.ID,
	payees map[string]struct {
		id         types.ID
		defaultCat types.NullableID
	},
	existingTxns []*transaction.Transaction,
	payeeNames map[string]string,
	bankRefs map[string]string,
) (*ImportService, *mockTransactionCreator) {
	catResolver := &mockCategoryResolver{categories: categories}
	payeeFinder := &mockPayeeFinder{payees: payees}
	store := &mockTransactionStore{
		transactions: existingTxns,
		payeeNames:   payeeNames,
		bankRefs:     bankRefs,
	}
	creator := &mockTransactionCreator{}

	svc := NewImportService(nil, catResolver, payeeFinder, store, creator)
	return svc, creator
}

func makeMoney(s string) types.Money {
	return types.MustNewMoney(s)
}

func makeTxnWithPayee(accountID types.ID, date string, amount string, payeeID types.ID) *transaction.Transaction {
	txn := transaction.NewTransaction(accountID, makeDate(date), makeMoney(amount))
	if !payeeID.IsNil() {
		txn.SetPayee(payeeID)
	}
	return txn
}

// --- Tests ---

func TestImportService_Parse_CSV(t *testing.T) {
	svc, _ := makeTestImportService(nil, nil, nil, nil, nil)

	csv := "Date,Amount,Payee,Category\n2024-01-15,-50.00,Coffee Shop,Food\n"
	result, err := svc.Parse(strings.NewReader(csv), FormatCSV)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(result.Records) != 1 {
		t.Fatalf("Parse() got %d records, want 1", len(result.Records))
	}
	if result.Records[0].Payee != "Coffee Shop" {
		t.Errorf("record payee = %q, want %q", result.Records[0].Payee, "Coffee Shop")
	}
}

func TestImportService_Parse_QIF(t *testing.T) {
	svc, _ := makeTestImportService(nil, nil, nil, nil, nil)

	qif := "!Type:Bank\nD01/15/2024\nT-50.00\nPCoffee Shop\nLFood\n^\n"
	result, err := svc.Parse(strings.NewReader(qif), FormatQIF)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if len(result.Records) != 1 {
		t.Fatalf("Parse() got %d records, want 1", len(result.Records))
	}
}

func TestImportService_Parse_UnsupportedFormat(t *testing.T) {
	svc, _ := makeTestImportService(nil, nil, nil, nil, nil)
	_, err := svc.Parse(strings.NewReader(""), Format("xyz"))
	if err == nil {
		t.Fatal("Parse() expected error for unsupported format")
	}
}

func TestImportService_Preview_NewTransactions(t *testing.T) {
	accountID := types.NewID()
	svc, _ := makeTestImportService(nil, nil, nil, nil, nil)

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n2024-01-16,-25.00,Grocery Store\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingNone},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("Preview() got %d rows, want 2", len(result.Rows))
	}

	// All should be new since duplicate handling is none
	for i, row := range result.Rows {
		if row.Action != ImportActionNew {
			t.Errorf("row %d action = %q, want %q", i, row.Action, ImportActionNew)
		}
	}
}

func TestImportService_Preview_WithMatching(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()

	existingTxn := makeTxnWithPayee(accountID, "2024-01-15", "-50.00", payeeID)
	payeeNames := map[string]string{payeeID.String(): "Coffee Shop"}

	svc, _ := makeTestImportService(nil, nil, []*transaction.Transaction{existingTxn}, payeeNames, nil)

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n2024-01-20,-75.00,Restaurant\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingUpdate},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	if len(result.Rows) != 2 {
		t.Fatalf("Preview() got %d rows, want 2", len(result.Rows))
	}

	// First row should match the existing transaction (high confidence: same amount, date, payee)
	if result.Rows[0].Action != ImportActionMatch {
		t.Errorf("row 0 action = %q, want %q", result.Rows[0].Action, ImportActionMatch)
	}

	// Second row should be new (no match for -75.00)
	if result.Rows[1].Action != ImportActionNew {
		t.Errorf("row 1 action = %q, want %q", result.Rows[1].Action, ImportActionNew)
	}
}

func TestImportService_Preview_SkipDuplicates(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()

	existingTxn := makeTxnWithPayee(accountID, "2024-01-15", "-50.00", payeeID)
	payeeNames := map[string]string{payeeID.String(): "Coffee Shop"}

	svc, _ := makeTestImportService(nil, nil, []*transaction.Transaction{existingTxn}, payeeNames, nil)

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingSkip},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	if result.Rows[0].Action != ImportActionSkip {
		t.Errorf("row 0 action = %q, want %q", result.Rows[0].Action, ImportActionSkip)
	}
}

// A failed payee read must stop the preview. An empty payee name lowers the
// match score, so a duplicate could show as a new row and be imported twice.
func TestImportService_Preview_PayeeReadErrorIsReturned(t *testing.T) {
	accountID := types.NewID()
	readErr := errors.New("database is locked")
	store := &mockTransactionStore{
		transactions: []*transaction.Transaction{
			makeTxnWithPayee(accountID, "2024-01-15", "-50.00", types.NewID()),
		},
		payeeErr: readErr,
	}
	svc := NewImportService(nil, &mockCategoryResolver{}, &mockPayeeFinder{}, store, &mockTransactionCreator{})

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingSkip},
	)
	if !errors.Is(err, readErr) {
		t.Fatalf("Preview() error = %v, want it to wrap %v", err, readErr)
	}
	if result != nil {
		t.Errorf("Preview() result = %+v, want nil", result)
	}
}

func TestImportService_Preview_AutoCategorize(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()
	categoryID := types.NewID()

	categories := map[string]types.ID{"Food": categoryID}
	payees := map[string]struct {
		id         types.ID
		defaultCat types.NullableID
	}{
		"Coffee Shop": {
			id:         payeeID,
			defaultCat: types.NullableID{ID: categoryID, Valid: true},
		},
	}

	svc, _ := makeTestImportService(categories, payees, nil, nil, nil)

	// No explicit category - should get payee's default
	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingNone},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	if !result.Rows[0].CategoryID.Valid {
		t.Error("expected auto-categorized category, got none")
	} else if result.Rows[0].CategoryID.ID != categoryID {
		t.Errorf("category = %s, want %s", result.Rows[0].CategoryID.ID.String(), categoryID.String())
	}

	if !result.Rows[0].PayeeID.Valid {
		t.Error("expected resolved payee, got none")
	} else if result.Rows[0].PayeeID.ID != payeeID {
		t.Errorf("payee = %s, want %s", result.Rows[0].PayeeID.ID.String(), payeeID.String())
	}
}

func TestImportService_Preview_ExplicitCategoryOverridesDefault(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()
	defaultCatID := types.NewID()
	explicitCatID := types.NewID()

	categories := map[string]types.ID{
		"Food":      defaultCatID,
		"Transport": explicitCatID,
	}
	payees := map[string]struct {
		id         types.ID
		defaultCat types.NullableID
	}{
		"Coffee Shop": {
			id:         payeeID,
			defaultCat: types.NullableID{ID: defaultCatID, Valid: true},
		},
	}

	svc, _ := makeTestImportService(categories, payees, nil, nil, nil)

	csv := "Date,Amount,Payee,Category\n2024-01-15,-50.00,Coffee Shop,Transport\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingNone},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	// Explicit category should override payee default
	if !result.Rows[0].CategoryID.Valid || result.Rows[0].CategoryID.ID != explicitCatID {
		t.Errorf("expected explicit category %s, got %v", explicitCatID.String(), result.Rows[0].CategoryID)
	}
}

func TestImportService_Preview_DateRange(t *testing.T) {
	accountID := types.NewID()
	svc, _ := makeTestImportService(nil, nil, nil, nil, nil)

	csv := "Date,Amount,Payee\n2024-01-10,-10.00,A\n2024-01-20,-20.00,B\n2024-01-05,-5.00,C\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingNone},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	if result.DateFrom.String() != "2024-01-05" {
		t.Errorf("DateFrom = %s, want 2024-01-05", result.DateFrom.String())
	}
	if result.DateTo.String() != "2024-01-20" {
		t.Errorf("DateTo = %s, want 2024-01-20", result.DateTo.String())
	}
}

func TestImportService_Preview_EmptyFile(t *testing.T) {
	accountID := types.NewID()
	svc, _ := makeTestImportService(nil, nil, nil, nil, nil)

	csv := "Date,Amount,Payee\n"
	_, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingNone},
	)
	if err == nil {
		t.Fatal("Preview() expected error for empty file")
	}
}

func TestImportService_Preview_FITIDMatching(t *testing.T) {
	accountID := types.NewID()

	txn := transaction.NewTransaction(accountID, makeDate("2024-01-15"), makeMoney("-50.00"))
	txn.SetBankReferenceID("FITID123")

	records := []ImportRecord{
		{
			Date:            makeDate("2024-01-15"),
			Amount:          makeMoney("-50.00"),
			Payee:           "Coffee Shop",
			BankReferenceID: "FITID123",
			SourceLine:      1,
		},
	}

	existing := []ExistingTransaction{
		{
			Transaction:     txn,
			PayeeName:       "Coffee",
			BankReferenceID: "FITID123",
		},
	}

	matcher := NewDefaultMatcher()
	results := matcher.MatchAll(records, existing, nil)

	if len(results) != 1 {
		t.Fatalf("MatchAll() got %d results, want 1", len(results))
	}
	if results[0].Confidence != MatchConfidenceHigh {
		t.Errorf("confidence = %q, want %q", results[0].Confidence, MatchConfidenceHigh)
	}
	if !results[0].MatchedByFITID {
		t.Error("expected MatchedByFITID = true")
	}
}

func TestImportService_Execute_CreateNew(t *testing.T) {
	accountID := types.NewID()
	svc, creator := makeTestImportService(nil, nil, nil, nil, nil)

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n2024-01-16,-25.00,Grocery Store\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingNone},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	err = svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if result.Created != 2 {
		t.Errorf("Created = %d, want 2", result.Created)
	}
	if result.Updated != 0 {
		t.Errorf("Updated = %d, want 0", result.Updated)
	}
	if result.Skipped != 0 {
		t.Errorf("Skipped = %d, want 0", result.Skipped)
	}
	if len(creator.created) != 2 {
		t.Errorf("creator.created = %d, want 2", len(creator.created))
	}
}

func TestImportService_Execute_UpdateMatched(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()

	existingTxn := makeTxnWithPayee(accountID, "2024-01-15", "-50.00", payeeID)
	payeeNames := map[string]string{payeeID.String(): "Coffee Shop"}

	svc, creator := makeTestImportService(nil, nil, []*transaction.Transaction{existingTxn}, payeeNames, nil)

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingUpdate},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	err = svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if result.Created != 0 {
		t.Errorf("Created = %d, want 0", result.Created)
	}
	if result.Updated != 1 {
		t.Errorf("Updated = %d, want 1", result.Updated)
	}

	// The matched row is marked by its ID, with no bank reference ID (the
	// CSV row has none).
	if want := []markCall{{id: existingTxn.ID}}; !slices.Equal(creator.marked, want) {
		t.Fatalf("creator.marked = %v, want %v", creator.marked, want)
	}
	// Execute does not change the row that the preview read: MarkMatched
	// reads the row as it is in the database.
	if existingTxn.Status != transaction.StatusUncleared {
		t.Errorf("the preview's copy of the matched row changed: status %q", existingTxn.Status)
	}
}

func TestImportService_Execute_SkipDuplicates(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()

	existingTxn := makeTxnWithPayee(accountID, "2024-01-15", "-50.00", payeeID)
	payeeNames := map[string]string{payeeID.String(): "Coffee Shop"}

	svc, creator := makeTestImportService(nil, nil, []*transaction.Transaction{existingTxn}, payeeNames, nil)

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingSkip},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	err = svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if result.Skipped != 1 {
		t.Errorf("Skipped = %d, want 1", result.Skipped)
	}
	if len(creator.created) != 0 {
		t.Errorf("creator.created = %d, want 0", len(creator.created))
	}
	if len(creator.marked) != 0 {
		t.Errorf("creator.marked = %v, want none", creator.marked)
	}
}

func TestImportService_Execute_WithBankRefID(t *testing.T) {
	accountID := types.NewID()
	svc, creator := makeTestImportService(nil, nil, nil, nil, nil)

	// Simulate OFX import with FITID
	result := &ImportResult{
		Rows: []ImportRow{
			{
				Record: &ImportRecord{
					Date:            makeDate("2024-01-15"),
					Amount:          makeMoney("-50.00"),
					Payee:           "Coffee Shop",
					BankReferenceID: "FITID123",
					SourceLine:      1,
				},
				Match:  MatchResult{Confidence: MatchConfidenceNone},
				Action: ImportActionNew,
			},
		},
	}

	err := svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if len(creator.created) != 1 {
		t.Fatalf("created = %d, want 1", len(creator.created))
	}

	txn := creator.created[0]
	if !txn.HasBankReferenceID() {
		t.Error("expected bank reference ID on created transaction")
	}
	if txn.BankReferenceID.String != "FITID123" {
		t.Errorf("bank ref = %q, want %q", txn.BankReferenceID.String, "FITID123")
	}
}

func TestImportService_Execute_WithSplits(t *testing.T) {
	accountID := types.NewID()
	catID1 := types.NewID()
	catID2 := types.NewID()

	categories := map[string]types.ID{
		"Food":      catID1,
		"Transport": catID2,
	}

	svc, creator := makeTestImportService(categories, nil, nil, nil, nil)

	result := &ImportResult{
		Rows: []ImportRow{
			{
				Record: &ImportRecord{
					Date:       makeDate("2024-01-15"),
					Amount:     makeMoney("-100.00"),
					Payee:      "Store",
					SourceLine: 1,
					Splits: []ImportSplit{
						{Category: "Food", Amount: makeMoney("-70.00"), Memo: "groceries"},
						{Category: "Transport", Amount: makeMoney("-30.00"), Memo: "gas"},
					},
				},
				Match:  MatchResult{Confidence: MatchConfidenceNone},
				Action: ImportActionNew,
			},
		},
	}

	err := svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if result.Created != 1 {
		t.Errorf("Created = %d, want 1", result.Created)
	}

	if len(creator.created) != 1 {
		t.Fatalf("created = %d, want 1", len(creator.created))
	}

	txnID := creator.created[0].ID.String()
	splits := creator.splits[txnID]
	if len(splits) != 2 {
		t.Fatalf("splits = %d, want 2", len(splits))
	}
	if splits[0].CategoryID != catID1 {
		t.Errorf("split[0] category = %s, want %s", splits[0].CategoryID.String(), catID1.String())
	}
	if splits[1].CategoryID != catID2 {
		t.Errorf("split[1] category = %s, want %s", splits[1].CategoryID.String(), catID2.String())
	}
}

func TestImportService_Execute_CreateFailureContinues(t *testing.T) {
	accountID := types.NewID()
	svc, creator := makeTestImportService(nil, nil, nil, nil, nil)
	creator.failOn = 1 // Fail on first create

	result := &ImportResult{
		Rows: []ImportRow{
			{
				Record: &ImportRecord{
					Date:       makeDate("2024-01-15"),
					Amount:     makeMoney("-50.00"),
					SourceLine: 1,
				},
				Match:  MatchResult{Confidence: MatchConfidenceNone},
				Action: ImportActionNew,
			},
			{
				Record: &ImportRecord{
					Date:       makeDate("2024-01-16"),
					Amount:     makeMoney("-25.00"),
					SourceLine: 2,
				},
				Match:  MatchResult{Confidence: MatchConfidenceNone},
				Action: ImportActionNew,
			},
		},
	}

	// The failed row does not stop the next row, and Execute reports it.
	err := svc.Execute(t.Context(), result, accountID)
	failed, ok := errors.AsType[*RowsFailedError](err)
	if !ok || failed.Failed != 1 || failed.Total != 2 {
		t.Fatalf("Execute() error = %v, want 1 of 2 rows failed", err)
	}

	// First row failed, second succeeded
	if result.Created != 1 || result.Failed != 1 {
		t.Errorf("Created = %d, Failed = %d; want 1 and 1", result.Created, result.Failed)
	}
	if len(result.Errors) != 1 || !strings.HasPrefix(result.Errors[0], "row 1: ") {
		t.Errorf("Errors = %q, want one error for row 1", result.Errors)
	}
}

func TestImportService_Execute_MatchWithBankRefUpdate(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()

	existingTxn := makeTxnWithPayee(accountID, "2024-01-15", "-50.00", payeeID)
	// Existing has no bank ref
	payeeNames := map[string]string{payeeID.String(): "Coffee Shop"}

	svc, creator := makeTestImportService(nil, nil, []*transaction.Transaction{existingTxn}, payeeNames, nil)

	csv := "Date,Amount,Payee\n2024-01-15,-50.00,Coffee Shop\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingUpdate},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	// Simulate having bank ref from OFX
	result.Rows[0].Record.BankReferenceID = "FITID456"

	err = svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if want := []markCall{{id: existingTxn.ID, bankReferenceID: "FITID456"}}; !slices.Equal(creator.marked, want) {
		t.Fatalf("creator.marked = %v, want %v", creator.marked, want)
	}
	if result.Updated != 1 {
		t.Errorf("Updated = %d, want 1", result.Updated)
	}
}

func TestImportService_Preview_LowConfidenceReview(t *testing.T) {
	accountID := types.NewID()
	payeeID := types.NewID()

	// Same amount but very different date (> 3 days)
	existingTxn := makeTxnWithPayee(accountID, "2024-01-01", "-50.00", payeeID)
	payeeNames := map[string]string{payeeID.String(): "XYZZY Corp"}

	svc, _ := makeTestImportService(nil, nil, []*transaction.Transaction{existingTxn}, payeeNames, nil)

	// Import with same amount but different date (6 days apart) and different payee
	csv := "Date,Amount,Payee\n2024-01-07,-50.00,Totally Different\n"
	result, err := svc.Preview(t.Context(),
		strings.NewReader(csv), FormatCSV, accountID,
		ImportOptions{DuplicateHandling: DuplicateHandlingUpdate},
	)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	// Low confidence match (amount matches, date within window but > 3 days, different payee)
	if result.Rows[0].Action != ImportActionReview {
		t.Errorf("row 0 action = %q, want %q", result.Rows[0].Action, ImportActionReview)
	}
}

func TestImportResult_Counts(t *testing.T) {
	result := &ImportResult{
		Rows: []ImportRow{
			{Action: ImportActionNew, Record: &ImportRecord{Amount: makeMoney("-10.00")}},
			{Action: ImportActionNew, Record: &ImportRecord{Amount: makeMoney("-20.00")}},
			{Action: ImportActionMatch, Record: &ImportRecord{Amount: makeMoney("-30.00")}},
			{Action: ImportActionSkip, Record: &ImportRecord{Amount: makeMoney("-40.00")}},
			{Action: ImportActionReview, Record: &ImportRecord{Amount: makeMoney("-50.00")}},
		},
	}

	if result.NewCount() != 2 {
		t.Errorf("NewCount = %d, want 2", result.NewCount())
	}
	if result.MatchCount() != 1 {
		t.Errorf("MatchCount = %d, want 1", result.MatchCount())
	}
	if result.SkipCount() != 1 {
		t.Errorf("SkipCount = %d, want 1", result.SkipCount())
	}
	if result.ReviewCount() != 1 {
		t.Errorf("ReviewCount = %d, want 1", result.ReviewCount())
	}

	// Total amount excludes skipped
	total := result.TotalAmount()
	expected := makeMoney("-110.00")
	if !total.Equal(expected) {
		t.Errorf("TotalAmount = %s, want %s", total.String(), expected.String())
	}
}

func TestParseImportStatus(t *testing.T) {
	tests := []struct {
		input    string
		expected transaction.Status
	}{
		{"C", transaction.StatusCleared},
		{"c", transaction.StatusCleared},
		{"*", transaction.StatusCleared},
		{"R", transaction.StatusReconciled},
		{"r", transaction.StatusReconciled},
		{"X", transaction.StatusReconciled},
		{"x", transaction.StatusReconciled},
		{"U", transaction.StatusUncleared},
		{"", transaction.StatusUncleared},
		{"  ", transaction.StatusUncleared},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := parseImportStatus(tt.input)
			if got != tt.expected {
				t.Errorf("parseImportStatus(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestImportService_Execute_StatusFromImport(t *testing.T) {
	accountID := types.NewID()
	svc, creator := makeTestImportService(nil, nil, nil, nil, nil)

	result := &ImportResult{
		Rows: []ImportRow{
			{
				Record: &ImportRecord{
					Date:       makeDate("2024-01-15"),
					Amount:     makeMoney("-50.00"),
					Status:     "C",
					SourceLine: 1,
				},
				Match:  MatchResult{Confidence: MatchConfidenceNone},
				Action: ImportActionNew,
			},
		},
	}

	err := svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if len(creator.created) != 1 {
		t.Fatalf("created = %d, want 1", len(creator.created))
	}

	if creator.created[0].Status != transaction.StatusCleared {
		t.Errorf("status = %q, want %q", creator.created[0].Status, transaction.StatusCleared)
	}
}

func TestImportService_Execute_MemoAndCheckNumber(t *testing.T) {
	accountID := types.NewID()
	svc, creator := makeTestImportService(nil, nil, nil, nil, nil)

	result := &ImportResult{
		Rows: []ImportRow{
			{
				Record: &ImportRecord{
					Date:        makeDate("2024-01-15"),
					Amount:      makeMoney("-50.00"),
					Memo:        "Coffee and snacks",
					CheckNumber: "1234",
					SourceLine:  1,
				},
				Match:  MatchResult{Confidence: MatchConfidenceNone},
				Action: ImportActionNew,
			},
		},
	}

	err := svc.Execute(t.Context(), result, accountID)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	txn := creator.created[0]
	if !txn.Memo.Valid || txn.Memo.String != "Coffee and snacks" {
		t.Errorf("memo = %v, want %q", txn.Memo, "Coffee and snacks")
	}
	if !txn.CheckNumber.Valid || txn.CheckNumber.String != "1234" {
		t.Errorf("check_number = %v, want %q", txn.CheckNumber, "1234")
	}
}

// TestImportService_Execute_MatchCounts: a matched row counts as Updated only
// when MarkMatched changed it, and as Unchanged when it needed no change (it
// was counted as Updated before, HIGH-33). A failed mark counts as Failed and
// is returned.
func TestImportService_Execute_MatchCounts(t *testing.T) {
	accountID := types.NewID()
	changed := transaction.NewTransaction(accountID, makeDate("2024-01-15"), makeMoney("-50.00"))
	same := transaction.NewTransaction(accountID, makeDate("2024-01-16"), makeMoney("-60.00"))
	broken := transaction.NewTransaction(accountID, makeDate("2024-01-17"), makeMoney("-70.00"))
	svc, creator := makeTestImportService(nil, nil, nil, nil, nil)
	creator.unchanged = map[types.ID]bool{same.ID: true}
	creator.markErr = map[types.ID]error{broken.ID: errors.New("deliberate failure")}

	row := func(line int, txn *transaction.Transaction) ImportRow {
		return ImportRow{
			Record: &ImportRecord{Date: txn.Date, Amount: txn.Amount, BankReferenceID: "FIT", SourceLine: line},
			Match:  MatchResult{MatchedTransaction: txn, Confidence: MatchConfidenceHigh},
			Action: ImportActionMatch,
		}
	}
	result := &ImportResult{Rows: []ImportRow{
		row(2, changed), row(3, same), row(4, broken),
		{Record: &ImportRecord{SourceLine: 5}, Action: ImportActionMatch}, // no matched row
		{Record: &ImportRecord{SourceLine: 6}, Action: ImportActionSkip},
		{Record: &ImportRecord{SourceLine: 7}, Action: "bogus"}, // counts as failed, not as nothing
	}}
	err := svc.Execute(t.Context(), result, accountID)
	failed, ok := errors.AsType[*RowsFailedError](err)
	if !ok || failed.Failed != 3 || failed.Total != 5 {
		t.Fatalf("Execute() error = %v, want 3 of 5 rows failed", err)
	}
	if result.Updated != 1 || result.Unchanged != 1 || result.Failed != 3 || result.Skipped != 1 || result.Created != 0 {
		t.Errorf("Updated=%d Unchanged=%d Failed=%d Skipped=%d Created=%d; want 1, 1, 3, 1, 0",
			result.Updated, result.Unchanged, result.Failed, result.Skipped, result.Created)
	}
	if len(result.Errors) != 3 || !strings.HasPrefix(result.Errors[0], "row 4: ") ||
		!strings.HasPrefix(result.Errors[1], "row 5: ") || !strings.HasPrefix(result.Errors[2], "row 7: ") {
		t.Errorf("Errors = %q, want rows 4, 5 and 7", result.Errors)
	}

	// A second Execute of the same result counts again from zero.
	creator.markErr = nil
	result.Errors = nil
	if err := svc.Execute(t.Context(), result, accountID); err == nil {
		t.Fatal("second Execute() gave no error for the rows that cannot be written")
	}
	if result.Updated != 2 || result.Unchanged != 1 || result.Failed != 2 || result.Skipped != 1 {
		t.Errorf("second Execute: Updated=%d Unchanged=%d Failed=%d Skipped=%d; want 2, 1, 2, 1",
			result.Updated, result.Unchanged, result.Failed, result.Skipped)
	}
}

// TestImportService_Execute_SplitLineCategoryNotOnFile: a split line whose
// category is not on file refuses the row. Execute dropped the line before
// (HIGH-33): the other lines then did not add up to the row's amount, and with
// no line left the row went in as a plain row with no category.
func TestImportService_Execute_SplitLineCategoryNotOnFile(t *testing.T) {
	accountID := types.NewID()
	categories := map[string]types.ID{"Food": types.NewID()}
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"one line not on file":    {[]string{"Food", "Missing"}, `the category "Missing" of a split line is not on file`},
		"no line on file":         {[]string{"Nope", "Missing"}, `the category "Nope" of a split line is not on file`},
		"a line with no category": {[]string{"Food", ""}, "a split line has no category"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, creator := makeTestImportService(categories, nil, nil, nil, nil)
			rec := &ImportRecord{Date: makeDate("2024-01-15"), Amount: makeMoney("-10.00"), SourceLine: 7}
			for _, cat := range tc.lines {
				rec.Splits = append(rec.Splits, ImportSplit{Category: cat, Amount: makeMoney("-5.00")})
			}
			result := &ImportResult{Rows: []ImportRow{{Record: rec, Action: ImportActionNew}}}
			err := svc.Execute(t.Context(), result, accountID)
			if _, ok := errors.AsType[*RowsFailedError](err); !ok {
				t.Fatalf("Execute() error = %v, want a RowsFailedError", err)
			}
			if len(creator.created) != 0 || result.Created != 0 || result.Failed != 1 {
				t.Fatalf("created %d rows, Created=%d Failed=%d; want the row refused", len(creator.created), result.Created, result.Failed)
			}
			if len(result.Errors) != 1 || !strings.HasPrefix(result.Errors[0], "row 7: ") || !strings.Contains(result.Errors[0], tc.want) {
				t.Errorf("Errors = %q, want row 7: ...%s", result.Errors, tc.want)
			}
		})
	}
	// With no category resolver, no line can find its category: the row is
	// refused, not written as a plain row with no splits.
	creator := &mockTransactionCreator{}
	svc := NewImportService(nil, nil, nil, &mockTransactionStore{}, creator)
	rec := &ImportRecord{Date: makeDate("2024-01-15"), Amount: makeMoney("-10.00"), SourceLine: 3,
		Splits: []ImportSplit{{Category: "Food", Amount: makeMoney("-10.00")}}}
	result := &ImportResult{Rows: []ImportRow{{Record: rec, Action: ImportActionNew}}}
	if err := svc.Execute(t.Context(), result, accountID); err == nil || len(creator.created) != 0 {
		t.Errorf("Execute() with no category resolver = %v, created %d rows; want the row refused", err, len(creator.created))
	}
}

// TestImportService_Execute_TransferSplitLineRefused: a split row with a
// transfer line to an account that is not on file is refused with an error that
// names the account. Execute dropped the line before (HIGH-33): the other lines then did not add up to
// the row's amount, and the error did not tell why.
func TestImportService_Execute_TransferSplitLineRefused(t *testing.T) {
	accountID := types.NewID()
	categories := map[string]types.ID{"Food": types.NewID()}
	for name, line := range map[string]ImportSplit{
		"with no category": {TransferAccount: "Savings", Amount: makeMoney("-5.00")},
		"with a category":  {TransferAccount: "Savings", Category: "Food", Amount: makeMoney("-5.00")},
	} {
		t.Run(name, func(t *testing.T) {
			svc, creator := makeTestImportService(categories, nil, nil, nil, nil)
			rec := &ImportRecord{Date: makeDate("2024-01-15"), Amount: makeMoney("-10.00"), SourceLine: 4,
				Splits: []ImportSplit{{Category: "Food", Amount: makeMoney("-5.00")}, line}}
			result := &ImportResult{Rows: []ImportRow{{Record: rec, Action: ImportActionNew}}}
			if _, ok := errors.AsType[*RowsFailedError](svc.Execute(t.Context(), result, accountID)); !ok {
				t.Fatal("Execute() gave no RowsFailedError")
			}
			if len(creator.created) != 0 || result.Failed != 1 {
				t.Fatalf("created %d rows, Failed=%d; want the row refused", len(creator.created), result.Failed)
			}
			if want := `row 4: failed to build transaction: a split line is a transfer to "Savings"`; len(result.Errors) != 1 || !strings.HasPrefix(result.Errors[0], want) {
				t.Errorf("Errors = %q, want %s...", result.Errors, want)
			}
		})
	}
}
