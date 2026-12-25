package investment

import (
	"fmt"
	"strings"

	investmentdom "github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// lotIDHint says where a lot ID comes from. No backquotes: pflag would take the
// quoted text as the name of the flag's value.
const lotIDHint = "(find IDs with investment portfolio --show-lots)"

// lotFlagUsage is the help text of the --lot flag of each command that takes
// shares out of lots: sell, transfer, fee-liquidation and edit.
const lotFlagUsage = "Lot to take the shares from, as <lot-id> or <lot-id>:<shares> " + lotIDHint + "; " +
	"give it more than one time to take from more than one lot. " +
	"With no --lot, an account that tracks lots takes the shares first in, first out"

// addLotFlag registers the --lot flag, which can be given more than one time.
func addLotFlag(cmd *cobra.Command, lots *[]string, usage string) {
	cmd.Flags().StringArrayVar(lots, "lot", nil, usage)
}

// parseLotFlags reads the --lot values into lot allocations for a row of the
// given shares. One --lot <lot-id> takes all the shares from that lot. More
// than one --lot must each give the shares, as <lot-id>:<shares>; the service
// checks that they add up to the shares. No --lot gives nil, which lets the
// service take the shares first in, first out (or, for an edit, keep the
// row's own lots).
func parseLotFlags(values []string, shares types.Quantity) ([]investmentdom.SellLotAllocation, error) {
	if len(values) == 0 {
		return nil, nil
	}
	allocs := make([]investmentdom.SellLotAllocation, 0, len(values))
	for _, v := range values {
		idText, sharesText, hasShares := strings.Cut(strings.TrimSpace(v), ":")
		lotID, err := types.ParseID(strings.TrimSpace(idText))
		if err != nil {
			return nil, fmt.Errorf("invalid --lot %q: %w", v, err)
		}
		alloc := investmentdom.SellLotAllocation{LotID: lotID, Shares: shares}
		switch {
		case hasShares:
			if alloc.Shares, err = types.NewQuantity(strings.TrimSpace(sharesText)); err != nil {
				return nil, fmt.Errorf("invalid --lot %q: shares: %w", v, err)
			}
		case len(values) > 1:
			return nil, fmt.Errorf("--lot %q gives no shares: with more than one --lot, give each as --lot <lot-id>:<shares>", v)
		}
		allocs = append(allocs, alloc)
	}
	return allocs, nil
}
