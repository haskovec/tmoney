package types

import (
	"database/sql"
	"errors"
	"math"
	"math/big"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"unicode/utf8"

	"github.com/duckdb/duckdb-go/v2"
)

func quickConfig(seed int64) *quick.Config {
	return &quick.Config{MaxCount: 1000, Rand: rand.New(rand.NewSource(seed))}
}

// TestDecimalScan_Property scans one number in each form that a driver can
// give it. Money and Quantity must read the same number from each form.
func TestDecimalScan_Property(t *testing.T) {
	prop := func(units int64, scale uint8) bool {
		dec := duckdb.Decimal{Width: 38, Scale: scale % 9, Value: big.NewInt(units)}
		forms := []struct {
			want   string
			values []any
		}{
			{dec.String(), []any{dec, &dec, dec.String(), []byte(dec.String())}},
			{strconv.FormatInt(units, 10), []any{units}},
			{strconv.Itoa(int(int32(units))), []any{float64(int32(units))}},
		}
		for _, form := range forms {
			want := form.want
			for _, value := range form.values {
				var m Money
				var q Quantity
				if err := m.Scan(value); err != nil || !m.Equal(MustNewMoney(want)) {
					t.Logf("Money.Scan(%T %v) = %s, %v; want %s", value, value, m, err, want)
					return false
				}
				if err := q.Scan(value); err != nil || !q.Equal(MustNewQuantity(want)) {
					t.Logf("Quantity.Scan(%T %v) = %s, %v; want %s", value, value, q, err, want)
					return false
				}
			}
		}
		return true
	}
	if err := quick.Check(prop, quickConfig(1)); err != nil {
		t.Error(err)
	}
}

// scanTarget is one type of this package with a Scan method.
type scanTarget struct {
	name string
	good any // a value that the type can read
	// fresh returns a scanner that holds good already.
	fresh func(t *testing.T) sql.Scanner
	// nullable is true for a type with a Valid field.
	nullable bool
}

func scanTargets() []scanTarget {
	target := func(good any, zero func() sql.Scanner) scanTarget {
		typ := reflect.TypeOf(zero()).Elem()
		return scanTarget{
			name: typ.Name(),
			good: good,
			fresh: func(t *testing.T) sql.Scanner {
				t.Helper()
				s := zero()
				if err := s.Scan(good); err != nil {
					t.Fatalf("Scan(%v): %v", good, err)
				}
				return s
			},
			nullable: strings.HasPrefix(typ.Name(), "Nullable"),
		}
	}
	const id, day, instant = "01a18f6e-2f42-77b4-8115-740eb4a60f77", "2026-03-04", "2026-03-04T05:06:07Z"
	return []scanTarget{
		target(id, func() sql.Scanner { return new(ID) }),
		target("12.5", func() sql.Scanner { return new(Money) }),
		target("12.5", func() sql.Scanner { return new(Quantity) }),
		target(instant, func() sql.Scanner { return new(Timestamp) }),
		target(day, func() sql.Scanner { return new(Date) }),
		target(id, func() sql.Scanner { return new(NullableID) }),
		target("12.5", func() sql.Scanner { return new(NullableMoney) }),
		target("12.5", func() sql.Scanner { return new(NullableQuantity) }),
		target(instant, func() sql.Scanner { return new(NullableTimestamp) }),
		target(day, func() sql.Scanner { return new(NullableDate) }),
	}
}

// TestScan_FailureLeavesNoValue scans values that no type can read into a
// variable that holds a value already. A Nullable type must then be NULL, and
// any other type must keep its old value. NaN and the infinities are here too:
// a decimal cannot hold them, and the scan must fail and not panic. So are the
// duckdb.Decimals with no number in them, whose String method panics.
func TestScan_FailureLeavesNoValue(t *testing.T) {
	bad := []any{"not a value", []byte("not a value"), "", true, struct{}{}, math.NaN(), math.Inf(1), math.Inf(-1),
		(*duckdb.Decimal)(nil), duckdb.Decimal{}, &duckdb.Decimal{}}
	for _, tt := range scanTargets() {
		t.Run(tt.name, func(t *testing.T) {
			for _, value := range bad {
				got := tt.fresh(t)
				want := tt.fresh(t)
				if tt.nullable {
					want = reflect.New(reflect.TypeOf(got).Elem()).Interface().(sql.Scanner)
				}
				if err := got.Scan(value); err == nil {
					t.Errorf("Scan(%T %+v) gave no error", value, value)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("after a failed Scan(%T %v): %+v, want %+v", value, value, got, want)
				}
			}
		})
	}
}

// TestScan_NullAndReuse scans a NULL over a value, then a value over the NULL.
func TestScan_NullAndReuse(t *testing.T) {
	for _, tt := range scanTargets() {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.fresh(t)
			if err := got.Scan(nil); err != nil {
				t.Fatalf("Scan(nil): %v", err)
			}
			if zero := reflect.New(reflect.TypeOf(got).Elem()).Interface(); !reflect.DeepEqual(got, zero) {
				t.Errorf("after Scan(nil): %+v, want %+v", got, zero)
			}
			if err := got.Scan(tt.good); err != nil {
				t.Fatalf("Scan(%v): %v", tt.good, err)
			}
			if want := tt.fresh(t); !reflect.DeepEqual(got, want) {
				t.Errorf("after a NULL, Scan(%v) = %+v, want %+v", tt.good, got, want)
			}
			if tt.nullable && !reflect.ValueOf(got).Elem().FieldByName("Valid").Bool() {
				t.Errorf("Scan(%v) left Valid false", tt.good)
			}
		})
	}
}

// TestMaxLength_CountsCharacters_Property checks the limit against text of any
// script: the message says "characters", so the limit counts characters and
// not the bytes that UTF-8 needs for them.
func TestMaxLength_CountsCharacters_Property(t *testing.T) {
	prop := func(text string, slack int8) bool {
		limit := max(utf8.RuneCountInString(text)+int(slack%3), 0)
		refused := NewValidator().MaxLength("name", text, limit).HasErrors()
		return refused == (utf8.RuneCountInString(text) > limit)
	}
	if err := quick.Check(prop, quickConfig(2)); err != nil {
		t.Error(err)
	}
}

// TestServiceValidationError_Unwrap reaches the errors that the service error
// holds through a wrapped error.
func TestServiceValidationError_Unwrap(t *testing.T) {
	want := ValidationErrors{{Field: "name", Message: "is required"}, {Field: "memo", Message: "is too long"}}
	wrapped := errors.Join(errors.New("other"), &ServiceValidationError{Errors: want})
	got, ok := errors.AsType[ValidationErrors](wrapped)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("errors.AsType[ValidationErrors] = %v, %v; want %v", got, ok, want)
	}
	if errors.Unwrap(&ServiceValidationError{}) != nil {
		t.Error("an error with no validation errors must unwrap to nil")
	}
}
