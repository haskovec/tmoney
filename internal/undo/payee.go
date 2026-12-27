package undo

import (
	"context"

	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
)

// SetPayeeDefaultCategoryCommand sets or clears the default category of a
// payee. Undo writes back the one that the payee had.
type SetPayeeDefaultCategoryCommand struct {
	svc        *payee.Service
	payeeID    types.ID
	categoryID types.NullableID
	before     types.NullableID // captured on Execute
}

// NewSetPayeeDefaultCategoryCommand creates the command. A categoryID that is
// not valid clears the default category.
func NewSetPayeeDefaultCategoryCommand(svc *payee.Service, payeeID types.ID, categoryID types.NullableID) *SetPayeeDefaultCategoryCommand {
	return &SetPayeeDefaultCategoryCommand{svc: svc, payeeID: payeeID, categoryID: categoryID}
}

func (c *SetPayeeDefaultCategoryCommand) Execute(ctx context.Context) error {
	before, err := c.svc.SetDefaultCategory(ctx, c.payeeID, c.categoryID)
	if err != nil {
		return err
	}
	c.before = before.DefaultCategoryID
	return nil
}

func (c *SetPayeeDefaultCategoryCommand) Undo(ctx context.Context) error {
	return c.svc.RestoreDefaultCategory(ctx, c.payeeID, c.before)
}

func (c *SetPayeeDefaultCategoryCommand) Description() string {
	return "Edit payee"
}
