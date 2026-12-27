package payee

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// payeeEditOptions are the inputs to `tmoney payee edit`.
type payeeEditOptions struct {
	file            string
	name            string
	defaultCategory string

	defaultCategoryChanged bool
}

// newPayeeEditCmd registers `tmoney payee edit`.
func newPayeeEditCmd() *cobra.Command {
	opts := &payeeEditOptions{}
	cmd := &cobra.Command{
		Use:   "edit",
		Short: "Set or clear the default category of a payee",
		Long: "Edit the payee selected by `--name` (its name, or its ID from " +
			"`payee list --show-ids`). `--default-category` sets the category that " +
			"a new row of the payee gets when it has none; pass an empty string " +
			"to clear it. Rows on file do not change. A system category cannot be " +
			"a default.",
		Example: "  tmoney payee edit --name \"Corner Market\" --default-category Food:Groceries\n" +
			"  tmoney payee edit --name \"Corner Market\" --default-category \"\"",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.defaultCategoryChanged = cmd.Flags().Changed("default-category")
			return runPayeeEdit(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.name, "name", "", "Name or ID of the payee to edit (required)")
	cmd.Flags().StringVar(&opts.defaultCategory, "default-category", "", "Category name, id, or Parent:Child path (pass an empty string to clear)")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

// runPayeeEdit applies the supplied flags to a payee.
func runPayeeEdit(ctx context.Context, opts *payeeEditOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}
	if !opts.defaultCategoryChanged {
		return errors.New("at least one editable flag is required (--default-category)")
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	p, err := resolvePayee(ctx, svc.Payee, opts.name)
	if err != nil {
		return err
	}
	var categoryID types.NullableID
	if strings.TrimSpace(opts.defaultCategory) != "" {
		cat, err := cmdutil.ResolveCategory(ctx, svc.Category, opts.defaultCategory)
		if err != nil {
			return err
		}
		categoryID = types.NullableID{ID: cat.ID, Valid: true}
	}
	defaults, err := defaultCategoryText(ctx, svc.Category)
	if err != nil {
		return err
	}
	if _, err := svc.Payee.SetDefaultCategory(ctx, p.ID, categoryID); err != nil {
		return fmt.Errorf("failed to update payee: %w", err)
	}

	fmt.Fprintln(w, "Payee updated successfully!")
	fmt.Fprintf(w, "  Name: %s\n", p.Name)
	fmt.Fprintf(w, "  Default category: %s\n", defaults(categoryID))

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
