package rules

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsOneOf(t *testing.T) {
	tests := []struct {
		name      string
		valParams ValidatorContext
		val       any
		wantErr   bool
	}{
		{
			name: "valid oneof string",
			valParams: ValidatorContext{
				Type:    reflect.TypeOf(""),
				Kind:    reflect.String,
				Options: []any{"apple", "banana"},
			},
			val:     "apple",
			wantErr: false,
		},
		{
			name: "invalid oneof string",
			valParams: ValidatorContext{
				Type:    reflect.TypeOf(""),
				Kind:    reflect.String,
				Options: []any{"apple", "banana"},
			},
			val:     "cherry",
			wantErr: true,
		},
		{
			name: "valid oneof int",
			valParams: ValidatorContext{
				Type:    reflect.TypeOf(0),
				Kind:    reflect.Int,
				Options: []any{1, 2, 3},
			},
			val:     2,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := IsOneOf(tt.valParams)
			err := validator(tt.val)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

type oneofLevel int

// Options from a validate tag are strings; they are parsed into the field's
// number or bool type. A zero value is left to required, as before.
func TestIsOneOfFromTagStrings(t *testing.T) {
	tests := []struct {
		typ     reflect.Type
		options []any
		valid   []any
		invalid []any
	}{
		{reflect.TypeOf(0), []any{"1", "2", "3"}, []any{1, 2, 3, 0}, []any{4, -1}},
		{reflect.TypeOf(int64(0)), []any{"-5", "9007199254740993"}, []any{int64(-5), int64(9007199254740993)}, []any{int64(9007199254740992)}},
		{reflect.TypeOf(uint8(0)), []any{"7", "255"}, []any{uint8(7), uint8(255)}, []any{uint8(8)}},
		{reflect.TypeOf(uint64(0)), []any{"18446744073709551615"}, []any{uint64(18446744073709551615)}, []any{uint64(1)}},
		{reflect.TypeOf(float64(0)), []any{"1.5", "2"}, []any{1.5, 2.0}, []any{1.25}},
		{reflect.TypeOf(float32(0)), []any{"0.1"}, []any{float32(0.1)}, []any{float32(0.2)}},
		{reflect.TypeOf(false), []any{"true"}, []any{true}, []any{}},
		{reflect.TypeOf(oneofLevel(0)), []any{"1", "2"}, []any{oneofLevel(2)}, []any{oneofLevel(3)}},
		// Options given in code keep working.
		{reflect.TypeOf(0), []any{1, 2}, []any{2}, []any{3}},
	}
	for _, tt := range tests {
		validator := IsOneOf(ValidatorContext{Type: tt.typ, Kind: tt.typ.Kind(), Options: tt.options})
		for _, val := range tt.valid {
			assert.NoError(t, validator(val), "%s %v: %v", tt.typ, tt.options, val)
		}
		for _, val := range tt.invalid {
			assert.Error(t, validator(val), "%s %v: %v", tt.typ, tt.options, val)
		}
	}

	// An option that is not a number of the field's type fails every value.
	validator := IsOneOf(ValidatorContext{Type: reflect.TypeOf(0), Kind: reflect.Int, Options: []any{"1", "two"}})
	assert.Error(t, validator(1))
	validator = IsOneOf(ValidatorContext{Type: reflect.TypeOf(uint8(0)), Kind: reflect.Uint8, Options: []any{"256"}})
	assert.Error(t, validator(uint8(1)))
	// NaN and ±Inf aren't numbers an option can name (council CR-10).
	validator = IsOneOf(ValidatorContext{Type: reflect.TypeOf(0.0), Kind: reflect.Float64, Options: []any{"1.5", "NaN"}})
	assert.Error(t, validator(1.5))
	validator = IsOneOf(ValidatorContext{Type: reflect.TypeOf(float32(0)), Kind: reflect.Float32, Options: []any{"Inf"}})
	assert.Error(t, validator(float32(1)))
}
