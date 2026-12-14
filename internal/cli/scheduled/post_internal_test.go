package scheduled

import (
	"bytes"
	"errors"
	"testing"

	scheduleddom "github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// printScheduleNext shows the state of a schedule after a post or a skip. A
// failed read of the schedule must not show as "Completed": the write is
// saved, and the schedule can still have occurrences.
func TestPrintScheduleNext(t *testing.T) {
	next := types.MustParseDate("2025-02-01")
	for _, tc := range []struct {
		name string
		st   *scheduleddom.Transaction
		err  error
		want string
	}{
		{
			name: "next date",
			st:   &scheduleddom.Transaction{NextDate: next},
			want: "  Next:        2025-02-01\n",
		},
		{
			name: "completed",
			st: &scheduleddom.Transaction{
				NextDate:             next,
				OccurrencesRemaining: types.NullableInt{Int64: 0, Valid: true},
			},
			want: "  Status:      Completed (no more occurrences)\n",
		},
		{
			name: "failed read",
			err:  errors.New("database is locked"),
			want: "  Next:        unknown (failed to read the schedule: database is locked)\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			printScheduleNext(&buf, tc.st, tc.err)
			if got := buf.String(); got != tc.want {
				t.Errorf("printScheduleNext() = %q, want %q", got, tc.want)
			}
		})
	}
}
