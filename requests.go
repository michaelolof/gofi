package gofi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/michaelolof/gofi/cont"
	"github.com/michaelolof/gofi/utils"
)

// RequestSchema defines supported request segments for selective validation/binding.
type RequestSchema string

const (
	Header RequestSchema = "request.header"
	Path   RequestSchema = "request.path"
	Query  RequestSchema = "request.query"
	Cookie RequestSchema = "request.cookie"
	Body   RequestSchema = "request.body"
)

type requestPartMask uint8

const (
	partHeader requestPartMask = 1 << iota
	partPath
	partQuery
	partCookie
	partBody
)

const partAll = partHeader | partPath | partQuery | partCookie | partBody

func buildRequestPartMask(selectors []RequestSchema) (requestPartMask, error) {
	if len(selectors) == 0 {
		return partAll, nil
	}

	var mask requestPartMask
	for _, selector := range selectors {
		switch selector {
		case Header:
			mask |= partHeader
		case Path:
			mask |= partPath
		case Query:
			mask |= partQuery
		case Cookie:
			mask |= partCookie
		case Body:
			mask |= partBody
		default:
			return 0, newErrReport(RequestErr, schemaReq, string(selector), "invalid_selector", errors.New("unsupported request schema selector"))
		}
	}

	return mask, nil
}

func Validate(c Context, s ...RequestSchema) error {
	ctx, ok := c.(*context)
	if !ok {
		return errors.New("unknown context object passed")
	}

	mask, err := buildRequestPartMask(s)
	if err != nil {
		return err
	}

	useCache := mask == partAll

	if useCache && ctx.bindedCacheResult.bound {
		if ctx.bindedCacheResult.err != nil {
			return ctx.bindedCacheResult.err
		} else {
			return nil
		}
	}

	_, err = validateAndOrBindRequest[any](ctx, false, mask)
	if err != nil {
		if useCache {
			ctx.bindedCacheResult = bindedResult{bound: true, err: err}
		}
		return err
	}

	if useCache {
		ctx.bindedCacheResult = bindedResult{bound: true}
	}

	return nil
}

func ValidateAndBind[T any](c Context, s ...RequestSchema) (*T, error) {
	ctx, ok := c.(*context)
	if !ok {
		return nil, errors.New("unknown context object passed")
	}

	mask, err := buildRequestPartMask(s)
	if err != nil {
		return nil, err
	}

	useCache := mask == partAll

	if useCache && ctx.bindedCacheResult.bound {
		if ctx.bindedCacheResult.err != nil {
			return nil, ctx.bindedCacheResult.err
		} else if v, ok := ctx.bindedCacheResult.val.(*T); ok {
			return v, nil
		}
	}

	schema, err := validateAndOrBindRequest[T](ctx, true, mask)
	if err != nil {
		if useCache {
			ctx.bindedCacheResult = bindedResult{bound: true, err: err}
		}
		return nil, err
	}

	if useCache {
		ctx.bindedCacheResult = bindedResult{bound: true, val: schema}
	}
	return schema, nil
}

