package payee

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/haskovec/tmoney/internal/types"
)

// autoCreateMethods are the two ways that a write creates a payee by name.
var autoCreateMethods = map[string]func(*Service, context.Context, string) (*Payee, bool, error){
	"GetOrCreate":     (*Service).GetOrCreate,
	"ResolveOrCreate": (*Service).ResolveOrCreate,
}

// TestAutoCreate_Property gives each method random names, with spaces around
// them, blank names and names near the length limit. A name that Validate
// refuses is an error and writes nothing. Each other name gives the payee of
// the name without the spaces, and creates it only the first time.
func TestAutoCreate_Property(t *testing.T) {
	spaces := []string{"", " ", "  ", "\t", "\n", " \t ", "\u00a0"}
	cores := []string{"", "Shop", "Corner  Shop", "Café", "O'Brien",
		strings.Repeat("a", MaxNameLength), strings.Repeat("é", MaxNameLength),
		strings.Repeat("a", MaxNameLength+1), strings.Repeat("é", MaxNameLength+1)}

	for method, call := range autoCreateMethods {
		t.Run(method, func(t *testing.T) {
			svc := newTestService(t)
			rng := rand.New(rand.NewPCG(2026, 5))
			onFile := map[string]types.ID{}
			for range 200 {
				core := cores[rng.IntN(len(cores))]
				name := spaces[rng.IntN(len(spaces))] + core + spaces[rng.IntN(len(spaces))]

				p, created, err := call(svc, t.Context(), name)
				if core == "" || utf8.RuneCountInString(core) > MaxNameLength {
					if _, ok := errors.AsType[types.ValidationErrors](err); !ok {
						t.Fatalf("%q: error = %v, want ValidationErrors", name, err)
					}
				} else {
					if err != nil {
						t.Fatalf("%q: %v", name, err)
					}
					id, known := onFile[core]
					if created == known {
						t.Fatalf("%q: created = %v, on file before = %v", name, created, known)
					}
					if p.Name != core || (known && p.ID != id) {
						t.Fatalf("%q: got payee %q (%s), want %q (%s)", name, p.Name, p.ID, core, id)
					}
					onFile[core] = p.ID
				}

				payees, err := svc.List(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if len(payees) != len(onFile) {
					t.Fatalf("after %q: %d payees on file, want %d", name, len(payees), len(onFile))
				}
			}
		})
	}
}

// TestAutoCreate_FindsAPayeeThatValidateRefuses: a file from before the check
// can hold a name with spaces around it, or one that is too long. The name
// still finds that payee, and makes no second one.
func TestAutoCreate_FindsAPayeeThatValidateRefuses(t *testing.T) {
	long := strings.Repeat("x", MaxNameLength+1)
	for method, call := range autoCreateMethods {
		for _, tc := range []struct{ stored, typed string }{
			{" Shop ", " Shop "},
			{" Shop ", "Shop"},
			{"\tShop", " Shop"},
			{"\u2003Shop\u3000", "Shop"},
			{long, long},
			{long, " " + long},
		} {
			t.Run(method, func(t *testing.T) {
				repo := NewRepository(createTestDB(t))
				old := NewPayee(tc.stored)
				if err := repo.Create(t.Context(), old); err != nil {
					t.Fatal(err)
				}
				p, created, err := call(NewService(repo, repo.db), t.Context(), tc.typed)
				if err != nil {
					t.Fatalf("%q with %q on file: %v", tc.typed, tc.stored, err)
				}
				if created || p.ID != old.ID {
					t.Fatalf("%q with %q on file: created = %v, payee %q", tc.typed, tc.stored, created, p.Name)
				}
			})
		}
	}
}

// TestGetByName_PrefersTheExactName: when a file holds a name with and without
// spaces around it, each name finds its own payee; another spelling finds the
// name without the spaces.
func TestGetByName_PrefersTheExactName(t *testing.T) {
	repo := NewRepository(createTestDB(t))
	for _, name := range []string{" Shop ", "Shop"} {
		if err := repo.Create(t.Context(), NewPayee(name)); err != nil {
			t.Fatal(err)
		}
	}
	for typed, want := range map[string]string{" Shop ": " Shop ", "Shop": "Shop", "  Shop": "Shop"} {
		p, err := repo.GetByName(t.Context(), typed)
		if err != nil {
			t.Fatalf("%q: %v", typed, err)
		}
		if p.Name != want {
			t.Errorf("GetByName(%q) = %q, want %q", typed, p.Name, want)
		}
	}
}

// TestNameSpaces_AreTheSpacesOfTrimSpace: GetByName ignores the same
// characters around a stored name as strings.TrimSpace does around a typed one.
func TestNameSpaces_AreTheSpacesOfTrimSpace(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) != strings.ContainsRune(nameSpaces, r) {
			t.Errorf("%U: a space for TrimSpace = %v, in nameSpaces = %v", r, unicode.IsSpace(r), !unicode.IsSpace(r))
		}
	}
}

