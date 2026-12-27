package payee

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	payeedom "github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// aliasListOptions are the inputs to `tmoney payee alias list`.
type aliasListOptions struct {
	file  string
	payee string
}

// newAliasListCmd registers `tmoney payee alias list`.
func newAliasListCmd() *cobra.Command {
	opts := &aliasListOptions{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List aliases in the order in which an import tries them",
		Long: "List the aliases with their IDs, in the order in which an import " +
			"tries them: the first one that matches a name gives the payee. Pass " +
			"--payee to show the aliases of one payee.",
		Example: "  tmoney payee alias list --file personal.tdb\n" +
			"  tmoney payee alias list --file personal.tdb --payee \"Contoso Market\"",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runAliasList(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.payee, "payee", "", "Show only the aliases of this payee (name or ID)")
	return cmd
}

// runAliasList prints the aliases.
func runAliasList(ctx context.Context, opts *aliasListOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}
	database, svc, err := cmdutil.OpenForRead(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	var only *payeedom.Payee
	if opts.payee != "" {
		if only, err = resolvePayee(ctx, svc.Payee, opts.payee); err != nil {
			return err
		}
	}
	aliases, err := svc.Payee.ListAliases(ctx)
	if err != nil {
		return fmt.Errorf("failed to list aliases: %w", err)
	}
	payees, err := svc.Payee.List(ctx)
	if err != nil {
		return fmt.Errorf("failed to list payees: %w", err)
	}
	names := make(map[types.ID]string, len(payees))
	for _, p := range payees {
		names[p.ID] = p.Name
	}

	var shown []*payeedom.Alias
	for _, a := range aliases {
		if only == nil || a.PayeeID == only.ID {
			shown = append(shown, a)
		}
	}
	if len(shown) == 0 {
		fmt.Fprintln(w, "No aliases found.")
		return nil
	}

	fmt.Fprintln(w, "PAYEE ALIASES")
	fmt.Fprintln(w, "=============")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tMatch\tPattern\tPayee")
	fmt.Fprintln(tw, "--\t-----\t-------\t-----")
	for _, a := range shown {
		name, ok := names[a.PayeeID]
		if !ok {
			name = "(unknown payee)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.ID, a.MatchType.DisplayName(), quotePattern(a), name)
	}
	tw.Flush()
	fmt.Fprintf(w, "\nShowing %d alias(es)\n", len(shown))
	return nil
}
