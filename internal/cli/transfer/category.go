package transfer

import (
	"context"
	"strings"

	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// resolveTransferCategory resolves a category reference (see
// cmdutil.ResolveCategory: "Parent", "Parent:Subcategory", the name of one
// subcategory, or an ID) to a NullableID for labeling a transfer.
//
// Unlike the loan wizard's getOrCreateCategoryPath, it looks up an existing
// category only — `transfer add` / `transfer edit` label transfers with
// categories you already report on and never create new ones — and it rejects
// the system categories (Transfer, Value Adjustment) via
// transaction.ValidateTransferCategory. An empty (or all-whitespace) path
// returns a cleared NullableID, meaning "no category" (the `transfer edit
// --category ""` clear).
func resolveTransferCategory(ctx context.Context, svc *app.Services, path string) (types.NullableID, error) {
	if strings.TrimSpace(path) == "" {
		return types.NullableID{}, nil
	}
	cat, err := cmdutil.ResolveCategory(ctx, svc.Category, path)
	if err != nil {
		return types.NullableID{}, err
	}
	if err := transaction.ValidateTransferCategory(cat); err != nil {
		return types.NullableID{}, err
	}
	return types.NullableID{ID: cat.ID, Valid: true}, nil
}
