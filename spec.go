package gofi

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/michaelolof/gofi/cont"
	"github.com/michaelolof/gofi/utils"
	"github.com/valyala/fastjson"
)

// Spec reads and writes values of T, whose JSON form is W. Implement it on your
// own type and pass it to UseSpec, or use DefineCustomSpec with functions.
//
// W is any type Gofi reads and writes by itself: a string, number, bool or
// time.Time, or a struct, list or map. Gofi binds, validates, encodes and
// documents W like any field of that type, so Encode and Decode only convert.
type Spec[T, W any] interface {
	// SpecID is the name a field's spec tag uses.
	SpecID() string
	// Format is the OpenAPI format. If it is empty, W's own format is used.
	Format() string
	Encode(val T) (W, error)
	Decode(val W) (T, error)
}

// SpecDefinition defines a spec from functions. See Spec.
type SpecDefinition[T, W any] struct {
	SpecID string
	Format string
	Encode func(val T) (W, error)
	Decode func(val W) (T, error)
}

// DefineCustomSpec returns the spec that definition describes, for RegisterSpec.
func DefineCustomSpec[T, W any](definition SpecDefinition[T, W]) CustomSpec {
	return &typedSpec[T, W]{
		specID: definition.SpecID,
		format: definition.Format,
		encode: definition.Encode,
		decode: definition.Decode,
	}
}

// UseSpec returns a type that implements Spec as a spec for RegisterSpec.
func UseSpec[T, W any](spec Spec[T, W]) CustomSpec {
	return &typedSpec[T, W]{
		specID: spec.SpecID(),
		format: spec.Format(),
		encode: spec.Encode,
		decode: spec.Decode,
	}
}

// CustomSpec is a spec of any types, for RegisterSpec. DefineCustomSpec and
// UseSpec create one. Specs of different types share a registry, so their types
// are erased here.
type CustomSpec interface {
	SpecID() string
	Format() string

	valueType() reflect.Type
	wireType() reflect.Type
	// decodeValue decodes a W. A value of W's kind that isn't a W is converted.
	// It returns nil if Decode returned a nil pointer or interface.
	decodeValue(val any) (any, error)
	encodeValue(val any) (any, error)
	// encodeString encodes val if W is string. It avoids boxing the result.
	encodeString(val any) (s string, ok bool, err error)
}

// CustomSpecs holds a router's specs by ID.
type CustomSpecs map[string]CustomSpec

func (c CustomSpecs) Find(specID string) (CustomSpec, bool) {
	if specID == "" {
		return nil, false
	}
	v, ok := c[specID]
	return v, ok
}

type typedSpec[T, W any] struct {
	specID string
	format string
	encode func(T) (W, error)
	decode func(W) (T, error)
}

func (s *typedSpec[T, W]) SpecID() string          { return s.specID }
func (s *typedSpec[T, W]) Format() string          { return s.format }
func (s *typedSpec[T, W]) valueType() reflect.Type { return reflect.TypeFor[T]() }
func (s *typedSpec[T, W]) wireType() reflect.Type  { return reflect.TypeFor[W]() }

func (s *typedSpec[T, W]) decodeValue(val any) (any, error) {
	if s.decode == nil {
		return nil, fmt.Errorf("decode function not defined for spec '%s'", s.specID)
	}
	wire, ok := val.(W)
	if !ok && val != nil {
		wire = reflect.ValueOf(val).Convert(s.wireType()).Interface().(W)
	}

	decoded, err := s.runDecode(wire)
	if err != nil {
		return nil, err
	}

	boxed := any(decoded)
	if boxed == nil {
		return nil, nil
	}
	if t := s.valueType(); t.Kind() == reflect.Pointer && reflect.ValueOf(boxed).IsNil() {
		return nil, nil
	}
	return boxed, nil
}

// runDecode calls decode. When W is an interface the client chooses the type it
// holds, so a failed type assertion on it is a rejected value, not a server
// fault. Any other panic is left to surface as one. TypeAssertionError has no
// exported fields, so its text is how the two are told apart.
func (s *typedSpec[T, W]) runDecode(wire W) (T, error) {
	if s.wireType().Kind() != reflect.Interface {
		return s.decode(wire)
	}
	return s.runInterfaceDecode(wire)
}

func (s *typedSpec[T, W]) runInterfaceDecode(wire W) (decoded T, err error) {
	defer func() {
		if r := recover(); r != nil {
			te, ok := r.(*runtime.TypeAssertionError)
			if !ok || !strings.Contains(te.Error(), fmt.Sprintf(" is %T, ", any(wire))) {
				panic(r)
			}
			err = fmt.Errorf("unexpected value of type %T", any(wire))
		}
	}()
	return s.decode(wire)
}

func (s *typedSpec[T, W]) encodeValue(val any) (any, error) {
	return s.runEncode(val)
}

func (s *typedSpec[T, W]) encodeString(val any) (string, bool, error) {
	var wire W
	text, ok := any(&wire).(*string)
	if !ok {
		return "", false, nil
	}
	var err error
	if wire, err = s.runEncode(val); err != nil {
		return "", true, err
	}
	return *text, true, nil
}