// TestAutoCreate_BlankNameFindsNoBlankPayee: a file from before the check can
// hold a payee with a blank name. A blank name is still refused.
func TestAutoCreate_BlankNameFindsNoBlankPayee(t *testing.T) {
	for method, call := range autoCreateMethods {
		t.Run(method, func(t *testing.T) {
			repo := NewRepository(createTestDB(t))
			if err := repo.Create(t.Context(), NewPayee("  ")); err != nil {
				t.Fatal(err)
			}
			if p, _, err := call(NewService(repo, repo.db), t.Context(), "  "); err == nil {
				t.Fatalf("a blank name gave the payee %q, want an error", p.Name)
			}
		})
	}
}

// TestResolve_SpacesAroundANameThatAnAliasMatches: the spaces around a name do
// not hide it from an alias, of any match type, so it makes no new payee.
func TestResolve_SpacesAroundANameThatAnAliasMatches(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		match   MatchType
	}{
		{"AMZN", MatchTypeExact},
		{"AMZ", MatchTypeStartsWith},
		{"MZ", MatchTypeContains},
		{"^AMZN$", MatchTypeRegex},
	} {
		t.Run(string(tc.match), func(t *testing.T) {
			repo := NewRepository(createTestDB(t))
			svc := NewService(repo, repo.db)
			want := NewPayee("Amazon")
			if err := repo.Create(t.Context(), want); err != nil {
				t.Fatal(err)
			}
			insertAlias(t, repo, testAlias(want.ID, tc.pattern, tc.match))
			for _, name := range []string{"AMZN", " AMZN ", "\tAMZN"} {
				if p, err := svc.ResolvePayee(t.Context(), name); err != nil || p == nil || p.ID != want.ID {
					t.Errorf("ResolvePayee(%q) = %v, %v; want Amazon", name, p, err)
				}
				p, created, err := svc.ResolveOrCreate(t.Context(), name)
				if err != nil {
					t.Fatalf("ResolveOrCreate(%q): %v", name, err)
				}
				if created || p.ID != want.ID {
					t.Errorf("ResolveOrCreate(%q): created = %v, payee %q; want Amazon", name, created, p.Name)
				}
			}
			if payees, err := svc.List(t.Context()); err != nil || len(payees) != 1 {
				t.Errorf("%d payees on file (%v), want 1", len(payees), err)
			}
		})
	}
}

// TestResolvePayee_BlankNameMatchesNoAlias: an alias that matches any text
// does not give a blank name a payee.
func TestResolvePayee_BlankNameMatchesNoAlias(t *testing.T) {
	repo := NewRepository(createTestDB(t))
	p := NewPayee("Anything")
	if err := repo.Create(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	insertAlias(t, repo, testAlias(p.ID, ".*", MatchTypeRegex))
	for _, name := range []string{"", "  "} {
		if got, err := NewService(repo, repo.db).ResolvePayee(t.Context(), name); err != nil || got != nil {
			t.Errorf("ResolvePayee(%q) = %v, %v; want no payee", name, got, err)
		}
	}
}
