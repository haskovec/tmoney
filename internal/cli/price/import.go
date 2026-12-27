package price

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/imexport"
	pricedom "github.com/haskovec/tmoney/internal/price"
	"github.com/spf13/cobra"
)

// priceImportOptions are the inputs to `tmoney price import`.
type priceImportOptions struct {
	file      string
	csvPath   string
	overwrite bool
}

// newPriceImportCmd registers `tmoney price import <file>`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command. `--overwrite` causes existing
// prices on matching dates to be replaced instead of skipped.
func newPriceImportCmd() *cobra.Command {
	opts := &priceImportOptions{}
	cmd := &cobra.Command{
		Use:          "import <file>",
		Short:        "Import prices from a CSV file",
		Long:         "Bulk-import prices from a CSV file. The CSV must have Date, Ticker, and Price columns. An optional Currency column picks the security when one ticker is on file in more than one currency; without it, such a row is not imported. Existing prices on matching dates are skipped unless --overwrite is set.",
		Example:      "  tmoney price import prices.csv\n  tmoney price import prices.csv --overwrite",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			csvPath, err := db.ExpandHome(args[0])
			if err != nil {
				return err
			}
			opts.csvPath = csvPath
			return runPriceImport(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().BoolVar(&opts.overwrite, "overwrite", false, "Overwrite existing prices on matching dates")
	return cmd
}

// runPriceImport imports prices from a CSV file.
func runPriceImport(ctx context.Context, opts *priceImportOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	file, err := os.Open(opts.csvPath)
	if err != nil {
		return fmt.Errorf("failed to open import file: %w", err)
	}
	defer file.Close()

	parseResult, err := imexport.ParsePriceCSV(file)
	if err != nil {
		return fmt.Errorf("failed to parse price CSV: %w", err)
	}

	if parseResult.HasErrors() {
		for _, e := range parseResult.Errors {
			fmt.Fprintf(w, "  Warning: %s\n", e.Error())
		}
	}

	if len(parseResult.Records) == 0 {
		fmt.Fprintln(w, "No valid price records found in CSV file.")
		return nil
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	var prices []*pricedom.Price
	tickerErrors := 0
	hiddenSkipped := 0
	for _, rec := range parseResult.Records {
		sec, reason, err := imexport.PriceSecurity(ctx, svc.Security, rec)
		if err != nil {
			return fmt.Errorf("line %d: failed to look up ticker %q: %w", rec.SourceLine, rec.Ticker, err)
		}
		if sec == nil {
			fmt.Fprintf(w, "  Warning: line %d: %s\n", rec.SourceLine, reason)
			tickerErrors++
			continue
		}
		if sec.Hidden {
			fmt.Fprintf(w, "  Warning: line %d: skipping hidden security %q\n", rec.SourceLine, rec.Ticker)
			hiddenSkipped++
			continue
		}

		p := pricedom.NewPrice(sec.ID, rec.Date, rec.Price, pricedom.SourceImport)
		prices = append(prices, p)
	}

	if len(prices) == 0 {
		fmt.Fprintln(w, "No prices to import after resolving tickers.")
		return nil
	}

	result, err := svc.Price.BulkImport(ctx, prices, opts.overwrite)
	if err != nil {
		return fmt.Errorf("failed to import prices: %w", err)
	}

	fmt.Fprintf(w, "IMPORT COMPLETE: %s\n", filepath.Base(opts.csvPath))
	fmt.Fprintf(w, "  Total rows:     %d\n", result.Total+tickerErrors+hiddenSkipped+len(parseResult.Errors))
	fmt.Fprintf(w, "  Imported:       %d\n", result.Imported)
	fmt.Fprintf(w, "  Skipped:        %d\n", result.Skipped)
	if tickerErrors > 0 {
		fmt.Fprintf(w, "  Not matched:    %d\n", tickerErrors)
	}
	if hiddenSkipped > 0 {
		fmt.Fprintf(w, "  Hidden:         %d\n", hiddenSkipped)
	}
	if len(parseResult.Errors) > 0 {
		fmt.Fprintf(w, "  Parse errors:   %d\n", len(parseResult.Errors))
	}

	if result.Imported > 0 {
		cmdutil.AutoBackupAfterModification(database, w, errW)
	}
	return nil
}
