package payee

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	payeedom "github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// newPayeeAliasCmd returns the `payee alias` command with its verbs.
func newPayeeAliasCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "alias",
		Short: "Manage the aliases that an import matches payee names with",
		Long: "Subcommands for payee aliases. An alias is a pattern that gives a " +
			"payee for the names that a bank writes, such as \"CONTOSO MKT 0042\". " +
			"An import looks for a payee of exactly the imported name first, and " +
			"then for an alias. When two or more aliases match, the most specific " +
			"one wins: an exact alias, then the longest text to start with or to " +
			"contain, then a regular expression. Letter case does not matter.",
		Example: "  tmoney payee alias add --file personal.tdb --payee \"Contoso Market\" --pattern \"CONTOSO MKT\"\n" +
			"  tmoney payee alias list --file personal.tdb",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newAliasAddCmd())
	cmd.AddCommand(newAliasDeleteCmd())
	cmd.AddCommand(newAliasListCmd())
	return cmd
}

// aliasAddOptions are the inputs to `tmoney payee alias add`.
type aliasAddOptions struct {
	file    string
	payee   string
	pattern string
	match   string
}

// newAliasAddCmd registers `tmoney payee alias add`.
func newAliasAddCmd() *cobra.Command {
	opts := &aliasAddOptions{}
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add an alias to a payee",
		Long: "Add an alias to a payee that is on file. --match says how the " +
			"pattern matches an imported name: contains (the default), " +
			"starts-with, exact, or regex. A pattern that an alias with the same " +
			"match type already has is refused, and so is an exact alias for the " +
			"name of another payee, because a payee's name comes before an alias. " +
			"Rows that are already on file do not change.",
		Example: "  tmoney payee alias add --file personal.tdb --payee \"Contoso Market\" --pattern \"CONTOSO MKT\"\n" +
			"  tmoney payee alias add --file personal.tdb --payee \"Contoso Fuel\" --pattern \"^CONTOSO (GAS|FUEL)\" --match regex",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runAliasAdd(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.payee, "payee", "", "Payee name or ID (required)")
	cmd.Flags().StringVar(&opts.pattern, "pattern", "", "Text or regular expression to match (required)")
	cmd.Flags().StringVar(&opts.match, "match", payeedom.MatchTypeContains.DisplayName(), "How to match: contains, starts-with, exact, or regex")
	_ = cmd.MarkFlagRequired("payee")
	_ = cmd.MarkFlagRequired("pattern")
	return cmd
}

// runAliasAdd adds an alias.
func runAliasAdd(ctx context.Context, opts *aliasAddOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}
	match, err := payeedom.ParseMatchType(opts.match)
	if err != nil {
		return err
	}
	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	p, err := resolvePayee(ctx, svc.Payee, opts.payee)
	if err != nil {
		return err
	}
	alias, err := svc.Payee.AddAlias(ctx, p.ID, opts.pattern, match)
	if err != nil {
		return fmt.Errorf("failed to add the alias: %w", err)
	}

	fmt.Fprintln(w, "Alias added successfully!")
	fmt.Fprintf(w, "  ID: %s\n", alias.ID)
	fmt.Fprintf(w, "  Payee: %s\n", p.Name)
	fmt.Fprintf(w, "  Pattern: %s\n", quotePattern(alias))
	fmt.Fprintf(w, "  Match: %s\n", alias.MatchType.DisplayName())

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}

// aliasDeleteOptions are the inputs to `tmoney payee alias delete <id>`.
type aliasDeleteOptions struct {
	file string
	id   string
}

// newAliasDeleteCmd registers `tmoney payee alias delete <id>`.
func newAliasDeleteCmd() *cobra.Command {
	opts := &aliasDeleteOptions{}
	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete an alias by ID",
		Long: "Delete the alias with the given ID (find it with `payee alias " +
			"list`). The payee and the rows on file stay as they are.",
		Example:      "  tmoney payee alias delete --file personal.tdb 0d9f7c2a-…",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.id = args[0]
			return runAliasDelete(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	return cmd
}

// runAliasDelete deletes an alias.
func runAliasDelete(ctx context.Context, opts *aliasDeleteOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}
	id, err := types.ParseID(opts.id)
	if err != nil {
		return fmt.Errorf("invalid alias ID %q: %w", opts.id, err)
	}
	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	alias, err := svc.Payee.DeleteAlias(ctx, id)
	if err != nil {
		return cmdutil.LookupError(err, "alias %s", id)
	}
	fmt.Fprintf(w, "Deleted alias %s (%s)\n", quotePattern(alias), alias.MatchType.DisplayName())

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}

// quotePattern puts quotes around a pattern, so that the spaces at its ends
// show. It does not escape anything, because a regex must show as it is.
func quotePattern(a *payeedom.Alias) string {
	return `"` + a.Pattern + `"`
}
