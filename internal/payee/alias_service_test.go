package payee

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// aliasPayees makes one payee for each name.
func aliasPayees(t *testing.T, repo *Repository, names ...string) []*Payee {
	t.Helper()
	var payees []*Payee
	for _, name := range names {
		p := NewPayee(name)
		if err := repo.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		payees = append(payees, p)
	}
	return payees
}

func TestAddAlias_Refusals(t *testing.T) {
	type alias struct {
		pattern string
		match   MatchType
	}
	tests := []struct {
		name   string
		onFile []alias // aliases of the other payee, "Contoso"
		add    alias   // for the payee "Fabrikam"
		want   string  // in the error; "" when the alias is accepted
		stored string  // the pattern on file, when the alias is accepted
	}{
		{name: "empty", add: alias{"", MatchTypeContains}, want: "pattern"},
		{name: "blank exact", add: alias{" \t", MatchTypeExact}, want: "pattern"},
		{name: "blank contains", add: alias{"  ", MatchTypeContains}, want: "pattern"},
		{name: "blank regex", add: alias{" ", MatchTypeRegex}, want: "pattern"},
		{name: "too long", add: alias{strings.Repeat("x", MaxPatternLength+1), MatchTypeContains}, want: "pattern"},
		{name: "longest", add: alias{strings.Repeat("\u00e9", MaxPatternLength), MatchTypeContains}, stored: strings.Repeat("\u00e9", MaxPatternLength)},
		{name: "unknown match type", add: alias{"x", "ends_with"}, want: "match_type"},
		{name: "regex that does not compile", add: alias{"FAB(", MatchTypeRegex}, want: "missing closing"},
		{name: "text that is not a regex", add: alias{"FAB(", MatchTypeContains}, stored: "FAB("},
		{name: "same pattern", onFile: []alias{{"fab", MatchTypeContains}}, add: alias{"fab", MatchTypeContains}, want: `payee "Contoso" already has the alias "fab" (contains)`},
		{name: "same text in another case", onFile: []alias{{"FAB", MatchTypeStartsWith}}, add: alias{"fab", MatchTypeStartsWith}, want: `"FAB" (starts-with)`},
		{name: "same exact text with spaces", onFile: []alias{{"FAB", MatchTypeExact}}, add: alias{" fab ", MatchTypeExact}, want: "already has"},
		{name: "same text, another match type", onFile: []alias{{"FAB", MatchTypeContains}}, add: alias{"FAB", MatchTypeExact}, stored: "FAB"},
		{name: "same regex", onFile: []alias{{`^f\d`, MatchTypeRegex}}, add: alias{`^f\d`, MatchTypeRegex}, want: "already has"},
		{name: "case changes a regex", onFile: []alias{{`^f\d`, MatchTypeRegex}}, add: alias{`^f\D`, MatchTypeRegex}, stored: `^f\D`},
		{name: "exact name of another payee", add: alias{" Contoso", MatchTypeExact}, want: "name of another payee"},
		{name: "another payee's name in another case", add: alias{"CONTOSO", MatchTypeExact}, stored: "CONTOSO"},
		{name: "text in another payee's name", add: alias{"Contoso", MatchTypeStartsWith}, stored: "Contoso"},
		{name: "the payee's own name", add: alias{"Fabrikam", MatchTypeExact}, stored: "Fabrikam"},
		{name: "space after starts_with stays", add: alias{" fab ", MatchTypeStartsWith}, stored: "fab "},
		{name: "spaces of contains stay", add: alias{" fab ", MatchTypeContains}, stored: " fab "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newTestService(t)
			repo := svc.repo
			payees := aliasPayees(t, repo, "Contoso", "Fabrikam")
			for _, a := range tt.onFile {
				if _, err := svc.AddAlias(t.Context(), payees[0].ID, a.pattern, a.match); err != nil {
					t.Fatal(err)
				}
			}
			got, err := svc.AddAlias(t.Context(), payees[1].ID, tt.add.pattern, tt.add.match)
			onFile, listErr := svc.ListAliases(t.Context())
			if listErr != nil {
				t.Fatal(listErr)
			}
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("AddAlias() error = %v, want one with %q", err, tt.want)
				}
				if len(onFile) != len(tt.onFile) {
					t.Errorf("%d aliases on file after a refusal, want %d", len(onFile), len(tt.onFile))
				}
				return
			}
			if err != nil {
				t.Fatalf("AddAlias() error = %v", err)
			}
			i := slices.IndexFunc(onFile, func(a *Alias) bool { return a.ID == got.ID })
			if i < 0 {
				t.Fatal("the alias is not on file")
			}
			if a := onFile[i]; a.Pattern != tt.stored || a.MatchType != tt.add.match || a.PayeeID != payees[1].ID {
				t.Errorf("alias on file = %+v, want pattern %q", a, tt.stored)
			}
		})
	}
}

