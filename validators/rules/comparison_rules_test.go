package rules

import (
	"math"
	"reflect"
	"testing"
)

func TestComparisonRules(t *testing.T) {
	tests := []struct {
		name    string
		rule    func(ValidatorContext) func(any) error
		options []any
		kind    reflect.Kind
		valid   []any
		invalid []any
	}{
		{
			name:    "IsLen String",
			rule:    IsLen,
			options: []any{3},
			kind:    reflect.String,
			valid:   []any{"abc", "123"},
			invalid: []any{"ab", "abcd", ""},
		},
		{
			name:    "IsLen Slice",
			rule:    IsLen,
			options: []any{2},
			kind:    reflect.Slice,
			valid:   []any{[]int{1, 2}, []string{"a", "b"}},
			invalid: []any{[]int{1}, []int{1, 2, 3}, []int{}},
		},
		{
			name:    "IsGt Int",
			rule:    IsGt,
			options: []any{10},
			kind:    reflect.Int,
			valid:   []any{11, 100},
			invalid: []any{10, 9, 0, -1},
		},
		{
			name:    "IsLte Float",
			rule:    IsLte,
			options: []any{5.5},
			kind:    reflect.Float64,
			valid:   []any{5.5, 5.0, -10.0},
			invalid: []any{5.6, 10.0},
		},
		{
			// On strings eq and ne compare the value; len checks the length.
			name:    "IsEq String Value",
			rule:    IsEq,
			options: []any{"admin"},
			kind:    reflect.String,
			valid:   []any{"admin"},
			invalid: []any{"Admin", "admin ", "", "12345"},
		},
		{
			name:    "IsNe String Value",
			rule:    IsNe,
			options: []any{"root"},
			kind:    reflect.String,
			valid:   []any{"admin", "", "Root", "4444"},
			invalid: []any{"root"},
		},
		{
			name:    "IsEq String Value Of Any Field",
			rule:    IsEq,
			options: []any{"admin"},
			kind:    reflect.Invalid,
			valid:   []any{"admin"},
			invalid: []any{"guest"},
		},
		{
			name:    "IsNe Slice Len",
			rule:    IsNe,
			options: []any{"0"},
			kind:    reflect.Slice,
			valid:   []any{[]int{1}},
			invalid: []any{[]int{}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := tt.rule(ValidatorContext{Kind: tt.kind, Options: tt.options})

			for _, val := range tt.valid {
				if err := validator(val); err != nil {
					t.Errorf("%s(%v) expected valid, got error: %v", tt.name, val, err)
				}
			}

			for _, val := range tt.invalid {
				if err := validator(val); err == nil {
					t.Errorf("%s(%v) expected invalid, got nil (valid)", tt.name, val)
				}
			}
		})
	}
}

type comparisonRole string

// eq and ne compare a named string type by value, as they do a string, not by
// length (council CR-04).
func TestEqualityNamedString(t *testing.T) {
	for _, ctx := range []ValidatorContext{{}, {Kind: reflect.String, Type: reflect.TypeOf(comparisonRole(""))}} {
		eq := func(opt string, v any) error { ctx.Options = []any{opt}; return IsEq(ctx)(v) }
		ne := func(opt string, v any) error { ctx.Options = []any{opt}; return IsNe(ctx)(v) }
		if err := eq("admin", comparisonRole("admin")); err != nil {
			t.Errorf("eq=admin rejected admin: %v", err)
		}
		if eq("admin", comparisonRole("other")) == nil {
			t.Error("eq=admin passed other")
		}
		if eq("5", comparisonRole("12345")) == nil {
			t.Error("eq=5 passed 12345 by its length")
		}
		if err := ne("5", comparisonRole("12345")); err != nil {
			t.Errorf("ne=5 rejected 12345: %v", err)
		}
		if ne("root", comparisonRole("root")) == nil {
			t.Error("ne=root passed root")
		}
	}
}

// A limit of NaN or ±Inf fails every value (council CR-03).
func TestComparisonRulesNonFiniteLimit(t *testing.T) {
	for _, rule := range []func(ValidatorContext) func(any) error{IsLen, IsEq, IsNe, IsLt, IsGt, IsLte, IsGte} {
		for _, limit := range []any{"NaN", "+Inf", "-Infinity", math.Inf(-1)} {
			validator := rule(ValidatorContext{Kind: reflect.Float64, Options: []any{limit}})
			if err := validator(5.0); err == nil {
				t.Errorf("limit %v: 5 passed", limit)
			}
		}
	}
}

// A missing value fails a comparison instead of panicking.
func TestComparisonRulesNil(t *testing.T) {
	for _, rule := range []func(ValidatorContext) func(any) error{IsLen, IsEq, IsNe, IsLt, IsGt, IsLte, IsGte} {
		for _, kind := range []reflect.Kind{reflect.Invalid, reflect.String, reflect.Slice, reflect.Int} {
			validator := rule(ValidatorContext{Kind: kind, Options: []any{"1"}})
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("kind %v: panicked on nil: %v", kind, r)
					}
				}()
				if err := validator(nil); err == nil {
					t.Errorf("kind %v: nil value passed", kind)
				}
			}()
		}
	}
}
