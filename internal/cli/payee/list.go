package payee

import (
	"fmt"
	"io"
	"text/tabwriter"

	categorydom "github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// payeeListOptions are the inputs to `tmoney payee list`.
type payeeListOptions struct {
	file    string
	showIDs bool
}

// newPayeeListCmd registers `tmoney payee list`.
func newPayeeListCmd() *cobra.Command {
	opts := &payeeListOptions{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List payees with their default categories",
		Long: "List every payee by name, with its default category: the category " +
			"that a new row of the payee gets when it has none. Pass --show-ids " +
			"to prefix each row with its UUID.",
		Example: "  tmoney payee list --file personal.tdb\n" +
			"  tmoney payee list --file personal.tdb --show-ids",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runPayeeList(opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&opts.showIDs, "show-ids", false, "Prefix each row with the payee's full UUID")
	return cmd
}

// runPayeeList prints the payees.
func runPayeeList(opts *payeeListOptions, w io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}
	database, svc, err := cmdutil.OpenForRead(opts.file)
	if err != nil {
		return err
	}
	defer database.Close()

	payees, err := svc.Payee.List()
	if err != nil {
		return fmt.Errorf("failed to list payees: %w", err)
	}
	if len(payees) == 0 {
		fmt.Fprintln(w, "No payees found.")
		return nil
	}
	categories, err := svc.Category.List()
	if err != nil {
		return fmt.Errorf("failed to list categories: %w", err)
	}
	byID := make(map[types.ID]*categorydom.Category, len(categories))
	for _, c := range categories {
		byID[c.ID] = c
	}

	fmt.Fprintln(w, "PAYEES")
	fmt.Fprintln(w, "======")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if opts.showIDs {
		fmt.Fprint(tw, "ID\t")
	}
	fmt.Fprintln(tw, "Name\tDefault Category")
	if opts.showIDs {
		fmt.Fprint(tw, "--\t")
	}
	fmt.Fprintln(tw, "----\t----------------")
	for _, p := range payees {
		if opts.showIDs {
			fmt.Fprintf(tw, "%s\t", p.ID)
		}
		def := "-"
		if p.HasDefaultCategory() {
			def = "(unknown category)"
			if c := byID[p.DefaultCategoryID.ID]; c != nil {
				def = categorydom.Path(c, byID)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\n", p.Name, def)
	}
	tw.Flush()
	fmt.Fprintf(w, "\nShowing %d payee(s)\n", len(payees))
	return nil
}
