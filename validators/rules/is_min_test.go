package rules

import (
	"math"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsMin(t *testing.T) {
	tests := []struct {
		name      string
		valParams ValidatorContext
		val       any
		wantErr   bool
	}{
		{
			name: "valid int min",
			valParams: ValidatorContext{
				Type:    reflect.TypeOf(0),
				Kind:    reflect.Int,
				Options: []any{10},
			},
			val:     15,
			wantErr: false,
		},
		{
			name: "invalid int min",
			valParams: ValidatorContext{
				Type:    reflect.TypeOf(0),
				Kind:    reflect.Int,
				Options: []any{10},
			},
			val:     5,
			wantErr: true,
		},
		{
			name: "valid string len min",
			valParams: ValidatorContext{
				Type:    reflect.TypeOf(""),
				Kind:    reflect.String,
				Options: []any{3},
			},
			val:     "hello",
			wantErr: false,
		},
		{
			name: "invalid string len min",
			valParams: ValidatorContext{
				Type:    reflect.TypeOf(""),
				Kind:    reflect.String,
				Options: []any{3},
			},
			val:     "hi",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := IsMin(tt.valParams)
			err := validator(tt.val)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// A limit that is not a number fails every value instead of acting as 0, and
// a missing value is an error rather than a panic.
func TestIsMinBadLimitAndNil(t *testing.T) {
	// NaN and ±Inf are no limit: every value fails (council CR-03).
	for _, limit := range []any{"NaN", "Inf", "-Inf", math.NaN(), math.Inf(1)} {
		v := IsMin(ValidatorContext{Kind: reflect.Float64, Options: []any{limit}})
		assert.Error(t, v(5), "limit %v", limit)
	}
	for _, kind := range []reflect.Kind{reflect.Int, reflect.String, reflect.Slice, reflect.Invalid} {
		v := IsMin(ValidatorContext{Kind: kind, Options: []any{"abc"}})
		assert.Error(t, v(5), "kind %v", kind)
		assert.Error(t, v("abc"), "kind %v", kind)
	}
	assert.NotPanics(t, func() {
		assert.Error(t, IsMin(ValidatorContext{Kind: reflect.Invalid, Options: []any{1}})(nil))
	})
	// Tag limits arrive as strings.
	v := IsMin(ValidatorContext{Kind: reflect.Int, Options: []any{"3"}})
	assert.Error(t, v(2))
	assert.NoError(t, v(3))
}
