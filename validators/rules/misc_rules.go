package rules

import (
	"encoding/json"
	"errors"
	"reflect"
)

func IsBoolean(c ValidatorContext) func(val any) error {
	return func(val any) error {
		if val == nil {
			return errors.New("value must be a boolean or a string representation of boolean")
		}
		kind := c.Kind
		if kind == reflect.Invalid {
			kind = reflect.TypeOf(val).Kind()
		}

		if kind == reflect.Bool {
			return nil
		}

		if kind == reflect.String {
			v, ok := val.(string)
			if !ok {
				return errors.New("invalid boolean value")
			}
			if v == "true" || v == "false" || v == "1" || v == "0" {
				return nil
			}
		}

		return errors.New("value must be a boolean or a string representation of boolean")
	}
}

func IsJSON(c ValidatorContext) func(val any) error {
	return func(val any) error {
		v, ok := val.(string)
		if !ok {
			return errors.New("invalid json value. value must be a string")
		}
		if v == "" {
			return errors.New("json value cannot be empty")
		}
		if !json.Valid([]byte(v)) {
			return errors.New("value must be valid json")
		}
		return nil
	}
}

// IsDefault checks that the value is the zero value for its type (or
// missing). It never sets a value.
func IsDefault(c ValidatorContext) func(val any) error {
	return func(val any) error {
		v := reflect.ValueOf(val)
		if !v.IsValid() || v.IsZero() {
			return nil
		}
		return errors.New("value must be the default (zero) value")
	}
}
