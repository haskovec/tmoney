package payee

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	database := createTestDB(t)
	return NewService(NewRepository(database), database)
}

func valid(id types.ID) types.NullableID { return types.NullableID{ID: id, Valid: true} }

func addCategory(t *testing.T, database *db.DB, name string, system bool) types.ID {
	t.Helper()
	c := category.NewCategory(name, category.TypeExpense)
	c.IsSystem = system
	if err := category.NewRepository(database).Create(c); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// Any sequence of sets, clears and refused sets on payees that rows refer to
// leaves each payee with its last accepted value and changes no other field.
// Each accepted set returns the value before it, and RestoreDefaultCategory
// writes it back.
func TestService_SetDefaultCategory_Property(t *testing.T) {
	svc := newTestService(t)
	good := []types.NullableID{
		{},
		valid(addCategory(t, svc.db, "Garden", false)),
		valid(addCategory(t, svc.db, "Books", false)),
	}
	system := valid(addCategory(t, svc.db, "Fictional System", true))
	names := []string{"Corner Market", "Cedar Books", "Birch Garden"}
	want := map[types.ID]types.NullableID{}
	var ids []types.ID
	for _, name := range names {
		p := NewPayee(name)
		p.Notes = types.NullableString{String: "note of " + name, Valid: true}
		if err := svc.repo.Create(p); err != nil {
			t.Fatal(err)
		}
		insertAlias(t, svc.repo, testAlias(p.ID, name, MatchTypeExact)) // a row that refers to it
		ids = append(ids, p.ID)
		want[p.ID] = types.NullableID{}
	}
	rng := rand.New(rand.NewPCG(11, 1))
	for step := range 60 {
		id := ids[rng.IntN(len(ids))]
		switch rng.IntN(4) {
		case 0: // refused
			bad := system
			if rng.IntN(2) == 0 {
				bad = valid(types.NewID())
			}
			if _, err := svc.SetDefaultCategory(id, bad); err == nil {
				t.Fatalf("step %d: a bad category was accepted", step)
			}
		default:
			next := good[rng.IntN(len(good))]
			before, err := svc.SetDefaultCategory(id, next)
			if err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			if before.DefaultCategoryID != want[id] {
				t.Fatalf("step %d: before = %v, want %v", step, before.DefaultCategoryID, want[id])
			}
			if rng.IntN(3) == 0 {
				if err := svc.RestoreDefaultCategory(id, before.DefaultCategoryID); err != nil {
					t.Fatalf("step %d: restore: %v", step, err)
				}
			} else {
				want[id] = next
			}
		}
		for i, pid := range ids {
			p, err := svc.GetByID(pid)
			if err != nil {
				t.Fatal(err)
			}
			if p.DefaultCategoryID != want[pid] || p.Name != names[i] || p.Notes.String != "note of "+names[i] {
				t.Fatalf("step %d: payee = %+v, want default %v", step, p, want[pid])
			}
		}
	}
}

func TestService_SetDefaultCategory_Refuses(t *testing.T) {
	svc := newTestService(t)
	garden := valid(addCategory(t, svc.db, "Garden", false))
	system := valid(addCategory(t, svc.db, "Fictional System", true))
	p, _, err := svc.GetOrCreate("Corner Market")
	if err != nil {
		t.Fatal(err)
	}

	_, err = svc.SetDefaultCategory(p.ID, system)
	if e, ok := errors.AsType[*types.ServiceValidationError](err); !ok || e.Errors[0].Field != "default_category" {
		t.Errorf("a system category: error = %v, want a validation error of default_category", err)
	}
	for name, set := range map[string]func() error{
		"set, no such payee":    func() error { _, err := svc.SetDefaultCategory(types.NewID(), garden); return err },
		"set, no such category": func() error { _, err := svc.SetDefaultCategory(p.ID, valid(types.NewID())); return err },
		"restore, no such payee": func() error {
			return svc.RestoreDefaultCategory(types.NewID(), types.NullableID{})
		},
		"restore, no such category": func() error { return svc.RestoreDefaultCategory(p.ID, valid(types.NewID())) },
	} {
		if _, ok := errors.AsType[*dberrors.NotFoundError](set()); !ok {
			t.Errorf("%s: want a NotFoundError", name)
		}
	}

	// Payee.Validate runs: an old file can hold a name that is too long.
	long := NewPayee(strings.Repeat("x", MaxNameLength+1))
	if err := svc.repo.Create(long); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetDefaultCategory(long.ID, garden); err == nil {
		t.Error("a payee that Validate refuses was written")
	}

	// An undo writes back what the payee had, also a system category.
	if err := svc.RestoreDefaultCategory(p.ID, system); err != nil {
		t.Errorf("RestoreDefaultCategory() = %v", err)
	}
}

// A bound service joins the transaction of its caller.
func TestService_SetDefaultCategory_JoinsTheTransaction(t *testing.T) {
	svc := newTestService(t)
	garden := valid(addCategory(t, svc.db, "Garden", false))
	p, _, err := svc.GetOrCreate("Corner Market")
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	err = svc.db.WithTx(func(tx db.Queryer) error {
		if _, err := svc.InTx(tx).SetDefaultCategory(p.ID, garden); err != nil {
			t.Errorf("SetDefaultCategory() in a transaction = %v", err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if got, err := svc.GetByID(p.ID); err != nil || got.HasDefaultCategory() {
		t.Errorf("after the rollback: payee = %+v, error = %v", got, err)
	}
}
