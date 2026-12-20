package undo

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
)

// =============================================================================
// CreatePayeeCommand
// =============================================================================

// CreatePayeeCommand creates a payee and can undo it by deleting.
type CreatePayeeCommand struct {
	svc *payee.Service
	py  *payee.Payee
}

// NewCreatePayeeCommand creates a command that will create a payee.
// The payee is created on Execute and deleted on Undo.
func NewCreatePayeeCommand(svc *payee.Service, py *payee.Payee) *CreatePayeeCommand {
	return &CreatePayeeCommand{
		svc: svc,
		py:  py,
	}
}

func (c *CreatePayeeCommand) Execute() error {
	return c.svc.Create(c.py)
}

func (c *CreatePayeeCommand) Undo() error {
	return c.svc.Delete(c.py.ID)
}

func (c *CreatePayeeCommand) Description() string {
	return "Create payee"
}

// =============================================================================
// EditPayeeCommand
// =============================================================================

// EditPayeeCommand edits a payee and can undo it by restoring
// the previous state.
type EditPayeeCommand struct {
	svc    *payee.Service
	before *payee.Payee // state before editing (captured on Execute)
	after  *payee.Payee // desired new state
}

// NewEditPayeeCommand creates a command that will update a payee.
// The before state is captured at execute time by reading from the database.
func NewEditPayeeCommand(svc *payee.Service, after *payee.Payee) *EditPayeeCommand {
	return &EditPayeeCommand{
		svc:   svc,
		after: after,
	}
}

func (c *EditPayeeCommand) Execute() error {
	// Capture before state from the database
	before, err := c.svc.GetByID(c.after.ID)
	if err != nil {
		return err
	}
	c.before = before

	return c.svc.Update(c.after)
}

func (c *EditPayeeCommand) Undo() error {
	return c.svc.Update(c.before)
}

func (c *EditPayeeCommand) Description() string {
	return "Edit payee"
}

// =============================================================================
// MergePayeesCommand
// =============================================================================

// MergePayeesCommand merges a source payee into a target payee.
// This is a compound operation: it updates all references, reassigns aliases,
// and deletes the source. Undo is not supported for merge operations due to
// their complexity (they modify transactions, scheduled transactions, and aliases
// across multiple tables using temp table workarounds).
type MergePayeesCommand struct {
	svc      *payee.Service
	sourceID types.ID
	targetID types.ID
}

// NewMergePayeesCommand creates a command that will merge sourceID into targetID.
func NewMergePayeesCommand(svc *payee.Service, sourceID, targetID types.ID) *MergePayeesCommand {
	return &MergePayeesCommand{
		svc:      svc,
		sourceID: sourceID,
		targetID: targetID,
	}
}

func (c *MergePayeesCommand) Execute() error {
	return c.svc.MergePayees(c.sourceID, c.targetID)
}

func (c *MergePayeesCommand) Undo() error {
	// Merge is not reversible - the source payee and all original references
	// are lost. A backup should be created before merge operations.
	return fmt.Errorf("merge payees cannot be undone")
}

func (c *MergePayeesCommand) Description() string {
	return "Merge payees"
}
