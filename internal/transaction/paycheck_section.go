package transaction

import "github.com/haskovec/tmoney/internal/types"

// The paycheck_section of a split line: its role in a paycheck. The CHECK of
// transaction_splits and scheduled_split_items allows only these values and
// NULL, the section of a line that the paycheck wizard did not make.
const (
	PaycheckSectionEarnings          = "earnings"
	PaycheckSectionPreTax            = "pre_tax"
	PaycheckSectionTax               = "tax"
	PaycheckSectionPostTax           = "post_tax"
	PaycheckSectionNetPayDestination = "net_pay_destination"
)

// paycheckSections are the values that a set paycheck_section can have.
var paycheckSections = []string{
	PaycheckSectionEarnings,
	PaycheckSectionPreTax,
	PaycheckSectionTax,
	PaycheckSectionPostTax,
	PaycheckSectionNetPayDestination,
}

// ValidatePaycheckSection adds an error to v when section is set to a value
// that is not one of paycheckSections. An unset section is valid; a set empty
// string is not, because the database refuses it.
func ValidatePaycheckSection(v *types.Validator, section types.NullableString) {
	if section.Valid {
		v.OneOf("paycheck_section", section.String, paycheckSections)
	}
}
