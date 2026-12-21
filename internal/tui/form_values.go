package tui

import (
	"github.com/haskovec/tmoney/internal/types"
)

// storedMoneyPlaces is the number of decimal places that each money column
// keeps (DECIMAL(19, 4), and DECIMAL(7, 4) for an interest rate). An amount
// per share keeps more: types.PerSharePlaces (perShareFieldValue).
const storedMoneyPlaces = 4

// moneyFieldValue is the text that a form puts in a money field for m. The
// text keeps each decimal place that the column keeps. A form that showed
// fewer (fmt "%.2f") wrote a rounded value back on Save, also when the user
// did not touch the field: an edit of a buy at 185.1234 changed its price to
// 185.12, and an interest rate of 5.125 became 5.12 (HIGH-42). A value with 2
// places or fewer shows 2, as a user types it ("1850.00"). A value from a
// price provider can have more places than the column keeps. It is rounded to
// 4 places, half away from zero, as the database rounds it when it stores it.
func moneyFieldValue(m types.Money) string {
	return fieldValueAt(m, storedMoneyPlaces)
}

// perShareFieldValue is moneyFieldValue for an amount per share: a price or a
// cost per share keeps types.PerSharePlaces (MED-20). At 4 places, an edit of
// a buy at $0.00015 a share showed, and saved, $0.0002.
func perShareFieldValue(m types.Money) string {
	return fieldValueAt(m, types.PerSharePlaces)
}

// fieldValueAt is m rounded to places, half away from zero, with each place
// that it has and never fewer than 2.
func fieldValueAt(m types.Money, places int32) string {
	d := m.Decimal().Round(places)
	if d.Equal(d.Round(2)) {
		return d.StringFixed(2)
	}
	return d.String()
}
