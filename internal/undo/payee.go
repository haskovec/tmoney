package undo

import (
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

func (c *SetPayeeDefaultCategoryCommand) Execute() error {
	before, err := c.svc.SetDefaultCategory(c.payeeID, c.categoryID)
	if err != nil {
		return err
	}
	c.before = before.DefaultCategoryID
	return nil
}

func (c *SetPayeeDefaultCategoryCommand) Undo() error {
	return c.svc.RestoreDefaultCategory(c.payeeID, c.before)
}

func (c *SetPayeeDefaultCategoryCommand) Description() string {
	return "Edit payee"
}
