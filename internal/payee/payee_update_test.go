package payee

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

func TestRepository_Create_RejectsNonexistentDefaultCategory(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)

	p := payeeWithCategory("Bad Default", types.NewID())
	err := repo.Create(t.Context(), p)
	if err == nil {
		t.Fatal("Create() expected error for nonexistent default_category_id")
	}
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Errorf("expected NotFoundError, got %T: %v", err, err)
	}
}