func TestAddAlias_MissingPayee(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.AddAlias(t.Context(), types.NewID(), "fab", MatchTypeContains)
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Errorf("AddAlias() error = %v, want a NotFoundError", err)
	}
}

func TestDeleteAlias(t *testing.T) {
	svc := newTestService(t)
	repo := svc.repo
	p := aliasPayees(t, repo, "Contoso")[0]
	gone, err := svc.AddAlias(t.Context(), p.ID, "cts", MatchTypeContains)
	if err != nil {
		t.Fatal(err)
	}
	stays, err := svc.AddAlias(t.Context(), p.ID, "cnt", MatchTypeContains)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.DeleteAlias(t.Context(), gone.ID)
	if err != nil || got.Pattern != "cts" {
		t.Fatalf("DeleteAlias() = %+v, %v", got, err)
	}
	left, err := svc.ListAliases(t.Context())
	if err != nil || len(left) != 1 || left[0].ID != stays.ID {
		t.Errorf("aliases after the delete = %+v, %v; want only %q", left, err, stays.Pattern)
	}
	if _, err := svc.DeleteAlias(t.Context(), gone.ID); err == nil {
		t.Error("a second delete gave no error")
	} else if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Errorf("second delete error = %v, want a NotFoundError", err)
	}
}

// TestAliasWrites_JoinCallerTx: a bound service writes in the transaction of
// its caller, so the caller's rollback takes the alias back.
func TestAliasWrites_JoinCallerTx(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	svc := NewService(repo, database)
	p := aliasPayees(t, repo, "Contoso")[0]
	kept, err := svc.AddAlias(t.Context(), p.ID, "cts", MatchTypeContains)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	err = database.WithTx(t.Context(), func(tx db.Queryer) error {
		if _, err := svc.InTx(tx).AddAlias(t.Context(), p.ID, "cnt", MatchTypeContains); err != nil {
			return err
		}
		if _, err := svc.InTx(tx).DeleteAlias(t.Context(), kept.ID); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	left, err := svc.ListAliases(t.Context())
	if err != nil || len(left) != 1 || left[0].ID != kept.ID {
		t.Errorf("aliases after the rollback = %+v, %v; want only %q", left, err, kept.Pattern)
	}
}

// TestAddAlias_Property adds and deletes random aliases. A new alias goes in
// only when no alias on file is the same one, and each accepted exact alias
// gives its payee for its own pattern, in the letter case that it has.
func TestAddAlias_Property(t *testing.T) {
	names := []string{"Shop", "shop", "Cafe", "Cafe Uno"}
	patterns := []string{"", " ", "shop", "SHOP", " Shop", "Shop ", "cafe", "Cafe", "CAFE UNO", `\d`, `\D`, "("}
	accepted, taken, named, deleted := 0, 0, 0, 0
	for seed := range uint64(8) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 23))
			svc := newTestService(t)
			repo := svc.repo
			payees := aliasPayees(t, repo, names...)
			for range 40 {
				before, err := svc.ListAliases(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if len(before) > 0 && r.IntN(4) == 0 {
					if _, err := svc.DeleteAlias(t.Context(), before[r.IntN(len(before))].ID); err != nil {
						t.Fatal(err)
					}
					deleted++
					continue
				}
				p := payees[r.IntN(len(payees))]
				mt := matchTypes[r.IntN(len(matchTypes))]
				a, err := svc.AddAlias(t.Context(), p.ID, patterns[r.IntN(len(patterns))], mt)
				if _, ok := errors.AsType[*AliasTakenError](err); ok {
					taken++
				} else if _, ok := errors.AsType[*AliasIsPayeeNameError](err); ok {
					named++
				} else if err == nil {
					accepted++
					if mt == MatchTypeExact {
						got, err := svc.ResolvePayee(t.Context(), a.Pattern)
						if err != nil || got == nil || got.ID != p.ID {
							t.Errorf("exact alias %q of %q gives %+v, %v", a.Pattern, p.Name, got, err)
						}
					}
				}
			}
			all, err := svc.ListAliases(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, a := range all {
				key := string(a.MatchType) + "|" + a.Pattern
				if a.MatchType != MatchTypeRegex {
					key = strings.ToLower(key)
				}
				if seen[key] {
					t.Errorf("two aliases on file are %s", key)
				}
				seen[key] = true
				if strings.TrimSpace(a.Pattern) == "" || a.Pattern == "(" && a.MatchType == MatchTypeRegex {
					t.Errorf("the alias %q (%s) is on file", a.Pattern, a.MatchType)
				}
			}
		})
	}
	if accepted == 0 || taken == 0 || named == 0 || deleted == 0 {
		t.Errorf("the random aliases did not cover each case: %d accepted, %d taken, %d named, %d deleted", accepted, taken, named, deleted)
	}
}

