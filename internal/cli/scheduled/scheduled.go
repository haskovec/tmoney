package scheduled

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/db"
	scheduleddom "github.com/haskovec/tmoney/internal/scheduled"
	xfer "github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/wiring"
	"github.com/spf13/cobra"
)

// NewCmd returns the `scheduled` parent command. Child verbs are
// registered as they migrate from the legacy `--flag` dispatcher.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "scheduled",
		Short: "Manage TMoney scheduled transactions",
		Long: "Subcommands for adding, listing, posting, and skipping " +
			"scheduled transactions on an account.",
		Example: "  tmoney scheduled add --account Checking --frequency monthly --amount -1500 --payee Landlord",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
		SilenceUsage: true,
	}
	cmd.AddCommand(newScheduledAddCmd())
	cmd.AddCommand(newScheduledDeleteCmd())
	cmd.AddCommand(newScheduledEditCmd())
	cmd.AddCommand(newScheduledListCmd())
	cmd.AddCommand(newScheduledPostCmd())
	cmd.AddCommand(newScheduledSkipCmd())
	return cmd
}

// refuseUnsupportedTransferCategory rejects a category on a transfer schedule
// whose two endpoints cannot store one — an investment-to-investment pair, whose
// legs both live in investment_transactions.
//
// It CALLS the domain predicate rather than restating the rule, matching
// cli/transfer/add.go, so there is one implementation of "which pairs can hold a
// category". Such a schedule is not merely mislabelled: it can never post, and
// in an auto-post batch its refusal used to abort every other schedule too.
func refuseUnsupportedTransferCategory(svc *app.Services, st *scheduleddom.Transaction) error {
	if !st.IsTransfer() {
		return nil
	}
	from, err := svc.Account.GetByID(context.TODO(), st.AccountID)
	if err != nil {
		return fmt.Errorf("failed to load the source account: %w", err)
	}
	to, err := svc.Account.GetByID(context.TODO(), st.TransferAccountID.ID)
	if err != nil {
		return fmt.Errorf("failed to load the transfer destination account: %w", err)
	}
	if !xfer.ClassifyKind(from.Type, to.Type).StoresCategory() {
		return fmt.Errorf("--category is not supported for investment-to-investment transfers")
	}
	return nil
}

// writeWithPayee runs write in one database transaction, with the scheduled
// service bound to it. Before write, it finds the payee named payeeName, or
// creates it, in the same transaction, and gives it to st; an empty name gives
// no payee. So a write that is refused leaves no new payee. It returns the
// payee's name.
func writeWithPayee(database *db.DB, svc *app.Services, payeeName string, st *scheduleddom.Transaction, write func(b *scheduleddom.Service) error) (string, error) {
	// A nil input is refused with an error, not a panic.
	if err := wiring.Check("writeWithPayee", map[string]any{"database": database, "services": svc, "schedule": st, "write": write}); err != nil {
		return "", err
	}
	if err := wiring.Check("writeWithPayee", map[string]any{"payee service": svc.Payee, "scheduled service": svc.Scheduled}); err != nil {
		return "", err
	}
	var name string
	err := database.WithTx(context.TODO(), func(tx db.Queryer) error {
		if payeeName != "" {
			py, _, err := svc.Payee.InTx(tx).GetOrCreate(context.TODO(), payeeName)
			if err != nil {
				return fmt.Errorf("failed to resolve payee: %w", err)
			}
			st.SetPayee(py.ID)
			name = py.Name
		}
		return write(svc.Scheduled.InTx(tx))
	})
	if err != nil {
		return "", err
	}
	return name, nil
}
