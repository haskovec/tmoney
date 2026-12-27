package security

import (
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/dbtest"
)

// Resolve says "not found" only when no security matches. A failed read is
// an error with its cause, so a locked or damaged file does not look like a
// typo in the selector.
func TestResolve_ReadErrorIsNotNotFound(t *testing.T) {
	database := createTestDB(t)
	svc := NewService(NewRepository(database).WithTx(dbtest.Closed(t)), database)

	for _, tc := range []struct {
		name, ticker, isin, secName string
	}{
		{"by ticker", "VTI", "", ""},
		{"by ISIN", "", "US0378331005", ""},
		{"by name", "", "", "Example Index Fund"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Resolve(t.Context(), tc.ticker, tc.isin, tc.secName)
			if err == nil {
				t.Fatal("Resolve() error = nil, want the read error")
			}
			if strings.Contains(err.Error(), "not found") {
				t.Errorf("Resolve() error = %q, want no \"not found\" for a failed read", err)
			}
			if !strings.Contains(err.Error(), dbtest.ClosedMessage) {
				t.Errorf("Resolve() error = %q, want the cause %q", err, dbtest.ClosedMessage)
			}
		})
	}
}

func TestResolve_MissingIsNotFound(t *testing.T) {
	database := createTestDB(t)
	svc := NewService(NewRepository(database), database)

	for _, tc := range []struct {
		name, ticker, isin, secName, want string
	}{
		{"by ticker", "ZZZZ", "", "", `security with ticker "ZZZZ" not found`},
		{"by ISIN", "", "US0000000000", "", `security with ISIN "US0000000000" not found`},
		{"by name", "", "", "No Such Fund", `security with name "No Such Fund" not found`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Resolve(t.Context(), tc.ticker, tc.isin, tc.secName)
			if err == nil || err.Error() != tc.want {
				t.Errorf("Resolve() error = %v, want %q", err, tc.want)
			}
		})
	}
}
