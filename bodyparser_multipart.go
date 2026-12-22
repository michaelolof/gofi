package gofi

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"reflect"
	"strings"
	"time"

	"github.com/michaelolof/gofi/utils"
)

type MultipartBodyParser struct {
	MaxRequestSize int64
}

// multipart file-field classification helpers
var fileHeaderPtrType = reflect.TypeOf(&multipart.FileHeader{})

func isSingleFileField(fieldVal reflect.Value) bool {
	return fieldVal.IsValid() && fieldVal.Type() == fileHeaderPtrType
}

// isMultiFileField reports whether fieldVal is a []*multipart.FileHeader. A
// fixed-size array can't take however many files are sent, so it is not one.
func isMultiFileField(fieldVal reflect.Value) bool {
	return fieldVal.IsValid() && fieldVal.Kind() == reflect.Slice && fieldVal.Type().Elem() == fileHeaderPtrType
}

func (m *MultipartBodyParser) Match(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return mediaType == "multipart/form-data"
}

func (m *MultipartBodyParser) ValidateAndDecodeRequest(r io.ReadCloser, opts RequestOptions) error {
	req := opts.Context.Request()
	if req == nil {
		return errors.New("http request not found in context")
	}

	bsMax := m.MaxRequestSize
	if bsMax == 0 {
		bsMax = requestBodyLimit(opts.Context, 32<<20)
	}
	if bsMax < 0 {
		return fmt.Errorf("gofi: negative multipart MaxRequestSize %d", bsMax)
	}

	// Get multipart form from fasthttp via the adapter. The transport has
	// already buffered the body, so enforce the parser limit before parsing,
	// on the larger of the declared and the buffered size.
	fctx := req.Context()
	size := max(int64(fctx.Request.Header.ContentLength()), int64(len(fctx.Request.Body())))
	if size > bsMax {
		return newBodyTooLargeError()
	}
	form, err := fctx.MultipartForm()
	if err != nil {
		return newErrReport(RequestErr, schemaBody, "", "parser", err)
	}
	parts := 0
	for _, vals := range form.Value {
		parts += len(vals)
	}
	for _, files := range form.File {
		parts += len(files)
	}
	if parts > requestLimits(opts.Context).MaxMultipartParts {
		return newLimitError("multipart part count")
	}

	if opts.SchemaRules == nil {
		return nil
	}

	if opts.SchemaRules.kind != reflect.Struct {
		return newErrReport(RequestErr, schemaBody, "", "typeMismatch", errors.New("multipart body must be a struct"))
	}

	if bodyStruct := formBodyTarget(opts); bodyStruct.IsValid() {
		for key, rule := range opts.SchemaRules.properties {
			// Check form values first
			vals, ok := form.Value[key]
			// If not in values, check files
			files, fileOk := form.File[key]

			if err := rejectFormSpec(form.Value, key, key, rule); err != nil {
				return err
			}

			// Check for nested fields
			hasNested := false
			if rule.kind == reflect.Slice || rule.kind == reflect.Array || rule.kind == reflect.Struct {
				prefix := key + "."
				hasNested = formHasPrefix(form.Value, prefix)
				// Nested binding only reads text, so a file here would be dropped.
				for k := range form.File {
					if strings.HasPrefix(k, prefix) {
						return newErrReport(RequestErr, schemaBody, k, "typeMismatch", errors.New("a nested field doesn't accept a file; declare a top-level *multipart.FileHeader"))
					}
				}
			}

			if !ok && !fileOk && !hasNested {
				if rule.required || rule.present {
					return newErrReport(RequestErr, schemaBody, key, "required", errors.New("field is required"))
				}
				continue
			}

			// Resolve the struct field early so we can classify it before
			// the presence check.
			fieldVal, err := formBindField(bodyStruct, rule, key)
			if err != nil {
				return err
			}
			if !fieldVal.IsValid() {
				continue
			}

			// Classify the field: file vs text vs nested.
			isSingleFile := isSingleFileField(fieldVal)
			isMultiFile := isMultiFileField(fieldVal)
			filePresent := fileOk && len(files) > 0

			// A file is never read as a text value, and a text value sent
			// beside it must not be bound without the file being refused.
			if filePresent && !isSingleFile && !isMultiFile {
				return newErrReport(RequestErr, schemaBody, key, "typeMismatch", errors.New("this field doesn't accept a file; declare it as *multipart.FileHeader"))
			}

			// Category-aware presence check (§6.2).
			// File fields require an actual uploaded file; text fields
			// must not satisfy required file validation.
			if isSingleFile || isMultiFile {
				if !filePresent {
					if rule.required || rule.present {
						return newErrReport(RequestErr, schemaBody, key, "required", errors.New("field is required"))
					}
					continue
				}
			}

			// A file field has at least one file here. Its rules (min, max, custom
			// rules) check the files before they are bound.
			if isMultiFile {
				slice := reflect.MakeSlice(fieldVal.Type(), len(files), len(files))
				for i, file := range files {
					slice.Index(i).Set(reflect.ValueOf(file))
				}
				if err := runValidation(slice.Interface(), RequestErr, schemaBody, key, rule.rules); err != nil {
					return err
				}
				if err := m.bindValue(fieldVal, slice.Interface()); err != nil {
					return newErrReport(RequestErr, schemaBody, key, "typeMismatch", err)
				}
				continue
			}
			if isSingleFile {
				if err := runValidation(files[0], RequestErr, schemaBody, key, rule.rules); err != nil {
					return err
				}
				if err := m.bindValue(fieldVal, files[0]); err != nil {
					return newErrReport(RequestErr, schemaBody, key, "typeMismatch", err)
				}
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

			// A spec field is one value, whatever its kind; it is bound as a scalar below.
			if (rule.kind == reflect.Slice || rule.kind == reflect.Array) && rule.spec == nil {
				elemRule := rule.item
				if elemRule == nil {
					elemRule = &RuleDef{kind: fieldVal.Type().Elem().Kind()}
				}

				if elemRule.kind == reflect.Struct && elemRule.format != utils.TimeObjectFormat && elemRule.spec == nil {
					// Files under key.* were refused above, so the text values
					// hold every item.
					if err := bindFormStructList(form.Value, fieldVal, key, key, rule, func(fields []formField, item reflect.Value, name string) error {
						return m.bindStruct(formSubForm(fields), item, elemRule, name)
					}); err != nil {
						return err
					}
					continue
				}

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

					if err := m.bindValue(slice.Index(i), val); err != nil {
						return newErrReport(RequestErr, schemaBody, fmt.Sprintf("%s.%d", key, i), "typeMismatch", err)
					}
				}
				if err := runValidation(slice.Interface(), RequestErr, schemaBody, key, rule.rules); err != nil {
					return err
				}
				if err := m.bindValue(fieldVal, slice.Interface()); err != nil {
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

						if err := m.bindValue(fieldVal, val); err != nil {
							return newErrReport(RequestErr, schemaBody, key, "typeMismatch", err)
						}
					} else if rule.required || rule.present {
						return newErrReport(RequestErr, schemaBody, key, "required", errors.New("field is required"))
					}
					continue
				}

				subForm := make(map[string][]string)
				prefix := key + "."
				for k, v := range form.Value {
					if strings.HasPrefix(k, prefix) {
						subForm[strings.TrimPrefix(k, prefix)] = v
					}
				}
				if err := m.bindStruct(subForm, fieldVal, rule, key); err != nil {
					return err
				}
			} else {
				if len(vals) > 0 {
					val, err := parseVal(vals[0], rule)
					if err != nil {
						return newErrReport(RequestErr, schemaBody, key, "typeCast", err)
					}

					if err := runValidation(val, RequestErr, schemaBody, key, rule.rules); err != nil {
						return err
					}

					if err := m.bindValue(fieldVal, val); err != nil {
						return newErrReport(RequestErr, schemaBody, key, "typeMismatch", err)
					}
				}
			}
		}
	}

	return nil
}

