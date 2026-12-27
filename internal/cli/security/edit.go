package security

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	securitydom "github.com/haskovec/tmoney/internal/security"
	"github.com/spf13/cobra"
)

// securityEditOptions are the inputs to `tmoney security edit`.
type securityEditOptions struct {
	file       string
	lookup     string // positional ticker or ID (the security to edit)
	newTicker  string // --ticker (rename)
	name       string
	isin       string
	isinSet    bool // whether --isin was supplied (so "" can clear it)
	secType    string
	assetClass string
	currency   string
	exchange   string
}

// newSecurityEditCmd registers `tmoney security edit <ticker or ID>`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command. The positional argument selects
// the security to edit; only fields whose flag is supplied are
// updated. Pass `--ticker` to rename the security to a new ticker.
func newSecurityEditCmd() *cobra.Command {
	opts := &securityEditOptions{}
	cmd := &cobra.Command{
		Use:   "edit <ticker>",
		Short: "Edit fields of an existing security",
		Long: "Edit fields on an existing security identified by ticker, or by ID when " +
			"the ticker is on file in more than one currency. " +
			"Only flags that are supplied take effect; other fields are left as-is. " +
			"Pass `--ticker` to rename the security to a new symbol, or `--isin` to set " +
			"or change its ISIN (pass an empty value to clear it). To edit a security " +
			"that has no ticker, use the TUI (Securities view), which can identify it by name.",
		Example: "  tmoney security edit AAPL --name \"Apple Corporation\"\n" +
			"  tmoney security edit AAPL --ticker AAPL2\n" +
			"  tmoney security edit AAPL --isin US0378331005",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.lookup = args[0]
			opts.isinSet = cmd.Flags().Changed("isin")
			return runSecurityEdit(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.newTicker, "ticker", "", "New ticker symbol (rename)")
	cmd.Flags().StringVar(&opts.name, "name", "", "New security name")
	cmd.Flags().StringVar(&opts.isin, "isin", "", "Set or change the ISIN (empty clears it)")
	cmd.Flags().StringVar(&opts.secType, "type", "", "New security type: stock, etf, mutual_fund, other")
	cmd.Flags().StringVar(&opts.assetClass, "asset-class", "", "New asset class")
	cmd.Flags().StringVar(&opts.currency, "currency", "", "New currency code")
	cmd.Flags().StringVar(&opts.exchange, "exchange", "", "New exchange")
	return cmd
}

// runSecurityEdit edits an existing security.
func runSecurityEdit(ctx context.Context, opts *securityEditOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	sec, err := svc.Security.GetByTickerOrID(ctx, opts.lookup)
	if err != nil {
		return cmdutil.LookupError(err, "security %q", opts.lookup)
	}

	if opts.newTicker != "" {
		sec.Ticker = opts.newTicker
	}
	if opts.name != "" {
		sec.Name = opts.name
	}
	if opts.isinSet {
		sec.SetISIN(opts.isin)
	}
	if opts.secType != "" {
		secType, err := securitydom.ParseType(opts.secType)
		if err != nil {
			return fmt.Errorf("invalid --type: %w", err)
		}
		sec.SecurityType = secType
	}
	if opts.assetClass != "" {
		ac, err := securitydom.ParseAssetClass(opts.assetClass)
		if err != nil {
			return fmt.Errorf("invalid --asset-class: %w", err)
		}
		sec.AssetClass = ac
	}
	if opts.currency != "" {
		sec.Currency = opts.currency
	}
	if opts.exchange != "" {
		sec.SetExchange(opts.exchange)
	}

	if err := svc.Security.Update(ctx, sec); err != nil {
		return fmt.Errorf("failed to update security: %w", err)
	}

	fmt.Fprintln(w, "Security updated successfully!")
	if sec.Ticker != "" {
		fmt.Fprintf(w, "  Ticker:      %s\n", sec.Ticker)
	}
	fmt.Fprintf(w, "  Name:        %s\n", sec.Name)
	if sec.ISIN != "" {
		fmt.Fprintf(w, "  ISIN:        %s\n", sec.ISIN)
	}
	fmt.Fprintf(w, "  Type:        %s\n", sec.SecurityType.DisplayName())
	fmt.Fprintf(w, "  Asset Class: %s\n", sec.AssetClass.DisplayName())
	fmt.Fprintf(w, "  Currency:    %s\n", sec.Currency)

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
