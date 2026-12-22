package rules

import (
	"errors"
	"fmt"
	"math"
	"reflect"

	"github.com/michaelolof/gofi/utils"
)

// Helper to get float64 value from limit option
func getLimit(opts []any) (float64, error) {
	if len(opts) != 1 {
		return 0, errors.New("validation rule requires 1 limit argument")
	}
	return finiteLimit(opts[0])
}

// finiteLimit reads a rule's limit as a number. NaN and ±Inf are not limits:
// no value compares with NaN, and an infinite limit passes or fails every
// value.
func finiteLimit(opt any) (float64, error) {
	v, err := utils.AnyValueToFloat(opt)
	if err == nil && (math.IsNaN(v) || math.IsInf(v, 0)) {
		return 0, fmt.Errorf("validation rule limit %v is not a finite number", opt)
	}
	return v, err
}

// Helper to evaluate comparison. Strings and collections are compared by
// length, numbers by value.
func evaluateComparison(c ValidatorContext, check func(float64, float64) bool, errFmt string) func(val any) error {
	limit, err := getLimit(c.Options)

	return func(val any) error {
		if err != nil {
			return err
		}
		if val == nil {
			return errNoValue
		}

		// The value's own kind decides the comparison, so a rule built
		// without a kind (reflect.Invalid) needs no shared state.
		v := reflect.ValueOf(val)
		var currentVal float64

		switch kind := v.Kind(); kind {
		case reflect.String, reflect.Slice, reflect.Array, reflect.Map:
			currentVal = float64(v.Len())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			currentVal = float64(v.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			currentVal = float64(v.Uint())
		case reflect.Float32, reflect.Float64:
			currentVal = v.Float()
		default:
			return fmt.Errorf("unsupported type %v for comparison", kind)
		}

		if check(currentVal, limit) {
			return nil
		}
		return fmt.Errorf(errFmt, limit)
	}
}

// evaluateEquality compares a string, named string types included, by value
// with the rule's option, and anything else like evaluateComparison:
// collections by length, numbers by value.
func evaluateEquality(c ValidatorContext, equal bool, errFmt, strErrFmt string) func(val any) error {
	other := evaluateComparison(c, func(v, l float64) bool { return (v == l) == equal }, errFmt)

	var want string
	var err error
	if len(c.Options) != 1 {
		err = errors.New("validation rule requires 1 argument")
	} else if s, ok := c.Options[0].(string); ok {
		want = s
	} else {
		want = fmt.Sprint(c.Options[0])
	}

	return func(val any) error {
		s, ok := val.(string)
		if !ok {
			if v := reflect.ValueOf(val); v.Kind() == reflect.String {
				s, ok = v.String(), true
			}
		}
		if !ok {
			return other(val)
		}
		if err != nil {
			return err
		}
		if (s == want) == equal {
			return nil
		}
		return fmt.Errorf(strErrFmt, want)
	}
}

func IsLen(c ValidatorContext) func(val any) error {
	return evaluateComparison(c, func(v, l float64) bool { return v == l }, "value length must be %f")
}

// IsEq checks that a string equals the option, a number equals it, or a
// collection has that many elements.
func IsEq(c ValidatorContext) func(val any) error {
	return evaluateEquality(c, true, "value must be equal to %f", "value must be equal to %q")
}

// IsNe checks that a string differs from the option, a number differs from it,
// or a collection does not have that many elements.
func IsNe(c ValidatorContext) func(val any) error {
	return evaluateEquality(c, false, "value must not be equal to %f", "value must not be equal to %q")
}

func IsLt(c ValidatorContext) func(val any) error {
	return evaluateComparison(c, func(v, l float64) bool { return v < l }, "value must be less than %f")
}

func IsGt(c ValidatorContext) func(val any) error {
	return evaluateComparison(c, func(v, l float64) bool { return v > l }, "value must be greater than %f")
}

func IsLte(c ValidatorContext) func(val any) error {
	return evaluateComparison(c, func(v, l float64) bool { return v <= l }, "value must be less than or equal to %f")
}

func IsGte(c ValidatorContext) func(val any) error {
	return evaluateComparison(c, func(v, l float64) bool { return v >= l }, "value must be greater than or equal to %f")
}
