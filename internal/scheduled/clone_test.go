package scheduled

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// scramble writes a new value into every field of v, at every depth, that
// differs from the value that was there. It goes through pointers and slice
// elements, so a field of a split changes too. A kind that it does not know
// (a map, say) stops the test: Clone would have to copy that field too.
func scramble(t *testing.T, v reflect.Value, rng *rand.Rand) {
	t.Helper()
	switch v.Type() {
	case reflect.TypeFor[types.Money]():
		// The cents are never 0, so the delta is never 0.
		delta := types.MustNewMoney(fmt.Sprintf("%d.%02d", rng.IntN(10000), 1+rng.IntN(99)))
		if rng.IntN(2) == 0 {
			delta = delta.Neg()
		}
		v.Set(reflect.ValueOf(v.Interface().(types.Money).Add(delta)))
		return
	case reflect.TypeFor[types.Date]():
		v.Set(reflect.ValueOf(v.Interface().(types.Date).AddDays(1 + rng.IntN(1000))))
		return
	case reflect.TypeFor[types.Timestamp]():
		ts := time.Time(v.Interface().(types.Timestamp))
		v.Set(reflect.ValueOf(types.Timestamp(ts.Add(time.Duration(1+rng.Int64N(1e6)) * time.Second))))
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			scramble(t, v.Elem(), rng)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if !v.Field(i).CanSet() {
				t.Fatalf("scramble: field %s of %s cannot be set; teach scramble its type", v.Type().Field(i).Name, v.Type())
			}
			scramble(t, v.Field(i), rng)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			scramble(t, v.Index(i), rng)
		}
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(v.Int() + 1 + rng.Int64N(100))
	case reflect.Uint8:
		v.SetUint((v.Uint() + 1 + rng.Uint64N(255)) % 256)
	case reflect.String:
		v.SetString(v.String() + string(rune('a'+rng.IntN(26))))
	default:
		t.Fatalf("scramble: kind %s of %s is not handled; Clone may have to copy it", v.Kind(), v.Type())
	}
}

// randomCloneSchedule gives the same schedule for the same seed: each field
// is filled from the seed, with no clock and no random ID. n is the number
// of lines; 0 gives a nil Splits, the shape of a single-line schedule.
func randomCloneSchedule(t *testing.T, seed uint64, n int) *Transaction {
	t.Helper()
	st := &Transaction{}
	if n > 0 {
		st.Splits = make(SplitCollection, n)
		for i := range st.Splits {
			st.Splits[i] = &Split{}
		}
	}
	scramble(t, reflect.ValueOf(st), rand.New(rand.NewPCG(seed, 37)))
	return st
}

// TestTransactionClone_Property: for a random schedule with 0 to 4 lines,
// the clone is equal to the schedule and shares no line with it. A new value
// in every field of the clone, at every depth, leaves the schedule as it was;
// a new value in every field of the schedule leaves the clone as it was.
// The TUI edits a clone of the schedule that a view shows (HIGH-37); a
// shared field would change the view from the save's goroutine.
func TestTransactionClone_Property(t *testing.T) {
	for c := range 500 {
		n := c % 5
		seed := uint64(c)
		st := randomCloneSchedule(t, seed, n)
		want := randomCloneSchedule(t, seed, n)

		clone := st.Clone()
		if clone == st {
			t.Fatalf("case %d: Clone gave the same pointer", c)
		}
		if !reflect.DeepEqual(clone, want) {
			t.Fatalf("case %d: clone = %+v, want %+v", c, clone, want)
		}
		if (st.Splits == nil) != (clone.Splits == nil) {
			t.Fatalf("case %d: Splits nil = %v, clone's nil = %v", c, st.Splits == nil, clone.Splits == nil)
		}
		for i := range st.Splits {
			if clone.Splits[i] == st.Splits[i] {
				t.Fatalf("case %d: line %d is shared with the clone", c, i)
			}
		}

		rng := rand.New(rand.NewPCG(seed, 41))
		scramble(t, reflect.ValueOf(clone), rng)
		if reflect.DeepEqual(clone, want) {
			t.Fatalf("case %d: scramble did not change the clone", c)
		}
		if !reflect.DeepEqual(st, want) {
			t.Fatalf("case %d: a change to the clone changed the schedule: %+v, want %+v", c, st, want)
		}

		// The other direction: the schedule changes, the clone does not.
		clone = st.Clone()
		scramble(t, reflect.ValueOf(st), rng)
		if !reflect.DeepEqual(clone, want) {
			t.Fatalf("case %d: a change to the schedule changed the clone: %+v, want %+v", c, clone, want)
		}
	}
}

// TestTransactionClone_Nil: the clone of a nil schedule is nil, so a caller
// can clone an edit target that is not set.
func TestTransactionClone_Nil(t *testing.T) {
	var st *Transaction
	if st.Clone() != nil {
		t.Error("Clone of a nil schedule is not nil")
	}
}