func validateAndOrBindRequest[T any](c *context, shouldBind bool, mask requestPartMask) (*T, error) {
	var schemaPtr *T

	if c.rules() == nil {
		return nil, newErrReport(RequestErr, schemaReq, "", "required", errors.New("schema not properly registered to route handler"))
	}

	if shouldBind {
		// Each bound result is a fresh allocation owned by the caller. Results
		// are not recycled: a handler may hand the pointer to a goroutine,
		// queue or cache that outlives the request.
		schemaPtr = new(T)
	}

	if len(c.rules().req) == 0 {
		return schemaPtr, nil
	}

	var reqStruct reflect.Value
	if shouldBind {
		reqStruct = reflect.ValueOf(schemaPtr).Elem().FieldByName(string(schemaReq))
	}

	// Shared error buffer — nil-initialized, only allocates on first error
	var errs []error

	// Handle Headers
	if mask&partHeader != 0 {
		if pdef := c.rules().getReqRules(schemaHeaders); pdef != nil && len(pdef.properties) > 0 {
			for _, def := range pdef.properties {
				hv := c.headerGet(def.field)
				if err := doValidateStrAndBind(c, schemaHeaders, hv, def, shouldBind, reqStruct); err != nil {
					if _, ok := err.(*paramBindError); ok {
						return nil, err
					}
					errs = append(errs, err)
				}
			}
			if len(errs) > 0 {
				return nil, errors.Join(errs...)
			}
		}
	}

	// Handle queries
	if mask&partQuery != 0 {
		if pdef := c.rules().getReqRules(schemaQuery); pdef != nil && len(pdef.properties) > 0 {
			for _, def := range pdef.properties {
				qv := c.queryGet(def.field)
				if err := doValidateStrAndBind(c, schemaQuery, qv, def, shouldBind, reqStruct); err != nil {
					if _, ok := err.(*paramBindError); ok {
						return nil, err
					}
					errs = append(errs, err)
				}
			}
			if len(errs) > 0 {
				return nil, errors.Join(errs...)
			}
		}
	}

	// Handle Paths
	if mask&partPath != 0 {
		if pdef := c.rules().getReqRules(schemaPath); pdef != nil && len(pdef.properties) > 0 {
			for _, def := range pdef.properties {
				pv := c.params.Get(def.field)
				if shouldBind {
					// Path parameters are views into the request buffer; the
					// bound result must own its bytes.
					pv = strings.Clone(pv)
				}
				if err := doValidateStrAndBind(c, schemaPath, pv, def, shouldBind, reqStruct); err != nil {
					if _, ok := err.(*paramBindError); ok {
						return nil, err
					}
					errs = append(errs, err)
				}
			}
			if len(errs) > 0 {
				return nil, errors.Join(errs...)
			}
		}
	}

	// Handle Cookies
	if mask&partCookie != 0 {
		if pdef := c.rules().getReqRules(schemaCookies); pdef != nil && len(pdef.properties) > 0 {
			for _, def := range pdef.properties {
				cv, err := c.cookieGet(def.field)
				if def.required && err == http.ErrNoCookie {
					errs = append(errs, newErrReport(RequestErr, schemaCookies, def.field, "required", err))
					continue
				} else if !def.required && cv == nil {
					if def.defStr == "" {
						continue
					}
					cv = &http.Cookie{Name: def.field, Value: def.defStr}
				} else if err != nil {
					errs = append(errs, err)
					continue
				}

				switch def.format {
				case utils.CookieObjectFormat:
					err := runValidation(cv.Value, RequestErr, schemaCookies, def.field, def.rules)
					if err != nil {
						errs = append(errs, err)
						continue
					}

					if shouldBind {
						sf := reqStruct.FieldByName(string(schemaCookies)).FieldByName(def.fieldName)
						if sf.Kind() == reflect.Pointer {
							sf.Set(reflect.ValueOf(cv).Convert(sf.Type()))
						} else if cv != nil {
							sf.Set(reflect.ValueOf(*cv).Convert(sf.Type()))
						}
					}

				default:
					cvs, err := utils.PrimitiveFromStr(def.kind, cv.Value)
					if err != nil {
						errs = append(errs, newErrReport(RequestErr, schemaCookies, def.field, "typeCast", err))
						continue
					}

					if utils.NotPrimitive(cvs) {
						errs = append(errs, newErrReport(RequestErr, schemaCookies, def.field, "invalid_type", errors.New("only primitives and http.Cookie types are supported")))
						continue
					}

					err = runValidation(cvs, RequestErr, schemaCookies, def.field, def.rules)
					if err != nil {
						errs = append(errs, err)
						continue
					}

					if shouldBind {
						sf := reqStruct.FieldByName(string(schemaCookies)).FieldByName(def.fieldName)
						if err := setParamField(sf, cvs); err != nil {
							errs = append(errs, newErrReport(RequestErr, schemaCookies, def.field, "typeMismatch", err))
						}
					}
				}
			}
			if len(errs) > 0 {
				return nil, errors.Join(errs...)
			}
		}
	}

	if mask&partBody == 0 {
		if shouldBind {
			bindRequestBodyWithoutValidation(c, schemaPtr, reqStruct)
		}
		return schemaPtr, nil
	}

	// Handle Body
	pdef := c.rules().getReqRules(schemaBody)
	if pdef == nil || pdef.kind == reflect.Invalid {
		return schemaPtr, nil
	}

	bodyBytes := c.Body()
	if len(bodyBytes) == 0 {
		return schemaPtr, decodeEmptyBody(c, pdef, shouldBind, schemaPtr, &reqStruct)
	}

	// Create an io.ReadCloser from the body bytes
	body := io.NopCloser(bytes.NewReader(bodyBytes))

	contentType := requestContentType(c)
	// Request bodies are never decompressed, so an encoded body cannot be
	// validated; refuse it rather than parse compressed bytes.
	if encodedBody(c) {
		return schemaPtr, NewHTTPError(http.StatusUnsupportedMediaType, "request body content encoding is not supported")
	}
	sz, err := c.serverOpts.getSerializer(contentType)
	if err != nil {
		return schemaPtr, NewHTTPError(http.StatusUnsupportedMediaType, http.StatusText(http.StatusUnsupportedMediaType))
	}

	err = sz.ValidateAndDecodeRequest(body, RequestOptions{
		ShouldBind:  shouldBind,
		Context:     &parserContext{c: c},
		SchemaPtr:   schemaPtr,
		Body:        &reqStruct,
		SchemaRules: pdef,
	})
	if err != nil {
		return schemaPtr, err
	}

	return schemaPtr, nil

}

