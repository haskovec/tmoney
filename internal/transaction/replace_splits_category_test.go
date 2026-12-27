package transaction

import (
	"errors"
	"reflect"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
)

// TestSplitWrites_CategorizedRow_Refused covers a point from the review of
// HIGH-07. CreateWithSplits, Update and UpdateWithSplits refused a category on
// a row with splits, but ReplaceSplits gave splits to a row with a category,
// and the row then counted its amount twice in a report. Now replaceSplits
// refuses it for both verbs that replace a split set, after the checks of the
// row's state: a void or reconciled row gives the error of its state, as
// Update does. Each refusal writes nothing.
func TestSplitWrites_CategorizedRow_Refused(t *testing.T) {
	type verb struct {
		name string
		run  func(svc *Service, row *Transaction, lines []*Split) error
	}
	verbs := []verb{
		{"ReplaceSplits", func(svc *Service, row *Transaction, lines []*Split) error {
			return svc.ReplaceSplits(t.Context(), row.ID, lines)
		}},
		{"UpdateWithSplits", func(svc *Service, row *Transaction, lines []*Split) error {
			return svc.UpdateWithSplits(t.Context(), row, lines)
		}},
	}
	states := []struct {
		name  string
		setup func(t *testing.T, svc *Service, repo *Repository, id types.ID)
		want  func(err error) bool
	}{
		{
			name:  "open row",
			setup: func(*testing.T, *Service, *Repository, types.ID) {},
			want:  errorIs[*HasSplitsError],
		},
		{
			name: "reconciled row",
			setup: func(t *testing.T, _ *Service, repo *Repository, id types.ID) {
				if err := repo.UpdateStatus(t.Context(), id, StatusReconciled); err != nil {
					t.Fatalf("reconcile the row: %v", err)
				}
			},
			want: errorIs[*IsReconciledError],
		},
		{
			name: "void row",
			setup: func(t *testing.T, svc *Service, _ *Repository, id types.ID) {
				if err := svc.VoidTransaction(t.Context(), id); err != nil {
					t.Fatalf("void the row: %v", err)
				}
			},
			want: errorIs[*IsVoidError],
		},
	}
	for _, v := range verbs {
		for _, st := range states {
			t.Run(v.name+"/"+st.name, func(t *testing.T) {
				database := createTestDB(t)
				repo := NewRepository(database)
				accounts := account.NewRepository(database)
				categories := category.NewRepository(database)
				svc := NewService(repo, NewSplitRepository(database), payee.NewRepository(database), accounts, nil, database)

				checking := createTestAccount(t, accounts, "Checking")
				food := category.NewCategory("Food", category.TypeExpense)
				household := category.NewCategory("Household", category.TypeExpense)
				for _, c := range []*category.Category{food, household} {
					if err := categories.Create(t.Context(), c); err != nil {
						t.Fatalf("create category: %v", err)
					}
				}
				row := NewTransaction(checking.ID, types.Today(), types.MustNewMoney("-100.00"))
				row.SetCategory(food.ID)
				if err := svc.Create(t.Context(), row); err != nil {
					t.Fatalf("Create: %v", err)
				}
				st.setup(t, svc, repo, row.ID)

				before := readRowAndSplits(t, svc, row.ID)
				edit := *before.row
				edit.Amount = types.MustNewMoney("-100.00")
				edit.SetCategory(food.ID)
				lines := []*Split{
					NewSplit(row.ID, food.ID, types.MustNewMoney("-60.00")),
					NewSplit(row.ID, household.ID, types.MustNewMoney("-40.00")),
				}
				err := v.run(svc, &edit, lines)
				if !st.want(err) {
					t.Fatalf("%s error = %v (%T), want the refusal for a %s", v.name, err, err, st.name)
				}
				if got := readRowAndSplits(t, svc, row.ID); !reflect.DeepEqual(got, before) {
					t.Errorf("a refused %s wrote:\ngot  %+v, %d splits\nwant %+v, %d splits",
						v.name, got.row, len(got.splits), before.row, len(before.splits))
				}
			})
		}
	}
}

type rowAndSplits struct {
	row    *Transaction
	splits []*Split
}

func readRowAndSplits(t *testing.T, svc *Service, id types.ID) rowAndSplits {
	t.Helper()
	row, err := svc.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	splits, err := svc.GetSplits(t.Context(), id)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	return rowAndSplits{row: row, splits: splits}
}

func errorIs[E error](err error) bool {
	var target E
	return errors.As(err, &target)
}
