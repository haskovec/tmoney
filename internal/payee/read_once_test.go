package payee

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

// TestService_ReadOnce_Property compares each answer of a ReadOnce copy with
// the one of the service, on random payees and aliases. The names differ only
// in case and in the spaces around them, so two or more payees fit a name.
func TestService_ReadOnce_Property(t *testing.T) {
	names := []string{"Cafe", " Cafe", "Cafe ", "\tCafe\u00a0", "cafe", "Cafe Uno", " Cafe Uno ", "Shop"}
	asked := append([]string{"", "  ", "CAFE", "Cafe  ", "Cafe Uno 12", "xCafe", "Shop 7", "Nothing"}, names...)
	matches := []MatchType{MatchTypeExact, MatchTypeContains, MatchTypeStartsWith, MatchTypeRegex}
	severalFit, byAlias := 0, 0
	for seed := range uint64(6) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 7))
			repo := NewRepository(createTestDB(t))
			var payees []*Payee
			for _, i := range r.Perm(len(names))[:3+r.IntN(4)] {
				p := NewPayee(names[i])
				if err := repo.Create(p); err != nil {
					t.Fatal(err)
				}
				payees = append(payees, p)
			}
			// Each pattern is different: two equal ones have no order.
			for _, i := range r.Perm(4)[:r.IntN(4)] {
				pattern := []string{"cafe", "Uno", "shop", "^x.*e$"}[i]
				insertAlias(t, repo, testAlias(payees[r.IntN(len(payees))].ID, pattern, matches[r.IntN(len(matches))]))
			}

			svc := NewService(repo)
			once := svc.ReadOnce()
			for _, name := range asked {
				want, wantErr := svc.ResolvePayee(name)
				got, gotErr := once.ResolvePayee(name)
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotErr, wantErr) {
					t.Errorf("ResolvePayee(%q): ReadOnce gives %+v, %v; the service gives %+v, %v", name, got, gotErr, want, wantErr)
				}
				_, wantErr = repo.GetByName(name)
				_, gotErr = once.repo.GetByName(name)
				if !reflect.DeepEqual(gotErr, wantErr) {
					t.Errorf("GetByName(%q): ReadOnce gives %v; the repository gives %v", name, gotErr, wantErr)
				}
				if wantErr != nil && want != nil {
					byAlias++
				}
				if want != nil && want.Name != name && wantErr == nil {
					severalFit++
				}
			}
			for _, id := range []types.ID{types.NilID, types.NewID(), payees[0].ID, payees[1].ID} {
				want, wantErr := svc.GetByID(id)
				got, gotErr := once.GetByID(id)
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotErr, wantErr) {
					t.Errorf("GetByID(%s): ReadOnce gives %+v, %v; the service gives %+v, %v", id, got, gotErr, want, wantErr)
				}
			}

			// The copy reads the lists one time, and WithTx reads again.
			added := NewPayee("Added")
			if err := repo.Create(added); err != nil {
				t.Fatal(err)
			}
			insertAlias(t, repo, testAlias(added.ID, "late alias", MatchTypeExact))
			for _, name := range []string{"Added", "late alias"} {
				if p, err := once.ResolvePayee(name); p != nil || err != nil {
					t.Errorf("the ReadOnce copy read again for %q: %v, %v", name, p, err)
				}
				if p, _ := once.InTx(repo.q()).ResolvePayee(name); p == nil {
					t.Errorf("InTx of a ReadOnce copy must read the database for %q", name)
				}
			}

			// A caller that changes its payee does not change the next answer.
			mine, err := once.GetByID(payees[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			byName, err := once.repo.GetByName(payees[0].Name)
			if err != nil {
				t.Fatal(err)
			}
			mine.Name, byName.Name = "Changed", "Changed"
			if again, _ := once.GetByID(payees[0].ID); again.Name != payees[0].Name {
				t.Errorf("a caller changed the payee of the list: %q", again.Name)
			}
		})
	}
	if severalFit == 0 || byAlias == 0 {
		t.Errorf("the random payees did not cover a name with spaces (%d) or an alias (%d)", severalFit, byAlias)
	}
}
