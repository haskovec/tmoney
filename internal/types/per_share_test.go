package types

import (
	"math/rand"
	"strings"
	"testing"
	"testing/quick"

	"github.com/alpacahq/alpacadecimal"
)

// FormatPerShare (MED-20): an amount of 1 or more reads to the cent, as Format
// gives it; a smaller one keeps each place it has, up to PerSharePlaces, so a
// price below one cent does not read as $0.00.
func TestMoney_FormatPerShare_Examples(t *testing.T) {
	for in, want := range map[string]string{
		"185.1234":     "$185.12",
		"185":          "$185.00",
		"1":            "$1.00",
		"0.99999999":   "$0.99999999",
		"0.999999995":  "$1.00", // rounds to 1 at 8 places
		"0.5":          "$0.50",
		"0.00015":      "$0.00015",
		"0.000000004":  "$0.00",
		"0.000000005":  "$0.00000001",
		"0.123456789":  "$0.12345679",
		"-0.00015":     "-$0.00015",
		"-12.345":      "-$12.35",
		"-0.000000004": "$0.00",
	} {
		if got := MustNewMoney(in).FormatPerShare("USD"); got != want {
			t.Errorf("FormatPerShare(%s) = %q, want %q", in, got, want)
		}
	}
	if got := MustNewMoney("0.00015").FormatPerShare("JPY"); got != "JPY 0.00015" {
		t.Errorf("FormatPerShare(0.00015, JPY) = %q, want %q", got, "JPY 0.00015")
	}
	if got := MustNewMoney("-0.00015").PerShareString(); got != "-0.00015" {
		t.Errorf("PerShareString(-0.00015) = %q, want -0.00015", got)
	}
}

// For any amount, FormatPerShare reads back as the amount at 8 places when it
// is below 1, and as Format gives it otherwise; it shows 2 to 8 places.
func TestMoney_FormatPerShare_Property(t *testing.T) {
	prop := func(units int64, scale uint8) bool {
		m := NewMoneyFromDecimal(alpacadecimal.NewFromInt(units % 1_000_000_000_000).Shift(-int32(scale % 12)))
		got := m.FormatPerShare("USD")
		rounded := m.Decimal().Round(PerSharePlaces)
		if rounded.Abs().GreaterThanOrEqual(alpacadecimal.NewFromInt(1)) {
			if want := m.Format("USD"); got != want {
				t.Logf("FormatPerShare(%s) = %q, want Format's %q", m, got, want)
				return false
			}
			return true
		}
		digits := strings.TrimPrefix(strings.TrimPrefix(got, "-"), "$")
		back, err := NewMoney(digits)
		if err != nil {
			t.Logf("FormatPerShare(%s) = %q does not parse: %v", m, got, err)
			return false
		}
		if !back.Decimal().Equal(rounded.Abs()) {
			t.Logf("FormatPerShare(%s) = %q, reads back as %s, want %s", m, got, back, rounded.Abs())
			return false
		}
		places := len(digits) - strings.IndexByte(digits, '.') - 1
		if places < 2 || places > PerSharePlaces {
			t.Logf("FormatPerShare(%s) = %q has %d places, want 2 to %d", m, got, places, PerSharePlaces)
			return false
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 5000, Rand: rand.New(rand.NewSource(46))}); err != nil {
		t.Error(err)
	}
}

// IsPositivePerShare is true exactly when the amount is at least
// 0.000000005, the smallest amount that 8 places keep above 0 (it rounds half
// away from zero, as DuckDB does).
func TestMoney_IsPositivePerShare_Property(t *testing.T) {
	edge := alpacadecimal.New(5, -(PerSharePlaces + 1))
	prop := func(units int64, scale uint8) bool {
		m := NewMoneyFromDecimal(alpacadecimal.New(units%1_000_000, -int32(scale%14)))
		if want := m.Decimal().GreaterThanOrEqual(edge); m.IsPositivePerShare() != want {
			t.Logf("IsPositivePerShare(%s) = %v, want %v", m, !want, want)
			return false
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 5000, Rand: rand.New(rand.NewSource(46))}); err != nil {
		t.Error(err)
	}
	if !strings.Contains(PerShareRoundsToZeroMessage(), "at least 0.000000005") {
		t.Errorf("PerShareRoundsToZeroMessage() = %q, want it to name 0.000000005", PerShareRoundsToZeroMessage())
	}
}
