package price

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// editModelRow is what the model of TestEditPrice_MovesOnlyItsRow_Property
// expects of a stored row.
type editModelRow struct {
	id     types.ID
	price  types.Money
	source Source
}

// editPropertyDays is the number of dates that the rows and the edits use.
// Few dates make an edit onto a date that already has a price frequent.
const editPropertyDays = 6

// TestEditPrice_MovesOnlyItsRow_Property stores random prices of two
// securities and makes random edits of random rows, to random dates. An edit
// to its own date or to a free date changes only its row, which keeps its ID;
// an edit to a date that has a price of the security is refused with
// AlreadyExistsError and changes nothing. A model of the rows gives the
// expected history after each edit.
func TestEditPrice_MovesOnlyItsRow_Property(t *testing.T) {
	const seeds, editsPerSeed = 8, 12
	moved, refused := 0, 0
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 0x48343021)) // "H40!"
			svc, _, secRepo := setupRefreshTest(t)
			secs := []*security.Security{
				mustCreateSecurity(t, secRepo, "EDA", "USD"),
				mustCreateSecurity(t, secRepo, "EDB", "USD"),
			}

			model := map[types.ID]map[types.Date]editModelRow{}
			for _, sec := range secs {
				model[sec.ID] = map[types.Date]editModelRow{}
				for day := range editPropertyDays {
					if rng.IntN(2) == 0 {
						continue
					}
					p := NewPrice(sec.ID, refreshPropertyBase.AddDays(day), randomCents(rng), SourceAPI)
					if err := svc.AddPrice(t.Context(), p); err != nil {
						t.Fatalf("AddPrice: %v", err)
					}
					model[sec.ID][p.Date] = editModelRow{id: p.ID, price: p.Price, source: p.Source}
				}
			}

			for range editsPerSeed {
				sec := secs[rng.IntN(len(secs))]
				from, row, ok := randomModelRow(rng, model[sec.ID])
				if !ok {
					continue
				}
				to := refreshPropertyBase.AddDays(rng.IntN(editPropertyDays))
				edit := NewPrice(sec.ID, to, randomCents(rng), SourceManual)
				edit.ID = row.id

				err := svc.EditPrice(t.Context(), edit)

				_, taken := model[sec.ID][to]
				if !to.Equal(from) && taken {
					if _, ok := errors.AsType[*AlreadyExistsError](err); !ok {
						t.Fatalf("edit of %s to %s, a date with a price: err = %v, want AlreadyExistsError", from, to, err)
					}
					refused++
				} else {
					if err != nil {
						t.Fatalf("edit of %s to %s: %v", from, to, err)
					}
					delete(model[sec.ID], from)
					model[sec.ID][to] = editModelRow{id: row.id, price: edit.Price, source: SourceManual}
					moved++
				}

				for _, s := range secs {
					assertHistoryIsModel(t, svc, s, model[s.ID])
				}
			}
		})
	}
	if moved == 0 || refused == 0 {
		t.Fatalf("the generator made %d moves and %d refusals; it must make both", moved, refused)
	}
}

// randomModelRow picks a random row of rows, in date order so that a seed
// always picks the same row.
func randomModelRow(rng *rand.Rand, rows map[types.Date]editModelRow) (types.Date, editModelRow, bool) {
	if len(rows) == 0 {
		return types.Date{}, editModelRow{}, false
	}
	var dates []types.Date
	for day := range editPropertyDays {
		if d := refreshPropertyBase.AddDays(day); hasDate(rows, d) {
			dates = append(dates, d)
		}
	}
	d := dates[rng.IntN(len(dates))]
	return d, rows[d], true
}

func hasDate(rows map[types.Date]editModelRow, d types.Date) bool {
	_, ok := rows[d]
	return ok
}

