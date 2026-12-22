package gofi

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/michaelolof/gofi/utils"
)

type FormBodyParser struct {
	MaxRequestSize int64
}

func (f *FormBodyParser) Match(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return mediaType == "application/x-www-form-urlencoded"
}

func (f *FormBodyParser) ValidateAndDecodeRequest(r io.ReadCloser, opts RequestOptions) error {
	bsMax := f.MaxRequestSize
	if bsMax == 0 {
		bsMax = requestBodyLimit(opts.Context, 10<<20)
	}

	// Read body and parse form values manually, rejecting bodies over the limit
	bodyBytes, err := ReadBodyLimited(r, bsMax)
	var tooLarge *HTTPError
	if errors.As(err, &tooLarge) {
		return err
	} else if err != nil {
		return newErrReport(RequestErr, schemaBody, "", "parser", err)
	}

	formValues, err := url.ParseQuery(string(bodyBytes))
	if err != nil {
		return newErrReport(RequestErr, schemaBody, "", "parser", err)
	}
	count := 0
	for _, vals := range formValues {
		count += len(vals)
	}
	if count > requestLimits(opts.Context).MaxFormValues {
		return newLimitError("form value count")
	}

	if opts.SchemaRules == nil {
		return nil
	}

	if opts.SchemaRules.kind != reflect.Struct {
		return newErrReport(RequestErr, schemaBody, "", "typeMismatch", errors.New("form body must be a struct"))
	}

	if bodyStruct := formBodyTarget(opts); bodyStruct.IsValid() {
		for key, rule := range opts.SchemaRules.properties {
			vals, ok := formValues[key]

			if err := rejectFormSpec(formValues, key, key, rule); err != nil {
				return err
			}

			// Check if we have nested fields or the exact key
			hasNested := (rule.kind == reflect.Slice || rule.kind == reflect.Array || rule.kind == reflect.Struct) && formHasPrefix(formValues, key+".")

			if !ok && !hasNested {
				if rule.required || rule.present {
					return newErrReport(RequestErr, schemaBody, key, "required", errors.New("field is required"))
				}
				continue
			}

			fieldVal, err := formBindField(bodyStruct, rule, key)
			if err != nil {
				return err
			}
			if !fieldVal.IsValid() {
				continue
			}

			// Helper to parse string to value, respecting custom specs
			parseVal := func(v string, r *RuleDef) (any, error) {
				if r.format == utils.TimeObjectFormat {
					return time.Parse(r.pattern, v)
				}
				if r.spec != nil {
					return r.decodeSpecText(v)
				}
				return utils.PrimitiveFromStr(r.kind, v)
			}

			// A spec field is one value, whatever its kind; it is bound as a scalar below.
			if (rule.kind == reflect.Slice || rule.kind == reflect.Array) && rule.spec == nil {
				elemRule := rule.item
				if elemRule == nil {
					elemRule = &RuleDef{kind: fieldVal.Type().Elem().Kind()}
				}

				if elemRule.kind == reflect.Struct && elemRule.format != utils.TimeObjectFormat && elemRule.spec == nil {
					// Struct array (Deep binding)
					if err := bindFormStructList(formValues, fieldVal, key, key, rule, func(fields []formField, item reflect.Value, name string) error {
						return f.bindStruct(formSubForm(fields), item, elemRule, name)
					}); err != nil {
						return err
					}
					continue
				}

				// Primitive slice
				sliceType := fieldVal.Type()
				if sliceType.Kind() == reflect.Pointer {
					sliceType = sliceType.Elem()
				}
				if handled, err := bindFormBytes(fieldVal, sliceType, vals, rule, key); handled {
					if err != nil {
						return err
					}
					continue
				}
				slice := reflect.MakeSlice(sliceType, len(vals), len(vals))
				for i, v := range vals {
					val, err := parseVal(v, elemRule)
					if err != nil {
						return newErrReport(RequestErr, schemaBody, fmt.Sprintf("%s.%d", key, i), "typeCast", err)
					}

					if err := runValidation(val, RequestErr, schemaBody, fmt.Sprintf("%s.%d", key, i), elemRule.rules); err != nil {
						return err
					}

					if err := f.bindValue(slice.Index(i), val); err != nil {
						return newErrReport(RequestErr, schemaBody, fmt.Sprintf("%s.%d", key, i), "typeMismatch", err)
					}
				}
				if err := runValidation(slice.Interface(), RequestErr, schemaBody, key, rule.rules); err != nil {
					return err
				}
				if err := f.bindValue(fieldVal, slice.Interface()); err != nil {
					return newErrReport(RequestErr, schemaBody, key, "typeMismatch", err)
				}

			} else if rule.kind == reflect.Struct || rule.spec != nil {
				// A spec value and a time are read as one text value.
				if rule.spec != nil || rule.format == utils.TimeObjectFormat {
					if len(vals) > 0 {
						val, err := parseVal(vals[0], rule)
						if err != nil {
							return newErrReport(RequestErr, schemaBody, key, "typeCast", err)
						}

						if err := runSpecValidation(val, RequestErr, schemaBody, key, rule.rules); err != nil {
							return err
						}

						if err := f.bindValue(fieldVal, val); err != nil {
							return newErrReport(RequestErr, schemaBody, key, "typeMismatch", err)
						}
					} else if rule.required || rule.present {
						return newErrReport(RequestErr, schemaBody, key, "required", errors.New("field is required"))
					}
					continue
				}

				// Nested struct
				subForm := make(map[string][]string)
				prefix := key + "."
				for k, v := range formValues {
					if strings.HasPrefix(k, prefix) {
						subForm[strings.TrimPrefix(k, prefix)] = v
					}
				}
				if err := f.bindStruct(subForm, fieldVal, rule, key); err != nil {
					return err
				}
			} else {
				// Primitive field
				if len(vals) > 0 {
					val, err := parseVal(vals[0], rule)
					if err != nil {
						return newErrReport(RequestErr, schemaBody, key, "typeCast", err)
					}

					if err := runValidation(val, RequestErr, schemaBody, key, rule.rules); err != nil {
						return err
					}

					if err := f.bindValue(fieldVal, val); err != nil {
						return newErrReport(RequestErr, schemaBody, key, "typeMismatch", err)
					}
				}
			}
		}
	}

	return nil
}

