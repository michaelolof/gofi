package rules

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStringRules(t *testing.T) {
	tests := []struct {
		name    string
		rule    func(ValidatorContext) func(any) error
		options []any
		valid   []any
		invalid []any
	}{
		{
			name:    "NotEmpty",
			rule:    IsNotEmpty,
			valid:   []any{"a", 1, []string{"x"}, []any{1}, map[string]int{"a": 1}, [1]int{0}},
			invalid: []any{"", 0, []string{}, []any{}, map[string]string{}, [0]int{}},
		},
		{
			name:    "Contains",
			rule:    Contains,
			options: []any{"bar"},
			valid:   []any{"foobar", "bar", "barbaz"},
			invalid: []any{"foo", "baz", ""},
		},
		{
			name:    "ContainsAny",
			rule:    ContainsAny,
			options: []any{"!@#"},
			valid:   []any{"hello!", "email@", "#hashtag"},
			invalid: []any{"hello", "world"},
		},
		{
			name:    "StartsWith",
			rule:    StartsWith,
			options: []any{"https"},
			valid:   []any{"https://google.com", "https"},
			invalid: []any{"http://google.com", "www.google.com"},
		},
		{
			name:    "EndsWith",
			rule:    EndsWith,
			options: []any{".com"},
			valid:   []any{"google.com", "example.com"},
			invalid: []any{"google.org", "google.co"},
		},
		{
			name:    "IsLowercase",
			rule:    IsLowercase,
			valid:   []any{"hello", "world", "123"},
			invalid: []any{"Hello", "WORLD", "HeLLo"},
		},
		{
			name:    "Excludes",
			rule:    Excludes,
			options: []any{"admin"},
			valid:   []any{"user", "guest"},
			invalid: []any{"admin", "administrator", "superadmin"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := tt.rule(ValidatorContext{Kind: reflect.String, Options: tt.options})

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

// containsrune and excludesrune take their rune from a validate tag as a
// one-character string.
func TestRuneRulesFromTagStrings(t *testing.T) {
	str := ValidatorContext{Type: reflect.TypeOf(""), Kind: reflect.String}

	c := str
	c.Options = []any{"a"}
	assert.NoError(t, ContainsRune(c)("cat"))
	assert.Error(t, ContainsRune(c)("dog"))
	assert.NoError(t, ExcludesRune(c)("dog"))
	assert.Error(t, ExcludesRune(c)("cat"))

	c.Options = []any{"é"}
	assert.NoError(t, ContainsRune(c)("café"))
	assert.Error(t, ExcludesRune(c)("café"))

	// Runes given in code keep working.
	c.Options = []any{'z'}
	assert.NoError(t, ContainsRune(c)("zip"))
	assert.Error(t, ExcludesRune(c)("zip"))

	// More or less than one rune is not a rune option: every value fails.
	for _, opt := range []any{"ab", "", "\xff"} {
		c.Options = []any{opt}
		assert.Error(t, ContainsRune(c)("ab"), "%q", opt)
		assert.Error(t, ExcludesRune(c)("xyz"), "%q", opt)
	}
}
