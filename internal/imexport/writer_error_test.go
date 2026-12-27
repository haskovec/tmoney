package imexport

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// errNoSpace is the error of failAfter: the error of a full disk.
var errNoSpace = errors.New("no space left on device")

// failAfter takes the first limit bytes written to it and refuses the rest
// with errNoSpace, as a disk that fills up does. Once it fails, it fails each
// later write too.
type failAfter struct {
	limit int
	got   bytes.Buffer
}

func (w *failAfter) Write(p []byte) (int, error) {
	room := w.limit - w.got.Len()
	if room >= len(p) {
		return w.got.Write(p)
	}
	if room > 0 {
		w.got.Write(p[:room])
	} else {
		room = 0
	}
	return room, errNoSpace
}

// randomExportRecords gives n random records. Some have splits, a transfer
// account, or text that CSV must quote (commas, quotes, line breaks, UTF-8),
// and the memos are long enough that a set of records can fill more than one
// 4 KiB write buffer.
func randomExportRecords(rng *rand.Rand, n int) []ExportRecord {
	text := func(maxLen int) string {
		const chars = "abcxyz ABC 0123 ,\"\n;:é€"
		runes := []rune(chars)
		var b strings.Builder
		for range rng.IntN(maxLen + 1) {
			b.WriteRune(runes[rng.IntN(len(runes))])
		}
		return b.String()
	}
	amount := func() string {
		return fmt.Sprintf("%d.%02d", rng.IntN(20000)-10000, rng.IntN(100))
	}
	records := make([]ExportRecord, n)
	for i := range records {
		rec := ExportRecord{
			Date:     fmt.Sprintf("2024-%02d-%02d", 1+rng.IntN(12), 1+rng.IntN(28)),
			Account:  "Checking " + text(6),
			Payee:    text(20),
			Category: text(12),
			Amount:   amount(),
			Memo:     text(80),
			Status:   []string{"", "C", "R", "P"}[rng.IntN(4)],
		}
		if rng.IntN(5) == 0 {
			rec.CheckNumber = fmt.Sprint(1000 + rng.IntN(9000))
		}
		if rng.IntN(6) == 0 {
			rec.TransferAccount = "Savings " + text(4)
		}
		if rng.IntN(4) == 0 {
			for range 1 + rng.IntN(4) {
				split := ExportSplit{Category: text(12), Amount: amount(), Memo: text(30)}
				if rng.IntN(4) == 0 {
					split.TransferAccount = "Brokerage " + text(4)
				}
				rec.Splits = append(rec.Splits, split)
			}
		}
		records[i] = rec
	}
	return records
}

// csvModelRows gives the rows that WriteCSV must write for records: the
// header, then one row per record with no splits, or a parent row with no
// category and one row per split, with the split's transfer account and S in
// the Split column.
func csvModelRows(records []ExportRecord) [][]string {
	rows := [][]string{csvHeaders}
	row := func(rec ExportRecord, category, amount, memo, transfer, split string) []string {
		return []string{rec.Date, rec.Account, rec.Payee, category, amount, memo, rec.CheckNumber, rec.Status, transfer, split}
	}
	for _, rec := range records {
		if len(rec.Splits) == 0 {
			rows = append(rows, row(rec, rec.Category, rec.Amount, rec.Memo, rec.TransferAccount, ""))
			continue
		}
		rows = append(rows, row(rec, "", rec.Amount, rec.Memo, rec.TransferAccount, ""))
		for _, s := range rec.Splits {
			rows = append(rows, row(rec, s.Category, s.Amount, s.Memo, s.TransferAccount, "S"))
		}
	}
	return rows
}

