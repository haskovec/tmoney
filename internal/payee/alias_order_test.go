package payee

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// TestResolvePayee_MostSpecificAlias: when two aliases fit a name, the more
// specific one gives the payee, and the alphabet does not decide.
func TestResolvePayee_MostSpecificAlias(t *testing.T) {
	type alias struct {
		pattern string
		match   MatchType
	}
	tests := []struct {
		name        string
		input       string
		best, other alias
	}{
		{"longer contains", "CONTOSO MARKET 12", alias{"contoso market", MatchTypeContains}, alias{"contoso", MatchTypeContains}},
		{"longer starts_with", "contoso fuel 7", alias{"CONTOSO FUEL", MatchTypeStartsWith}, alias{"CONTOSO", MatchTypeStartsWith}},
		{"longer contains before starts_with", "contoso fuel 7", alias{"oso fuel", MatchTypeContains}, alias{"contoso", MatchTypeStartsWith}},
		{"starts_with before contains of the same length", "zed cab", alias{"zed", MatchTypeStartsWith}, alias{"cab", MatchTypeContains}},
		{"exact before a pattern of the same length", "zed", alias{"zed", MatchTypeExact}, alias{"ZED", MatchTypeStartsWith}},
		{"any text pattern before regex", "zed cab", alias{"zed", MatchTypeContains}, alias{"^.*[a-z]+.*$", MatchTypeRegex}},
		{"longer regex", "zed cab", alias{"^zed c.b$", MatchTypeRegex}, alias{".*", MatchTypeRegex}},
		{"length in characters, not in bytes", "zedx \u00e9\u00e9\u00e9", alias{"zedx", MatchTypeContains}, alias{"\u00e9\u00e9\u00e9", MatchTypeContains}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := NewRepository(createTestDB(t))
			best, other := NewPayee("Best"), NewPayee("Other")
			for _, p := range []*Payee{best, other} {
				if err := repo.Create(t.Context(), p); err != nil {
					t.Fatal(err)
				}
			}
			insertAlias(t, repo, testAlias(other.ID, tt.other.pattern, tt.other.match))
			insertAlias(t, repo, testAlias(best.ID, tt.best.pattern, tt.best.match))
			for _, a := range []alias{tt.best, tt.other} {
				if !(&Alias{Pattern: a.pattern, MatchType: a.match}).MatchesCaseInsensitive(tt.input) {
					t.Fatalf("alias %q does not match %q, so the case tests nothing", a.pattern, tt.input)
				}
			}
			got, err := NewService(repo, repo.db).ResolvePayee(t.Context(), tt.input)
			if err != nil || got == nil || got.ID != best.ID {
				t.Errorf("ResolvePayee(%q) = %+v, %v; want the payee of %q", tt.input, got, err, tt.best.pattern)
			}
		})
	}
}

// TestFindPayeeByPattern_Order_Property compares the payee with the one that
// a pairwise statement of the rule picks, on random aliases. The rule must
// pick exactly one alias, and the order of the rows in the file must not
// change the answer.
func TestFindPayeeByPattern_Order_Property(t *testing.T) {
	patterns := []string{"a", "A", "b", "ab", "AB", "ba", "aba", "bab", "a.*", "^a", "b$", ".*"}
	matches := []MatchType{MatchTypeExact, MatchTypeContains, MatchTypeStartsWith, MatchTypeRegex}
	inputs := []string{"a", "b", "ab", "aba", "abab", "bab", "xaby", "zz"}
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// The rank of each match type: a type with a lower rank is always better.
	rank := map[MatchType]int{MatchTypeExact: 0, MatchTypeStartsWith: 1, MatchTypeContains: 1, MatchTypeRegex: 2}
	better := func(a, b *Alias) bool {
		if rank[a.MatchType] != rank[b.MatchType] {
			return rank[a.MatchType] < rank[b.MatchType]
		}
		if len(a.Pattern) != len(b.Pattern) { // the patterns are ASCII
			return len(a.Pattern) > len(b.Pattern)
		}
		if a.MatchType != b.MatchType {
			return a.MatchType == MatchTypeStartsWith
		}
		if a.Pattern != b.Pattern {
			return a.Pattern < b.Pattern
		}
		if !a.CreatedAt.Time().Equal(b.CreatedAt.Time()) {
			return a.CreatedAt.Time().Before(b.CreatedAt.Time())
		}
		return a.ID.String() < b.ID.String()
	}

	several, ties := 0, 0
	for seed := range uint64(12) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 11))
			repo := NewRepository(createTestDB(t))
			names := map[types.ID]string{}
			var aliases []*Alias
			for i := range 14 {
				p := NewPayee(fmt.Sprintf("Payee %02d", i))
				if err := repo.Create(t.Context(), p); err != nil {
					t.Fatal(err)
				}
				names[p.ID] = p.Name
				a := testAlias(p.ID, patterns[r.IntN(len(patterns))], matches[r.IntN(len(matches))])
				a.CreatedAt = types.Timestamp(created.Add(time.Duration(r.IntN(2)) * time.Hour))
				aliases = append(aliases, a)
				if r.IntN(3) == 0 && i > 0 { // an equal alias of another payee
					a.Pattern, a.MatchType = aliases[i-1].Pattern, aliases[i-1].MatchType
				}
			}

			for round := range 2 {
				if _, err := repo.q().ExecContext(t.Context(), `DELETE FROM payee_aliases`); err != nil {
					t.Fatal(err)
				}
				for _, i := range r.Perm(len(aliases)) {
					insertAlias(t, repo, aliases[i])
				}
				once := repo.ReadOnce()
				for _, input := range inputs {
					var want *Alias
					fit := 0
					for _, a := range aliases {
						if !a.MatchesCaseInsensitive(input) {
							continue
						}
						fit++
						if want != nil && a.Pattern == want.Pattern && a.MatchType == want.MatchType {
							ties++
						}
						if want == nil || better(a, want) {
							want = a
						}
					}
					if fit > 1 {
						several++
					}
					for kind, from := range map[string]*Repository{"repository": repo, "ReadOnce": once} {
						got, err := from.FindPayeeByPattern(t.Context(), input)
						if err != nil {
							t.Fatal(err)
						}
						if want == nil {
							if got != nil {
								t.Errorf("%s, round %d: %q gives %s; want no payee", kind, round, input, got.Name)
							}
							continue
						}
						if got == nil || got.ID != want.PayeeID {
							t.Errorf("%s, round %d: %q gives %+v; want %s (alias %q, %s)",
								kind, round, input, got, names[want.PayeeID], want.Pattern, want.MatchType)
						}
					}
				}
			}
		})
	}
	if several == 0 || ties == 0 {
		t.Errorf("the random aliases did not cover a name that fits several aliases (%d) or two equal aliases (%d)", several, ties)
	}
}
