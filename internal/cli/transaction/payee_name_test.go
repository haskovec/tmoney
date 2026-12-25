package transaction_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/payee"
)

// TestPayeeName_AddAndEdit: a --payee that is blank or too long refuses the
// command and changes nothing. Spaces around the name of a payee on file find
// that payee, and "" is no payee.
func TestPayeeName_AddAndEdit(t *testing.T) {
	for _, verb := range []string{"add", "edit"} {
		for _, tc := range []struct{ name, payee, wantErr string }{
			{"blank", "   ", "name: is required"},
			{"too long", strings.Repeat("x", payee.MaxNameLength+1), "name: must be at most 255 characters"},
			{"spaces around a payee on file", " Corner Shop ", ""},
			{"no payee", "", ""},
		} {
			t.Run(verb+"/"+tc.name, func(t *testing.T) {
				f := setupNewPayeeFile(t)
				before := readNewPayeeState(t, f)
				args := []string{"transaction", "add", "--account", "Checking", "--amount", "-20", "--date", "2026-03-01"}
				if verb == "edit" {
					args = []string{"transaction", "edit", "--txn-id", f.rowID.String()}
				}
				args = append(args, "--payee", tc.payee, "--file", f.path)
				err := cli.ExecuteWith(args, &bytes.Buffer{}, &bytes.Buffer{})
				after := readNewPayeeState(t, f)

				if tc.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
						t.Fatalf("error = %v, want %q", err, tc.wantErr)
					}
					if after != before {
						t.Fatalf("a refused command changed the file:\nbefore %+v\nafter  %+v", before, after)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if after.payees != before.payees {
					t.Fatalf("payees: got %d, want %d", after.payees, before.payees)
				}
				if tc.payee != "" {
					assertRowsHavePayee(t, f, "Corner Shop", verb)
				}
			})
		}
	}
}