// TestExportWriters_WriteError_Property gives random records to WriteCSV and
// WriteQIF, with outputs from a few bytes to many times the 4 KiB write
// buffer, and writes them to a writer that fails after k bytes, for each k
// that the case picks: the first byte, random bytes, the last byte of each
// output, and no failure. A writer that takes all of the output gets exactly
// the output (for CSV, the rows of a model, read back with encoding/csv). A
// writer that fails before the last byte makes the write return an error that
// wraps the writer's error, also when the failure comes only with the last
// flush: before HIGH-30, WriteCSV flushed in a defer after it returned, so an
// output that fit in the buffer, or the last part of a longer one, was lost
// with no error.
func TestExportWriters_WriteError_Property(t *testing.T) {
	writers := []struct {
		name  string
		write func(io.Writer, []ExportRecord) error
		check func(t *testing.T, records []ExportRecord, full []byte)
	}{
		{
			name:  "CSV",
			write: WriteCSV,
			check: func(t *testing.T, records []ExportRecord, full []byte) {
				got, err := csv.NewReader(bytes.NewReader(full)).ReadAll()
				if err != nil {
					t.Fatalf("read back: %v", err)
				}
				if want := csvModelRows(records); !slices.EqualFunc(got, want, slices.Equal) {
					t.Fatalf("rows read back = %q, want %q", got, want)
				}
			},
		},
		{
			name: "QIF",
			write: func(w io.Writer, records []ExportRecord) error {
				return WriteQIF(w, records, "checking")
			},
			check: func(t *testing.T, records []ExportRecord, full []byte) {
				if want := "!Type:Bank\n"; !bytes.HasPrefix(full, []byte(want)) {
					t.Fatalf("output starts %q, want %q", full[:min(len(full), 20)], want)
				}
				if got := bytes.Count(full, []byte("\n^\n")); got != len(records) {
					t.Fatalf("output has %d record separators, want %d", got, len(records))
				}
			},
		},
	}

	sawSmall, sawLarge := false, false
	for _, w := range writers {
		for c := range 60 {
			rng := rand.New(rand.NewPCG(uint64(c), 30))
			n := rng.IntN(4)
			if c%2 == 1 {
				n = 20 + rng.IntN(100)
			}
			records := randomExportRecords(rng, n)

			var buf bytes.Buffer
			if err := w.write(&buf, records); err != nil {
				t.Fatalf("%s case %d: write to a buffer: %v", w.name, c, err)
			}
			full := buf.Bytes()
			w.check(t, records, full)
			if len(full) < 4096 {
				sawSmall = true
			} else {
				sawLarge = true
			}

			cuts := []int{0, len(full) - 1, len(full)}
			for range 6 {
				cuts = append(cuts, rng.IntN(len(full)))
			}
			for _, k := range cuts {
				fw := &failAfter{limit: k}
				err := w.write(fw, records)
				if !bytes.Equal(fw.got.Bytes(), full[:min(k, len(full))]) {
					t.Fatalf("%s case %d (%d bytes), fail after %d: the writer got %d bytes that are not the start of the output",
						w.name, c, len(full), k, fw.got.Len())
				}
				if k >= len(full) {
					if err != nil {
						t.Fatalf("%s case %d (%d bytes), fail after %d: error %v, want none", w.name, c, len(full), k, err)
					}
					continue
				}
				if !errors.Is(err, errNoSpace) {
					t.Fatalf("%s case %d (%d bytes), fail after %d: error %v, want one that wraps %v",
						w.name, c, len(full), k, err, errNoSpace)
				}
			}
		}
	}
	if !sawSmall || !sawLarge {
		t.Fatalf("the cases must give outputs below and above the 4 KiB buffer: small %v, large %v", sawSmall, sawLarge)
	}
}

// TestExport_WriteErrorIsReturned checks that ExportService.Export returns
// the error of a writer that fails, in each format, for an export that fits
// in the write buffer.
func TestExport_WriteErrorIsReturned(t *testing.T) {
	for _, format := range []Format{FormatCSV, FormatQIF} {
		t.Run(string(format), func(t *testing.T) {
			acct := makeAccount("Checking", account.TypeChecking)
			txns := []*transaction.Transaction{
				transaction.NewTransaction(acct.ID, makeDate("2024-03-01"), types.MustNewMoney("-50.00")),
				transaction.NewTransaction(acct.ID, makeDate("2024-03-15"), types.MustNewMoney("-120.00")),
			}
			svc := makeExportService([]*account.Account{acct},
				map[string][]*transaction.Transaction{acct.ID.String(): txns}, nil, nil, nil)
			opts := ExportOptions{Format: format}
			var buf bytes.Buffer
			if _, err := svc.Export(t.Context(), &buf, opts); err != nil {
				t.Fatalf("Export to a buffer: %v", err)
			}
			if buf.Len() >= 4096 {
				t.Fatalf("the export is %d bytes; it must fit in the 4 KiB buffer", buf.Len())
			}
			result, err := svc.Export(t.Context(), &failAfter{limit: buf.Len() - 1}, opts)
			if !errors.Is(err, errNoSpace) {
				t.Fatalf("Export error = %v, want one that wraps %v", err, errNoSpace)
			}
			if result != nil {
				t.Fatalf("Export result = %+v, want nil with the error", result)
			}
		})
	}
}
