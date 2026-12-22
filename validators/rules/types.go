package rules

import (
	"errors"
	"reflect"
)

type ValidatorFn = func(val any) error

type ValidatorContext struct {
	Type    reflect.Type
	Kind    reflect.Kind
	Options []any
}

type ContextValidator = func(c ValidatorContext) ValidatorFn
type ContextValidators map[string]ContextValidator

type ValidatorOptionType int

// errNoValue is returned by a rule that needs a value when it gets none.
var errNoValue = errors.New("value is missing")

// byValueKind returns build's rule for a field whose kind is not known when the
// rule is built (reflect.Invalid). Each call builds the rule for the kind of the
// value it checks, so calls running at the same time never share that choice.
// A nil value has no kind and fails with errNil.
func byValueKind(c ValidatorContext, build ContextValidator, errNil error) ValidatorFn {
	return func(val any) error {
		if val == nil {
			return errNil
		}
		vc := c
		vc.Kind = reflect.TypeOf(val).Kind()
		return build(vc)(val)
	}
}

// hasLen reports whether reflect.Value.Len can be called on a value of kind k.
func hasLen(k reflect.Kind) bool {
	switch k {
	case reflect.String, reflect.Slice, reflect.Array, reflect.Map, reflect.Chan:
		return true
	}
	return false
}
