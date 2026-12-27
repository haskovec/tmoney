package scheduled

import (
	"fmt"
	"io"
	"strings"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	scheduleddom "github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// scheduledAddOptions are the inputs to `tmoney scheduled add`.
type scheduledAddOptions struct {
	file        string
	account     string
	frequency   string
	amount      string
	payee       string
	category    string
	transferTo  string
	date        string
	memo        string
	day         int
	secondDay   int
	occurrences int64
	endDate     string
	autoPost    bool
	leadDays    int
}

// newScheduledAddCmd registers `tmoney scheduled add`. The database file
// is taken from the persistent `--file` / `-f` flag inherited from the
// root command. `--account` and `--frequency` are required.
func newScheduledAddCmd() *cobra.Command {
	opts := &scheduledAddOptions{}
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Create a new scheduled transaction",
		Long: "Create a new scheduled transaction on an account. " +
			"`--account` and `--frequency` are required; `--amount` is optional " +
			"(omit it to create a variable-amount schedule).",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runScheduledAdd(cmd, opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.account, "account", "", "Account name (required)")
	cmd.Flags().StringVar(&opts.frequency, "frequency", "",
		"Frequency: daily, weekly, fortnightly, semimonthly, monthly, quarterly, yearly (required)")
	cmd.Flags().StringVar(&opts.amount, "amount", "",
		"Scheduled amount; omit for a variable-amount schedule")
	cmd.Flags().StringVar(&opts.payee, "payee", "", "Payee name (auto-created if it doesn't exist)")
	cmd.Flags().StringVar(&opts.category, "category", "", "Category name (Parent or Parent:Subcategory)")
	cmd.Flags().StringVar(&opts.transferTo, "transfer-to", "",
		"Destination account name to make this a scheduled transfer (mutually exclusive with --payee; --category is allowed as a non-system label)")
	cmd.Flags().StringVar(&opts.date, "date", "", "Start date YYYY-MM-DD (default today)")
	cmd.Flags().StringVar(&opts.memo, "memo", "", "Free-form memo")
	cmd.Flags().IntVar(&opts.day, "day", 0, "Day of month (1-31, or -1 for last day of month)")
	cmd.Flags().IntVar(&opts.secondDay, "second-day", 0, "Second day of month for --frequency semimonthly (1-31, or -1 for last day of month); requires --day")
	cmd.Flags().Int64Var(&opts.occurrences, "occurrences", 0, "Number of occurrences (omit for indefinite)")
	cmd.Flags().StringVar(&opts.endDate, "end-date", "", "End date YYYY-MM-DD (omit for indefinite)")
	cmd.Flags().BoolVar(&opts.autoPost, "auto-post", false, "Post automatically when due")
	cmd.Flags().IntVar(&opts.leadDays, "lead-days", 0, "Auto-post lead days: 0, 3, or 7 (requires --auto-post)")
	_ = cmd.MarkFlagRequired("account")
	_ = cmd.MarkFlagRequired("frequency")
	return cmd
}

// runScheduledAdd creates a new scheduled transaction.
func runScheduledAdd(cmd *cobra.Command, opts *scheduledAddOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	if opts.transferTo != "" && opts.payee != "" {
		return fmt.Errorf("--transfer-to and --payee are mutually exclusive; a transfer schedule has no payee")
	}

	frequency, err := scheduleddom.ParseFrequency(opts.frequency)
	if err != nil {
		validFreqs := []string{}
		for _, f := range scheduleddom.AllFrequencies() {
			validFreqs = append(validFreqs, string(f))
		}
		return fmt.Errorf("invalid --frequency %q: valid values are %s", opts.frequency, strings.Join(validFreqs, ", "))
	}

	var startDate types.Date
	if opts.date != "" {
		startDate, err = types.ParseDate(opts.date)
		if err != nil {
			return fmt.Errorf("invalid --date: %w", err)
		}
	} else {
		startDate = types.Today()
	}

	if cmd.Flags().Changed("lead-days") {
		if !opts.autoPost {
			return fmt.Errorf("--lead-days requires --auto-post")
		}
		if opts.leadDays != 0 && opts.leadDays != 3 && opts.leadDays != 7 {
			return fmt.Errorf("--lead-days must be 0, 3, or 7")
		}
	}

	if cmd.Flags().Changed("second-day") && frequency != scheduleddom.FrequencySemiMonthly {
		return fmt.Errorf("--second-day requires --frequency semimonthly")
	}

	database, svc, err := cmdutil.OpenForWrite(cmd.Context(), opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	acct, err := svc.Account.GetByName(cmd.Context(), opts.account)
	if err != nil {
		return cmdutil.LookupError(err, "account %q", opts.account)
	}

	st := scheduleddom.NewTransaction(acct.ID, frequency, startDate)

	// Resolve the transfer destination first so amount-sign handling knows
	// whether this is a transfer schedule.
	var transferToName string
	if opts.transferTo != "" {
		dest, err := svc.Account.GetByName(cmd.Context(), opts.transferTo)
		if err != nil {
			return cmdutil.LookupError(err, "transfer destination account %q", opts.transferTo)
		}
		if dest.ID == acct.ID {
			return fmt.Errorf("cannot transfer to the same account (%s); pick a different --transfer-to", acct.Name)
		}
		st.SetTransfer(dest.ID)
		transferToName = dest.Name
	}

	if opts.amount != "" {
		amount, err := types.NewMoney(opts.amount)
		if err != nil {
			return fmt.Errorf("invalid --amount: %w", err)
		}
		// A transfer schedule stores the amount as the negative signed effect
		// on the source account (the TUI enters a positive magnitude and
		// stores its negation).
		if st.IsTransfer() {
			amount = amount.Abs().Neg()
		}
		st.SetAmount(amount)
	}

	var categoryName string
	if opts.category != "" {
		cat, err := cmdutil.ResolveCategory(cmd.Context(), svc.Category, opts.category)
		if err != nil {
			return err
		}
		// A transfer schedule may only carry a non-system category label, and
		// only when its pair can store one at all.
		if st.IsTransfer() {
			if err := transaction.ValidateTransferCategory(cat); err != nil {
				return err
			}
			if err := refuseUnsupportedTransferCategory(cmd.Context(), svc, st); err != nil {
				return err
			}
		}
		st.SetCategory(cat.ID)
		categoryName = cat.Name
	}

	if opts.memo != "" {
		st.SetMemo(opts.memo)
	}

	if cmd.Flags().Changed("day") {
		st.SetDayOfMonth(opts.day)
	}
	if cmd.Flags().Changed("second-day") {
		st.SetSecondaryDayOfMonth(opts.secondDay)
	}

	if cmd.Flags().Changed("occurrences") {
		st.SetOccurrences(opts.occurrences)
	}

	if opts.endDate != "" {
		endDate, err := types.ParseDate(opts.endDate)
		if err != nil {
			return fmt.Errorf("invalid --end-date: %w", err)
		}
		st.SetEndDate(endDate)
	}

	if opts.autoPost {
		st.SetAutoPost(true)
	}

	if cmd.Flags().Changed("lead-days") {
		st.SetPostLeadDays(opts.leadDays)
	}

	// The payee is found or created in the transaction of the write, after
	// each check of the command, so a command that is refused leaves no new
	// payee.
	payeeName, err := writeWithPayee(cmd.Context(), database, svc, opts.payee, st, func(b *scheduleddom.Service) error {
		if err := b.Create(cmd.Context(), st); err != nil {
			return fmt.Errorf("failed to create scheduled transaction: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	fmt.Fprintln(w, "Scheduled transaction created successfully!")
	fmt.Fprintf(w, "  Account:   %s\n", acct.Name)
	fmt.Fprintf(w, "  Frequency: %s\n", frequency.DisplayName())
	fmt.Fprintf(w, "  Next Date: %s\n", st.NextDate.String())
	if st.HasAmount() {
		fmt.Fprintf(w, "  Amount:    %s\n", cmdutil.FormatMoney(st.Amount.Money, acct.Currency))
	} else {
		fmt.Fprintf(w, "  Amount:    Variable\n")
	}
	if transferToName != "" {
		fmt.Fprintf(w, "  Transfer to: %s\n", transferToName)
	}
	if payeeName != "" {
		fmt.Fprintf(w, "  Payee:     %s\n", payeeName)
	}
	if categoryName != "" {
		fmt.Fprintf(w, "  Category:  %s\n", categoryName)
	}
	if opts.memo != "" {
		fmt.Fprintf(w, "  Memo:      %s\n", opts.memo)
	}
	if st.AutoPost {
		if st.PostLeadDays > 0 {
			fmt.Fprintf(w, "  Auto-post: Yes (%d days early)\n", st.PostLeadDays)
		} else {
			fmt.Fprintf(w, "  Auto-post: Yes\n")
		}
	}

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