func (f *FormBodyParser) bindValue(field reflect.Value, val any) error {
	if val == nil {
		return nil
	}

	return setParamField(field, val)
}

// bindStruct binds the nested fields under path. Errors and validation mirror
// the top level, reported against the full dotted field name.
func (f *FormBodyParser) bindStruct(form map[string][]string, dest reflect.Value, rules *RuleDef, path string) error {
	dest, err := formStructTarget(dest, path)
	if err != nil {
		return err
	}
	for key, rule := range rules.properties {
		name := path + "." + key
		vals, ok := form[key]
		if err := rejectFormSpec(form, key, name, rule); err != nil {
			return err
		}
		// A missing field is checked for presence exactly as at the top level;
		// lists and structs are missing only when no key.* field was sent.
		if !ok && !((rule.kind == reflect.Slice || rule.kind == reflect.Array || rule.kind == reflect.Struct) && formHasPrefix(form, key+".")) {
			if rule.required || rule.present {
				return newErrReport(RequestErr, schemaBody, name, "required", errors.New("field is required"))
			}
			continue
		}

		fieldVal, err := formBindField(dest, rule, name)
		if err != nil {
			return err
		}
		if !fieldVal.IsValid() {
			continue
		}

		parseVal := func(v string, r *RuleDef) (any, error) {
			if r.format == utils.TimeObjectFormat {
				return time.Parse(r.pattern, v)
			}
			if r.spec != nil {
				return r.decodeSpecText(v)
			}
			return utils.PrimitiveFromStr(r.kind, v)
		}

		// bindScalar parses, validates and binds one value.
		bindScalar := func(field reflect.Value, v string, r *RuleDef, name string) error {
			val, err := parseVal(v, r)
			if err != nil {
				return newErrReport(RequestErr, schemaBody, name, "typeCast", err)
			}
			validate := runValidation
			if r.spec != nil {
				validate = runSpecValidation
			}
			if err := validate(val, RequestErr, schemaBody, name, r.rules); err != nil {
				return err
			}
			if err := f.bindValue(field, val); err != nil {
				return newErrReport(RequestErr, schemaBody, name, "typeMismatch", err)
			}
			return nil
		}

		// A spec field is one value, whatever its kind; it is bound as a scalar below.
		if (rule.kind == reflect.Slice || rule.kind == reflect.Array) && rule.spec == nil {
			elemRule := rule.item
			if elemRule == nil {
				elemRule = &RuleDef{kind: fieldVal.Type().Elem().Kind()}
			}
			if elemRule.kind == reflect.Struct && elemRule.format != utils.TimeObjectFormat && elemRule.spec == nil {
				// Nested struct array
				if err := bindFormStructList(form, fieldVal, key, name, rule, func(fields []formField, item reflect.Value, name string) error {
					return f.bindStruct(formSubForm(fields), item, elemRule, name)
				}); err != nil {
					return err
				}
			} else {
				// Primitive slice
				sliceType := fieldVal.Type()
				if sliceType.Kind() == reflect.Pointer {
					sliceType = sliceType.Elem()
				}
				if handled, err := bindFormBytes(fieldVal, sliceType, vals, rule, name); handled {
					if err != nil {
						return err
					}
					continue
				}
				slice := reflect.MakeSlice(sliceType, len(vals), len(vals))
				for i, v := range vals {
					if err := bindScalar(slice.Index(i), v, elemRule, fmt.Sprintf("%s.%d", name, i)); err != nil {
						return err
					}
				}
				if err := runValidation(slice.Interface(), RequestErr, schemaBody, name, rule.rules); err != nil {
					return err
				}
				if err := f.bindValue(fieldVal, slice.Interface()); err != nil {
					return newErrReport(RequestErr, schemaBody, name, "typeMismatch", err)
				}
			}
		} else if rule.kind == reflect.Struct || rule.spec != nil {
			// A spec value and a time are read as one text value.
			if rule.spec != nil || rule.format == utils.TimeObjectFormat {
				if len(vals) > 0 {
					if err := bindScalar(fieldVal, vals[0], rule, name); err != nil {
						return err
					}
				} else if rule.required || rule.present {
					return newErrReport(RequestErr, schemaBody, name, "required", errors.New("field is required"))
				}
				continue
			}

			// Nested struct
			prefix := key + "."
			subForm := make(map[string][]string)
			for k, v := range form {
				if strings.HasPrefix(k, prefix) {
					subForm[strings.TrimPrefix(k, prefix)] = v
				}
			}
			if err := f.bindStruct(subForm, fieldVal, rule, name); err != nil {
				return err
			}
		} else {
			if len(vals) > 0 {
				if err := bindScalar(fieldVal, vals[0], rule, name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (f *FormBodyParser) ValidateAndEncodeResponse(s any, opts ResponseOptions) ([]byte, error) {
	return nil, errors.New("form body parser does not support response encoding")
}

// formBodyTarget returns the body struct that form and multipart values bind
// into. gofi.Validate binds nothing, so it gets a scratch value that is
// discarded: the same code then runs every rule, as it does for
// ValidateAndBind. An invalid value means there is nothing to bind into.
func formBodyTarget(opts RequestOptions) reflect.Value {
	if opts.ShouldBind && opts.Body != nil {
		parent := *opts.Body
		if parent.Kind() == reflect.Pointer {
			parent = parent.Elem()
		}
		if parent.Kind() != reflect.Struct {
			return reflect.Value{}
		}
		body, err := formStructTarget(parent.FieldByName(string(schemaBody)), string(schemaBody))
		if err != nil {
			return reflect.Value{}
		}
		return body
	}
	t := opts.SchemaRules.typ
	if t == nil {
		return reflect.Value{}
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return reflect.New(t).Elem()
}

// formStructTarget returns the struct that dest holds. A nil struct pointer is
// allocated first, as a JSON body does: callers reach here only when there are
// values to bind into it.
func formStructTarget(dest reflect.Value, path string) (reflect.Value, error) {
	if dest.Kind() != reflect.Pointer {
		return dest, nil
	}
	if dest.IsNil() {
		if !dest.CanSet() {
			return reflect.Value{}, newErrReport(RequestErr, schemaBody, path, "binding", errors.New("cannot allocate a nil struct pointer"))
		}
		dest.Set(reflect.New(dest.Type().Elem()))
	}
	return dest.Elem(), nil
}

// formHasPrefix reports whether any key in form starts with prefix.
func formHasPrefix(form map[string][]string, prefix string) bool {
	for k := range form {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// rejectFormSpec fails a value sent for a spec, or a list of specs, whose JSON form
// isn't text. A form can't send an object or a list as one value.
func rejectFormSpec(form map[string][]string, key, name string, rule *RuleDef) error {
	value := rule.specRule()
	if value == nil || value.spec.wire.readsText() {
		return nil
	}
	if _, ok := form[key]; !ok && !formHasPrefix(form, key+".") {
		return nil
	}
	return newErrReport(RequestErr, schemaBody, name, "typeMismatch", errSpecNotText)
}

// formField is one value of a list item, named without the item prefix.
type formField struct {
	name string
	vals []string
}

// formSubForm returns an item's fields as a form. Build it right before
// binding the item: a map that does not escape stays on the stack.
func formSubForm(fields []formField) map[string][]string {
	sub := make(map[string][]string)
	for _, f := range fields {
		sub[f.name] = f.vals
	}
	return sub
}

// formListItems splits the keys key.0.*, key.1.*, … of form into the fields
// of each item, with the item prefix removed, in a single pass. An index is a
// plain decimal number ("01" and "+1" are not indexes), and the list ends at
// the first missing index. perItem is the expected number of fields in an item.
func formListItems(form map[string][]string, key string, perItem int) [][]formField {
	prefix := key + "."
	var items [][]formField
	for k, v := range form {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		idx, field, ok := strings.Cut(rest, ".")
		if !ok {
			continue
		}
		i, err := strconv.Atoi(idx)
		// Reaching index i without a gap takes more than i keys, so a larger
		// index is never part of the list and can't grow the slice.
		if err != nil || i < 0 || i >= len(form) || strconv.Itoa(i) != idx {
			continue
		}
		if i >= len(items) {
			items = append(items, make([][]formField, i+1-len(items))...)
		}
		if items[i] == nil {
			items[i] = make([]formField, 0, perItem)
		}
		items[i] = append(items[i], formField{name: field, vals: v})
	}
	for i, fields := range items {
		if fields == nil {
			return items[:i]
		}
	}
	return items
}

// bindFormStructList binds the struct list under key into field, reporting
// errors against name, then runs the list's own rules (min, max, …) as a JSON
// body does. bindItem binds one item's fields into its element.
func bindFormStructList(form map[string][]string, field reflect.Value, key, name string, rule *RuleDef, bindItem func(fields []formField, item reflect.Value, name string) error) error {
	listType := field.Type()
	if listType.Kind() == reflect.Pointer {
		listType = listType.Elem()
	}
	if listType.Kind() == reflect.Array {
		return newErrReport(RequestErr, schemaBody, name, "typeMismatch", fmt.Errorf("a form value can't fill %s", listType))
	}
	perItem := 1
	if rule.item != nil && len(rule.item.properties) > 0 {
		perItem = len(rule.item.properties)
	}
	items := formListItems(form, key, perItem)
	if len(items) == 0 && rule.required && !rule.present {
		return newErrReport(RequestErr, schemaBody, name, "required", errors.New("value must not be empty"))
	}
	list := reflect.MakeSlice(listType, len(items), len(items))
	for i, fields := range items {
		if err := bindItem(fields, list.Index(i), fmt.Sprintf("%s.%d", name, i)); err != nil {
			return err
		}
	}
	if err := runValidation(list.Interface(), RequestErr, schemaBody, name, rule.rules); err != nil {
		return err
	}
	if err := setParamField(field, list.Interface()); err != nil {
		return newErrReport(RequestErr, schemaBody, name, "typeMismatch", err)
	}
	return nil
}

// formBindField returns the field a form value binds to. A field promoted through
// an embedded pointer allocates it, as a JSON body does, so call this only when
// there is a value to bind.
func formBindField(parent reflect.Value, rule *RuleDef, key string) (reflect.Value, error) {
	index := rule.accessor.index
	if len(index) <= 1 {
		return parent.FieldByName(rule.fieldName), nil
	}
	if !requestFieldParentsReady(parent, index) {
		return reflect.Value{}, newErrReport(RequestErr, schemaBody, key, "binding", fmt.Errorf("field index %v traverses a nil or invalid parent", index))
	}
	return requestCompiledField(parent, index), nil
}

// bindFormBytes handles []byte and [N]byte fields in form and multipart bodies:
// their text is base64, as it is in JSON. Any other fixed-size array can't be
// bound from a form. It reports whether it handled the field.
func bindFormBytes(field reflect.Value, t reflect.Type, vals []string, rule *RuleDef, key string) (bool, error) {
	isBytes := t.Elem().Kind() == reflect.Uint8 && (rule.item == nil || rule.item.spec == nil)
	if t.Kind() != reflect.Array && !isBytes {
		return false, nil
	}
	if len(vals) == 0 {
		if rule.required || rule.present {
			return true, newErrReport(RequestErr, schemaBody, key, "required", errors.New("field is required"))
		}
		return true, nil
	}
	if !isBytes {
		return true, newErrReport(RequestErr, schemaBody, key, "typeMismatch", fmt.Errorf("a form value can't fill %s", t))
	}
	if len(vals) != 1 {
		return true, newErrReport(RequestErr, schemaBody, key, "typeMismatch", errors.New("expected one value"))
	}
	decoded, err := base64.StdEncoding.DecodeString(vals[0])
	if err == nil {
		err = checkByteArrayLen(t, decoded)
	}
	if err != nil {
		return true, newErrReport(RequestErr, schemaBody, key, "typeCast", err)
	}
	if err := runValidation(decoded, RequestErr, schemaBody, key, rule.rules); err != nil {
		return true, err
	}
	bindDecodedBytes(field, decoded)
	return true, nil
}
