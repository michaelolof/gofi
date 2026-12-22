package validators

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/michaelolof/gofi/validators/rules"
)

// Validate validates a single value against a rule string using the
// built-in rules.
// ruleString format: "required,min=10,max=20,oneof=red green blue"
func Validate(val any, rulesStr string) error {
	return ValidateWith(val, rulesStr, nil)
}

// CheckRules reports an error if rulesStr names a rule that is neither
// built in nor in custom, or combines omitempty with required or present.
func CheckRules(rulesStr string, custom rules.ContextValidators) error {
	_, err := checkRuleDefs(parseRules(rulesStr), custom)
	return err
}

// ruleFlags records the modifiers a rule string uses.
type ruleFlags struct {
	omitEmpty, required, allowZero bool
}

// checkRuleDefs checks every rule in defs, as CheckRules does, and reports
// which modifiers they use.
func checkRuleDefs(defs []ruleDefinition, custom rules.ContextValidators) (ruleFlags, error) {
	var f ruleFlags
	var present bool
	for _, def := range defs {
		if !IsKnownRule(def.Name, custom) {
			return f, fmt.Errorf("unknown validation rule %q", def.Name)
		}
		switch def.Name {
		case OmitEmpty:
			f.omitEmpty = true
		case "required":
			f.required = true
		case "present":
			present = true
		case "allow_zero":
			f.allowZero = true
		}
	}
	if f.omitEmpty && (f.required || present) {
		return f, errors.New("omitempty cannot be combined with required or present")
	}
	return f, nil
}

// ValidateWith validates a single value against a rule string using the
// built-in rules and the rules in custom. Every rule is checked before any
// runs, as when a route is registered: an unknown rule, or omitempty combined
// with required or present, is an error whatever the value. As on request
// fields, required with allow_zero accepts a zero value but not a missing one.
func ValidateWith(val any, rulesStr string, custom rules.ContextValidators) error {
	if rulesStr == "" {
		return nil
	}

	ruleDefs := parseRules(rulesStr)
	flags, err := checkRuleDefs(ruleDefs, custom)
	if err != nil {
		return err
	}

	// Rules check the value a pointer points to; a nil pointer is no value.
	if val != nil {
		rv := reflect.ValueOf(val)
		for rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				val = nil
				break
			}
			rv = rv.Elem()
			val = rv.Interface()
		}
	}

	if flags.omitEmpty && IsEmpty(val) {
		return nil
	}

	valType := reflect.TypeOf(val)
	valKind := reflect.Invalid
	if valType != nil {
		valKind = valType.Kind()
	}

	for _, def := range ruleDefs {
		name := def.Name
		if name == OmitEmpty {
			continue
		}
		// required with allow_zero only demands a value, as present does.
		if name == "required" && flags.allowZero {
			name = "present"
		}
		// A missing value (nil, or a nil pointer) is checked only by the
		// presence rules.
		if val == nil && name != "required" && name != "present" {
			continue
		}
		validatorFn := NewContextValidatorFn(valType, valKind, name, def.Args, custom)
		if err := validatorFn(val); err != nil {
			return err
		}
	}

	return nil
}

// ValidateStruct validates a struct's fields based on 'validate' tags.
// Unexported fields are skipped. Fields promoted from embedded structs are
// checked like the struct's own; when an embedded pointer is nil, its fields
// have no value, so only their required and present rules can fail.
func ValidateStruct(s any) error {
	v := reflect.ValueOf(s)
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}

	if v.Kind() != reflect.Struct {
		return errors.New("ValidateStruct: value must be a struct or pointer to struct")
	}

	var errs []string

	for _, field := range reflect.VisibleFields(v.Type()) {
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("validate")
		if tag == "" {
			continue
		}

		var fieldVal any
		if fv, err := v.FieldByIndexErr(field.Index); err == nil {
			fieldVal = fv.Interface()
		}
		if err := Validate(fieldVal, tag); err != nil {
			errs = append(errs, fmt.Sprintf("field '%s': %v", field.Name, err))
		}
	}

	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}

	return nil
}

type ruleDefinition struct {
	Name string
	Args []any
}

func parseRules(ruleStr string) []ruleDefinition {
	var definitions []ruleDefinition

	// Split by comma ","
	// Note: simplistic splitting, doesn't handle escaped commas if that's a requirement (usually not for simple tags)
	parts := strings.Split(ruleStr, ",")

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		def := ruleDefinition{}

		// Check for arguments (key=value or key=val1 val2)
		if idx := strings.Index(part, "="); idx != -1 {
			def.Name = strings.TrimSpace(part[:idx])
			argsStr := part[idx+1:]

			// Handle multiple args separated by space?
			// go-playground/validator treats spaces in param as separator for 'oneof',
			// but for 'min=10' it's just one arg.
			// Let's split by space to support 'oneof=red green'
			// But careful with things that shouldn't be split?
			// Most simple rules use single arg.
			// 'oneof' is the main one using spaces.
			argParts := strings.Fields(argsStr)
			for _, arg := range argParts {
				def.Args = append(def.Args, arg)
			}
		} else {
			def.Name = part
		}

		definitions = append(definitions, def)
	}

	return definitions
}