func (s *typedSpec[T, W]) runEncode(val any) (wire W, err error) {
	if s.encode == nil {
		return wire, fmt.Errorf("encode function not defined for spec '%s'", s.specID)
	}
	v, ok := val.(T)
	if !ok {
		return wire, fmt.Errorf("spec %s encodes %s, got %T", s.specID, s.valueType(), val)
	}
	return s.encode(v)
}

// fieldSpec is the spec of one field.
type fieldSpec struct {
	CustomSpec
	// wire holds the rules of the spec's JSON form.
	wire *RuleDef
	// defVal is the field's default, decoded at registration.
	defVal any
}

// errSpecNotText rejects a form value for a spec whose JSON form isn't text.
var errSpecNotText = errors.New("this field can't be sent as a form value; send a JSON body")

// readsText reports whether a value of the rule's type can be read from and
// written as text, as params, headers and form values are.
func (r *RuleDef) readsText() bool {
	return r.isScalar() || (r.format == utils.TimeObjectFormat && r.typ == utils.TimeType)
}

// isScalar reports whether the rule's type is a plain string, number or bool
// that is read by its kind.
func (r *RuleDef) isScalar() bool {
	return utils.IsPrimitiveKind(r.typ.Kind()) && r.format != utils.RawJSONFormat
}

// decodeSpecText decodes a param, header, form value or default tag.
func (r *RuleDef) decodeSpecText(text string) (any, error) {
	wire := r.spec.wire
	switch {
	case wire.isScalar():
		val, err := utils.PrimitiveFromStr(wire.kind, text)
		if err != nil {
			return nil, err
		}
		return r.spec.decodeValue(val)
	case wire.readsText():
		at, err := time.Parse(wire.pattern, text)
		if err != nil {
			return nil, err
		}
		return r.spec.decodeValue(at)
	default:
		return nil, errSpecNotText
	}
}

// encodeSpecText encodes val for a response header.
func (r *RuleDef) encodeSpecText(val any) (string, error) {
	if text, ok, err := r.spec.encodeString(val); ok {
		return text, err
	}
	encoded, err := r.spec.encodeValue(val)
	if err != nil {
		return "", err
	}
	v := reflect.ValueOf(encoded)
	switch {
	case r.spec.wire.format == utils.TimeObjectFormat && v.Type() == utils.TimeType:
		return encoded.(time.Time).Format(r.spec.wire.pattern), nil
	case v.Kind() == reflect.String:
		return v.String(), nil
	case v.Kind() == reflect.Bool:
		return strconv.FormatBool(v.Bool()), nil
	case v.CanInt():
		return strconv.FormatInt(v.Int(), 10), nil
	case v.CanUint():
		return strconv.FormatUint(v.Uint(), 10), nil
	case v.CanFloat():
		bits := 64
		if v.Kind() == reflect.Float32 {
			bits = 32
		}
		return strconv.FormatFloat(v.Float(), 'f', -1, bits), nil
	}
	return "", errSpecNotText
}

// specValue returns the value of a spec field for Encode: a pointer field counts
// as the type it points to. It reports false if there is no value.
func (r *RuleDef) specValue(val reflect.Value) (any, bool) {
	for {
		switch val.Kind() {
		case reflect.Pointer:
			if val.IsNil() {
				return nil, false
			}
			if val.Type() == r.spec.valueType() {
				return val.Interface(), true
			}
			val = val.Elem()
		case reflect.Interface:
			if val.IsNil() {
				return nil, false
			}
			return val.Interface(), true
		default:
			return val.Interface(), true
		}
	}
}

// specRule returns the rule that uses a spec: r or, for a list or map, its items.
// It returns nil if none does.
func (r *RuleDef) specRule() *RuleDef {
	for r != nil && r.spec == nil {
		if r.item != nil {
			r = r.item
		} else {
			r = r.additionalProperties
		}
	}
	return r
}

// decodeSpecNode decodes a JSON value that isn't missing or null.
func (j *JSONBodyParser) decodeSpecNode(node *fastjson.Value, field schemaField, opts jsonRequestOptions, path *requestPath) (any, error) {
	rules := opts.SchemaRules
	wire := rules.spec.wire

	var val any
	if wire.isScalar() {
		var err error
		if val, err = cont.GetNodeByKind(node, wire.kind, ""); err != nil {
			return nil, newErrReport(RequestErr, field, path.String(), "parser", err)
		}
	} else {
		target := reflect.New(wire.typ).Elem()
		opts.Body, opts.HasBody, opts.ShouldBind, opts.SchemaRules = target, true, true, wire
		if _, err := j.walkStruct(node, field, opts, path); err != nil {
			return nil, err
		}
		val = target.Interface()
	}

	decoded, err := rules.spec.decodeValue(val)
	if err != nil {
		return nil, newErrReport(RequestErr, field, path.String(), "typeCast", err)
	}
	return decoded, nil
}