func bindRequestBodyWithoutValidation[T any](c *context, schemaPtr *T, reqStruct reflect.Value) {
	pdef := c.rules().getReqRules(schemaBody)
	if pdef == nil || pdef.kind == reflect.Invalid {
		return
	}

	bodyBytes := c.Body()
	if len(bodyBytes) == 0 {
		// Only defaults are bound from an empty body.
		if pdef.fillsEmptyBody {
			_ = decodeEmptyBody(c, stripValidationRules(pdef), true, schemaPtr, &reqStruct)
		}
		return
	}

	// An encoded body is refused when it is validated, so it is not bound
	// here either.
	if encodedBody(c) {
		return
	}
	body := io.NopCloser(bytes.NewReader(bodyBytes))
	sz, err := c.serverOpts.getSerializer(requestContentType(c))
	if err != nil {
		return
	}

	_ = sz.ValidateAndDecodeRequest(body, RequestOptions{
		ShouldBind:  true,
		Context:     &parserContext{c: c},
		SchemaPtr:   schemaPtr,
		Body:        &reqStruct,
		SchemaRules: stripValidationRules(pdef),
	})
}

// decodeEmptyBody checks a request with no body as a body with no fields. In
// JSON that is {}, which fills defaults, so a struct body with a default is
// decoded from {}. Other content types fill no defaults, so a required or
// present property is missing even when it has one. A content type no parser
// handles is not refused, since there is no body to parse.
func decodeEmptyBody(c *context, rules *RuleDef, shouldBind bool, schemaPtr any, body *reflect.Value) error {
	// A body that is required, or a required or present property without a
	// default, fails whatever the content type. Without a required, present
	// or defaulted property it passes whatever the content type. Only between
	// the two is the content type read.
	if rules.required || rules.present || rules.needsJSONBody {
		return errBodyRequired()
	}
	if !rules.needsBody && !rules.fillsEmptyBody {
		return nil
	}
	contentType := requestContentType(c)
	isJSON := jsonMediaType(string(contentType))
	if rules.bodyRequired(isJSON) {
		return errBodyRequired()
	}
	if !isJSON || !rules.fillsEmptyBody {
		return nil
	}
	sz, err := c.serverOpts.getSerializer(contentType)
	if err != nil {
		return nil
	}
	return sz.ValidateAndDecodeRequest(io.NopCloser(strings.NewReader("{}")), RequestOptions{
		ShouldBind:  shouldBind,
		Context:     &parserContext{c: c},
		SchemaPtr:   schemaPtr,
		Body:        body,
		SchemaRules: rules,
	})
}

// requestContentType returns the content type that picks the body parser: the
// one the schema declares, or else the request's own Content-Type header, or
// else JSON.
func requestContentType(c *context) cont.ContentType {
	contentType, declared := c.rules().reqContent()
	if !declared {
		if actual := c.Request().Header.Get("Content-Type"); actual != "" {
			contentType = cont.ContentType(actual)
		}
	}
	return contentType
}

// encodedBody reports whether the request body has a content encoding other
// than identity. Request bodies are never decompressed.
func encodedBody(c *context) bool {
	enc := c.headerGet("Content-Encoding")
	return enc != "" && !strings.EqualFold(enc, "identity")
}