func TestParseMatchType(t *testing.T) {
	for in, want := range map[string]MatchType{
		"exact": MatchTypeExact, "Contains": MatchTypeContains, "regex": MatchTypeRegex,
		"starts-with": MatchTypeStartsWith, "starts_with": MatchTypeStartsWith,
	} {
		if got, err := ParseMatchType(in); err != nil || got != want {
			t.Errorf("ParseMatchType(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ends-with"} {
		if got, err := ParseMatchType(in); err == nil {
			t.Errorf("ParseMatchType(%q) = %q, want an error", in, got)
		}
	}
	for _, mt := range matchTypes {
		if got, err := ParseMatchType(mt.DisplayName()); err != nil || got != mt {
			t.Errorf("ParseMatchType(%q) = %q, %v; want %q", mt.DisplayName(), got, err, mt)
		}
	}
}

// TestAlias_Validate_MatchTypeAgreesWithSchema: Validate accepts exactly the
// match types that the CHECK of payee_aliases accepts. AddAlias refuses each
// other one before the insert, also a spelling that ParseMatchType reads.
func TestAlias_Validate_MatchTypeAgreesWithSchema(t *testing.T) {
	svc := newTestService(t)
	p := aliasPayees(t, svc.repo, "Contoso")[0]
	accepted := 0
	for _, mt := range []MatchType{
		"exact", "starts_with", "contains", "regex",
		"starts-with", "REGEX", "Exact", " exact ", "", "ends_with",
	} {
		t.Run(fmt.Sprintf("%q", mt), func(t *testing.T) {
			a := testAlias(p.ID, "cts", mt)
			insertErr := svc.repo.createAlias(t.Context(), a)
			if insertErr == nil {
				accepted++
				if err := svc.repo.deleteAlias(t.Context(), a.ID); err != nil {
					t.Fatal(err)
				}
			}
			errs := a.Validate()
			if errs.HasErrors() != (insertErr != nil) {
				t.Errorf("Validate() = %v, but the insert gives %v", errs, insertErr)
			}

			_, err := svc.AddAlias(t.Context(), p.ID, "cts", mt)
			onFile, listErr := svc.ListAliases(t.Context())
			if listErr != nil {
				t.Fatal(listErr)
			}
			if insertErr == nil {
				if err != nil || len(onFile) != 1 {
					t.Fatalf("AddAlias() error = %v, %d aliases on file; want one alias", err, len(onFile))
				}
				if _, err := svc.DeleteAlias(t.Context(), onFile[0].ID); err != nil {
					t.Fatal(err)
				}
				return
			}
			if _, ok := errors.AsType[types.ValidationErrors](err); !ok {
				t.Errorf("AddAlias() error = %v, want types.ValidationErrors", err)
			}
			if len(onFile) != 0 {
				t.Errorf("%d aliases on file after a refusal, want 0", len(onFile))
			}
		})
	}
	if accepted != len(matchTypes) {
		t.Errorf("the schema accepts %d of the match types, want %d", accepted, len(matchTypes))
	}
}

// TestResolvePayee_NameBeforeAlias: a payee's exact name gives that payee,
// also when an alias of another payee matches it. AddAlias depends on this
// order when it refuses an exact alias for the name of another payee.
func TestResolvePayee_NameBeforeAlias(t *testing.T) {
	for _, mt := range matchTypes {
		t.Run(string(mt), func(t *testing.T) {
			svc := newTestService(t)
			payees := aliasPayees(t, svc.repo, "Contoso", "Fabrikam")
			insertAlias(t, svc.repo, testAlias(payees[1].ID, "Contoso", mt))
			for kind, from := range map[string]*Service{"service": svc, "ReadOnce": svc.ReadOnce()} {
				for input, want := range map[string]*Payee{"Contoso": payees[0], " Contoso ": payees[0], "CONTOSO": payees[1]} {
					got, err := from.ResolvePayee(t.Context(), input)
					if err != nil || got == nil || got.ID != want.ID {
						t.Errorf("%s: ResolvePayee(%q) = %+v, %v; want %s", kind, input, got, err, want.Name)
					}
				}
			}
		})
	}
}

// TestAliasWrites_AtTheSameTime: the check and the write of an alias are one
// transaction, so of many equal writes at the same time only one succeeds.
func TestAliasWrites_AtTheSameTime(t *testing.T) {
	svc := newTestService(t)
	p := aliasPayees(t, svc.repo, "Contoso")[0]

	// atOnce runs write in many goroutines and returns their errors.
	atOnce := func(write func() error) []error {
		errs := make([]error, 16)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				<-start
				errs[i] = write()
			})
		}
		close(start)
		wg.Wait()
		return errs
	}

	for round := range 5 {
		added := 0
		for _, err := range atOnce(func() error {
			_, err := svc.AddAlias(t.Context(), p.ID, "cts", MatchTypeContains)
			return err
		}) {
			if err == nil {
				added++
			} else if _, ok := errors.AsType[*AliasTakenError](err); !ok {
				t.Errorf("round %d: AddAlias() error = %v, want an AliasTakenError", round, err)
			}
		}
		onFile, err := svc.ListAliases(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if added != 1 || len(onFile) != 1 {
			t.Fatalf("round %d: %d adds succeeded and %d aliases are on file, want 1 and 1", round, added, len(onFile))
		}

		deleted := 0
		for _, err := range atOnce(func() error {
			_, err := svc.DeleteAlias(t.Context(), onFile[0].ID)
			return err
		}) {
			if err == nil {
				deleted++
			} else if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
				t.Errorf("round %d: DeleteAlias() error = %v, want a NotFoundError", round, err)
			}
		}
		if deleted != 1 {
			t.Fatalf("round %d: %d deletes succeeded, want 1", round, deleted)
		}
	}
}