func (m *MultipartBodyParser) bindValue(field reflect.Value, val any) error {
	if val == nil {
		return nil
	}

	return setParamField(field, val)
}

// bindStruct binds the nested fields under path. Errors and validation mirror
// the top level, reported against the full dotted field name.
func (m *MultipartBodyParser) bindStruct(form map[string][]string, dest reflect.Value, rules *RuleDef, path string) error {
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
			if err := m.bindValue(field, val); err != nil {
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
				if err := bindFormStructList(form, fieldVal, key, name, rule, func(fields []formField, item reflect.Value, name string) error {
					return m.bindStruct(formSubForm(fields), item, elemRule, name)
				}); err != nil {
					return err
				}
			} else {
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
				if err := m.bindValue(fieldVal, slice.Interface()); err != nil {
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

			prefix := key + "."
			subForm := make(map[string][]string)
			for k, v := range form {
				if strings.HasPrefix(k, prefix) {
					subForm[strings.TrimPrefix(k, prefix)] = v
				}
			}
			if err := m.bindStruct(subForm, fieldVal, rule, name); err != nil {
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

func (m *MultipartBodyParser) ValidateAndEncodeResponse(s any, opts ResponseOptions) ([]byte, error) {
	return nil, errors.New("multipart body parser does not support response encoding")
}
