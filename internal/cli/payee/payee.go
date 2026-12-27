// Package payee implements the `tmoney payee` CLI noun. A payee is created by
// the first transaction that names it, so there is no `payee add`: the
// commands here show the payees and change what new rows get from them.
package payee

import (
	"context"
	"strings"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	payeedom "github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// NewCmd returns the `payee` parent command.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "payee",
		Short: "Manage TMoney payees",
		Long: "Subcommands for the payees of a file. A payee is created by the " +
			"first transaction, schedule or import that names it.",
		Example: "  tmoney payee list --file personal.tdb\n" +
			"  tmoney payee edit --name \"Corner Market\" --default-category Food:Groceries\n" +
			"  tmoney payee alias add --payee \"Corner Market\" --pattern \"CRNR MKT\"",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newPayeeAliasCmd())
	cmd.AddCommand(newPayeeEditCmd())
	cmd.AddCommand(newPayeeListCmd())
	return cmd
}

// resolvePayee finds the payee that a reference from a command line names: a
// payee ID (a UUID), or the name of a payee. It does not match aliases: a
// command that changes a payee must act on the one that the user names.
func resolvePayee(svc *payeedom.Service, ref string) (*payeedom.Payee, error) {
	ref = strings.TrimSpace(ref)
	var p *payeedom.Payee
	var err error
	if id, perr := types.ParseID(ref); perr == nil {
		p, err = svc.GetByID(context.TODO(), id)
	} else {
		p, err = svc.GetByName(context.TODO(), ref)
	}
	if err != nil {
		return nil, cmdutil.LookupError(err, "payee %q", ref)
	}
	return p, nil
}