func stripValidationRules(rule *RuleDef) *RuleDef {
	if rule == nil {
		return nil
	}

	// Every check comes off, so a field that is missing or fails a rule
	// never stops the rest of the body from binding.
	clone := *rule
	clone.required = false
	clone.present = false
	clone.needsBody = false
	clone.needsJSONBody = false
	clone.max = nil
	clone.rules = nil

	if rule.spec != nil {
		spec := *rule.spec
		spec.wire = stripValidationRules(spec.wire)
		clone.spec = &spec
	}

	if rule.item != nil {
		clone.item = stripValidationRules(rule.item)
	}

	if rule.additionalProperties != nil {
		clone.additionalProperties = stripValidationRules(rule.additionalProperties)
	}

	if rule.properties != nil {
		clone.properties = make(map[string]*RuleDef, len(rule.properties))
		for key, child := range rule.properties {
			clone.properties[key] = stripValidationRules(child)
		}
	}

	if rule.orderedProps != nil {
		clone.orderedProps = make([]*RuleDef, 0, len(rule.orderedProps))
		for _, child := range rule.orderedProps {
			clone.orderedProps = append(clone.orderedProps, stripValidationRules(child))
		}
	}

	return &clone
}

// doValidateStrAndBind validates a string value against rules and optionally binds to a struct field.
// Extracted from closure to avoid per-request heap allocation.
func doValidateStrAndBind(c *context, field schemaField, qv string, def *RuleDef, shouldBind bool, reqStruct reflect.Value) error {
	if qv == "" && def.defStr != "" {
		qv = def.defStr
	}

	// An empty value is a left-out one: there is nothing to parse, and only
	// required and present apply.
	if qv == "" {
		if !def.required && !def.present {
			return nil
		}
		if rule, err := checkPresence(def.rules); err != nil {
			return newErrReport(RequestErr, field, def.field, rule, err)
		}
		return nil
	}

	var val any
	var err error
	if def.spec != nil {
		val, err = def.decodeSpecText(qv)
		if err != nil {
			return newErrReport(RequestErr, field, def.field, "typeCast", err)
		}
		if val == nil {
			return runSpecValidation(nil, RequestErr, field, def.field, def.rules)
		}
	} else {
		val, err = utils.PrimitiveFromStr(def.kind, qv)
		if err != nil || utils.NotPrimitive(val) {
			if err == nil {
				err = errors.New("unsupported parameter type " + def.kind.String())
			}
			// Handle special cases.
			switch def.format {
			case utils.TimeObjectFormat:
				val, err = time.Parse(def.pattern, qv)
				if err != nil {
					return newErrReport(RequestErr, field, def.field, "typeCast", err)
				}
			default:
				return newErrReport(RequestErr, field, def.field, "typeCast", err)
			}
		}
	}

	err = runValidation(val, RequestErr, field, def.field, def.rules)
	if err != nil {
		return err
	}

	if shouldBind {
		sf := reqStruct.FieldByName(string(field)).FieldByName(def.fieldName)
		if err := setParamField(sf, val); err != nil {
			return &paramBindError{field: field, name: def.field, err: err}
		}
	}

	return nil
}

// paramBindError means a parsed param can't be stored in its field. The client
// can't fix that, so it is not a validation error: it reaches the client as a 500
// with its text hidden.
type paramBindError struct {
	field schemaField
	name  string
	err   error
}

func (e *paramBindError) Error() string {
	return fmt.Sprintf("gofi: cannot bind %s(%s): %v", e.field, e.name, e.err)
}

func (e *paramBindError) Unwrap() error {
	return e.err
}

// setParamField stores val, a parsed parameter value, in field. A pointer field
// gets a newly allocated value. A conversion that would change the value is
// refused, as it is for JSON bodies.
func setParamField(field reflect.Value, val any) error {
	rv := reflect.ValueOf(val)
	// A custom spec's value is of the field's own type, or the type it points to.
	if rv.Type().AssignableTo(field.Type()) {
		field.Set(rv)
		return nil
	}

	target := field
	var ptr reflect.Value
	if field.Kind() == reflect.Pointer {
		ptr = reflect.New(field.Type().Elem())
		target = ptr.Elem()
	}
	if err := setConvertedReflectValue(target, val); err != nil {
		return err
	}
	if ptr.IsValid() {
		field.Set(ptr)
	}
	return nil
}