// assertHistoryIsModel fails unless the stored prices of sec are the rows of
// the model: the same dates, IDs, prices and sources.
func assertHistoryIsModel(t *testing.T, svc *Service, sec *security.Security, want map[types.Date]editModelRow) {
	t.Helper()
	got, err := svc.GetPriceHistory(t.Context(), sec.ID, nil, nil)
	if err != nil {
		t.Fatalf("GetPriceHistory(%s): %v", sec.Ticker, err)
	}
	if len(got) != len(want) {
		t.Fatalf("%s has %d prices, want %d", sec.Ticker, len(got), len(want))
	}
	for _, p := range got {
		w, ok := want[p.Date]
		if !ok {
			t.Fatalf("%s has a price on %s, want none", sec.Ticker, p.Date)
		}
		if p.ID != w.id || !p.Price.Equal(w.price) || p.Source != w.source {
			t.Fatalf("%s on %s = %v %s %s, want %v %s %s", sec.Ticker, p.Date, p.ID, p.Price, p.Source, w.id, w.price, w.source)
		}
	}
}

func TestEditPrice_RowNotStored(t *testing.T) {
	svc, _, secRepo := setupRefreshTest(t)
	sec := mustCreateSecurity(t, secRepo, "EDA", "USD")
	p := NewPrice(sec.ID, refreshPropertyBase, types.MustNewMoney("10.00"), SourceManual)
	if err := svc.AddPrice(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeletePrice(t.Context(), p.ID); err != nil {
		t.Fatal(err)
	}

	err := svc.EditPrice(t.Context(), p)

	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Fatalf("edit of a deleted row: err = %v, want NotFoundError", err)
	}
	assertHistoryIsModel(t, svc, sec, nil)
}

func TestEditPrice_RowOfAnotherSecurity(t *testing.T) {
	svc, _, secRepo := setupRefreshTest(t)
	secA := mustCreateSecurity(t, secRepo, "EDA", "USD")
	secB := mustCreateSecurity(t, secRepo, "EDB", "USD")
	p := NewPrice(secA.ID, refreshPropertyBase, types.MustNewMoney("10.00"), SourceAPI)
	if err := svc.AddPrice(t.Context(), p); err != nil {
		t.Fatal(err)
	}

	edit := NewPrice(secB.ID, refreshPropertyBase.AddDays(1), types.MustNewMoney("11.00"), SourceManual)
	edit.ID = p.ID
	if err := svc.EditPrice(t.Context(), edit); err == nil {
		t.Fatal("an edit that names another security was accepted")
	}

	assertHistoryIsModel(t, svc, secA, map[types.Date]editModelRow{
		p.Date: {id: p.ID, price: p.Price, source: SourceAPI},
	})
	assertHistoryIsModel(t, svc, secB, nil)
}

func TestEditPrice_HiddenSecurity(t *testing.T) {
	svc, _, secRepo := setupRefreshTest(t)
	sec := mustCreateSecurity(t, secRepo, "EDA", "USD")
	p := NewPrice(sec.ID, refreshPropertyBase, types.MustNewMoney("10.00"), SourceAPI)
	if err := svc.AddPrice(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := security.NewService(secRepo, svc.db).Hide(t.Context(), sec.ID); err != nil {
		t.Fatal(err)
	}

	edit := NewPrice(sec.ID, p.Date, types.MustNewMoney("11.00"), SourceManual)
	edit.ID = p.ID
	if _, ok := errors.AsType[*HiddenSecurityError](svc.EditPrice(t.Context(), edit)); !ok {
		t.Fatal("an edit of a hidden security's price was not refused with HiddenSecurityError")
	}
}

func TestEditPrice_InvalidPrice(t *testing.T) {
	svc, _, secRepo := setupRefreshTest(t)
	sec := mustCreateSecurity(t, secRepo, "EDA", "USD")
	p := NewPrice(sec.ID, refreshPropertyBase, types.MustNewMoney("10.00"), SourceAPI)
	if err := svc.AddPrice(t.Context(), p); err != nil {
		t.Fatal(err)
	}

	edit := NewPrice(sec.ID, p.Date, types.ZeroMoney, SourceManual)
	edit.ID = p.ID
	if _, ok := errors.AsType[*types.ServiceValidationError](svc.EditPrice(t.Context(), edit)); !ok {
		t.Fatal("an edit to a price of 0 was not refused with ServiceValidationError")
	}
}
