package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// exportOptions are the inputs to `tmoney export <file>`.
type exportOptions struct {
	file           string
	exportFile     string
	account        string
	fromDate       string
	toDate         string
	formatOverride string
}

// newExportCmd registers `tmoney export <file>`. The database file is
// taken from the persistent `--file` / `-f` flag inherited from the
// root command. The output format is auto-detected from the extension
// unless `--format` is supplied (csv or qif; ofx is not supported).
func newExportCmd() *cobra.Command {
	opts := &exportOptions{}
	cmd := &cobra.Command{
		Use:   "export <file>",
		Short: "Export transactions to CSV or QIF",
		Long: "Export transactions from the database to a CSV or QIF file. " +
			"Format is auto-detected from the output file extension unless " +
			"--format is supplied. Optional --account, --from, and --to " +
			"filters narrow the exported set.",
		Example: "  tmoney -f personal.tdb export finances.csv\n" +
			"  tmoney -f personal.tdb export checking_q1.csv --account Checking \\\n" +
			"    --from 2024-01-01 --to 2024-03-31\n" +
			"  tmoney -f personal.tdb export out.txt --format qif",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			exportFile, err := db.ExpandHome(args[0])
			if err != nil {
				return err
			}
			opts.exportFile = exportFile
			return runExport(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.account, "account", "", "Limit export to a single account")
	cmd.Flags().StringVar(&opts.fromDate, "from", "", "Earliest transaction date (YYYY-MM-DD)")
	cmd.Flags().StringVar(&opts.toDate, "to", "", "Latest transaction date (YYYY-MM-DD)")
	cmd.Flags().StringVar(&opts.formatOverride, "format", "", "Override format detection (csv or qif)")
	return cmd
}

// runExport exports transactions to a file in CSV or QIF format.
func runExport(ctx context.Context, opts *exportOptions, w, errW io.Writer) error {
	if opts.file == "" {
		return fmt.Errorf("export requires --file to specify a database")
	}

	// Detect or override format
	var format imexport.Format
	if opts.formatOverride != "" {
		switch strings.ToLower(opts.formatOverride) {
		case "csv":
			format = imexport.FormatCSV
		case "qif":
			format = imexport.FormatQIF
		default:
			return fmt.Errorf("unsupported export --format value %q (must be csv or qif)", opts.formatOverride)
		}
	} else {
		detected, err := imexport.DetectFormat(opts.exportFile)
		if err != nil {
			return fmt.Errorf("cannot detect format: %w\nUse --format to specify the format explicitly", err)
		}
		if detected == imexport.FormatOFX {
			return fmt.Errorf("OFX format is not supported for export; use csv or qif")
		}
		format = detected
	}

	if err := checkExportTarget(opts.exportFile, opts.file); err != nil {
		return err
	}

	// Open database and services
	database, svc, err := cmdutil.OpenForRead(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	// Build export options
	exportOpts := imexport.ExportOptions{
		Format: format,
	}

	// Resolve account filter
	if opts.account != "" {
		acct, err := svc.Account.GetByName(ctx, opts.account)
		if err != nil {
			return cmdutil.LookupError(err, "account %q", opts.account)
		}
		exportOpts.AccountID = &acct.ID
	}

	// Parse date filters
	if opts.fromDate != "" {
		d, err := types.ParseDate(opts.fromDate)
		if err != nil {
			return fmt.Errorf("invalid --from date: %w", err)
		}
		exportOpts.StartDate = &d
	}
	if opts.toDate != "" {
		d, err := types.ParseDate(opts.toDate)
		if err != nil {
			return fmt.Errorf("invalid --to date: %w", err)
		}
		exportOpts.EndDate = &d
	}

	// The services satisfy the export's provider interfaces.
	exportSvc := imexport.NewExportService(
		svc.Account,
		svc.Transaction,
		svc.Transaction,
		svc.Payee,
		svc.Category,
	)

	// Run the export. The file gets the export only when all of it is on
	// disk, and a failed export keeps the file that was there.
	var result *imexport.ExportResult
	err = writeExportFile(opts.exportFile, func(out io.Writer) error {
		var err error
		result, err = exportSvc.Export(ctx, out, exportOpts)
		return err
	})
	if err != nil {
		return fmt.Errorf("export failed: %w", err)
	}

	// Print summary
	cmdutil.MarkSaved(w)
	fmt.Fprintf(w, "EXPORT COMPLETE: %s\n", filepath.Base(opts.exportFile))
	fmt.Fprintln(w, strings.Repeat("=", 40))
	fmt.Fprintf(w, "Format:       %s\n", strings.ToUpper(string(format)))
	fmt.Fprintf(w, "Accounts:     %d\n", result.AccountCount)
	fmt.Fprintf(w, "Transactions: %d\n", result.TransactionCount)
	fmt.Fprintf(w, "Output file:  %s\n", opts.exportFile)

	return nil
}
