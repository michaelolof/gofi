package gofi

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/michaelolof/gofi/cont"
	"github.com/michaelolof/gofi/utils"
	"github.com/michaelolof/gofi/validators"
	"github.com/michaelolof/gofi/validators/rules"
)

type ruleOpts struct {
	typ   reflect.Type
	kind  reflect.Kind
	rule  string
	args  []string
	dator rules.ValidatorFn
}

func newRuleOpts(typ reflect.Type, kind reflect.Kind, rule string, args []string, muxOpts *muxOptions) ruleOpts {
	anyArgs := make([]any, 0, len(args))
	for _, v := range args {
		anyArgs = append(anyArgs, v)
	}

	var customValidators rules.ContextValidators
	if muxOpts != nil && muxOpts.customValidators != nil {
		customValidators = muxOpts.customValidators
	}

	return ruleOpts{
		typ:   typ,
		kind:  kind,
		rule:  rule,
		args:  args,
		dator: validators.NewContextValidatorFn(typ, kind, rule, anyArgs, customValidators),
	}
}

// isKnownRule reports whether rule is a built-in rule, omitempty, or a custom
// rule registered on the router.
func (o *muxOptions) isKnownRule(rule string) bool {
	var custom rules.ContextValidators
	if o != nil {
		custom = o.customValidators
	}
	return validators.IsKnownRule(rule, custom)
}

// customValidatorsOrNil returns the router's custom validators.
func (o *muxOptions) customValidatorsOrNil() rules.ContextValidators {
	if o == nil {
		return nil
	}
	return o.customValidators
}

// plainValues returns r for a custom spec field, whose Decode can return a named
// type. A custom rule keeps the value as it is, so it can assert on its own type.
func (r ruleOpts) plainValues() ruleOpts {
	if validators.NeedsPlainValues(r.rule) {
		r.dator = validators.PlainValues(r.dator)
	}
	return r
}

// skipWhenEmpty returns r with its validator skipped for empty values.
func (r ruleOpts) skipWhenEmpty() ruleOpts {
	next := r.dator
	r.dator = func(val any) error {
		if validators.IsEmpty(val) {
			return nil
		}
		return next(val)
	}
	return r
}

// derefPointers returns r for a pointer field. Its validator was built for
// the pointed-to type, so a non-nil pointer value is dereferenced before the
// check. A nil pointer means no value: only required and present run (with
// nil), every other rule is skipped.
func (r ruleOpts) derefPointers() ruleOpts {
	next := r.dator
	presence := r.rule == "required" || r.rule == "present"
	r.dator = func(val any) error {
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
		if val == nil && !presence {
			return nil
		}
		return next(val)
	}
	return r
}

type fieldAccessor struct {
	offset    uintptr
	index     []int
	fieldType reflect.Type
	kind      reflect.Kind
	name      string
}

type RuleDef struct {
	typ                  reflect.Type
	kind                 reflect.Kind
	format               utils.ObjectFormats
	pattern              string
	field                string
	fieldName            string
	defStr               string
	defVal               any
	rules                []ruleOpts
	item                 *RuleDef
	additionalProperties *RuleDef
	properties           map[string]*RuleDef
	orderedProps         []*RuleDef
	max                  *float64
	required             bool
	present              bool
	jsonBindMaxDepth     uint8

	// needsBody reports that a property of this request body is required or
	// present. Only JSON fills defaults, so an empty body of any other content
	// type is rejected even when such a property has one.
	needsBody bool
	// needsJSONBody reports that a property of this request body is required
	// or present and has no default that an empty JSON body fills, so the
	// empty body is rejected. A by-value struct body is filled as {} would be;
	// a pointer or spec body isn't, so there any such property counts.
	needsJSONBody bool
	// fillsEmptyBody reports that a property of this struct body has a
	// default, so an empty JSON body is decoded as {} to fill it.
	fillsEmptyBody bool

	tags         map[string][]string
	accessor     fieldAccessor
	jsonKeyBytes []byte
	omitEmpty    bool // json:",omitempty"
	omitZero     bool // json:",omitzero"
	skipJSON     bool // json:"-"

	// ptrMarshaler reports that the field's type declares MarshalJSON on its
	// pointer only, so the encoder calls it through a pointer to the value.
	ptrMarshaler bool

	// spec is the custom spec that reads and writes the value, or nil.
	spec *fieldSpec
}

// defaultValue returns r's default as a value of type t, or an invalid Value if
// it has none that fits.
func (r *RuleDef) defaultValue(t reflect.Type) reflect.Value {
	def := r.defVal
	if r.spec != nil && r.spec.defVal != nil {
		def = r.spec.defVal
	}
	if def == nil {
		return reflect.Value{}
	}
	// A time's default is text in the field's layout. Registration checked it parses.
	if text, ok := def.(string); ok && r.format == utils.TimeObjectFormat {
		parsed, err := time.Parse(r.pattern, text)
		if err != nil {
			return reflect.Value{}
		}
		def = parsed
	}
	v := reflect.ValueOf(def)
	if v.Type().AssignableTo(t) {
		return v
	}
	if t.Kind() == reflect.Pointer && v.Type().ConvertibleTo(t.Elem()) {
		p := reflect.New(t.Elem())
		p.Elem().Set(v.Convert(t.Elem()))
		return p
	}
	if v.Type().ConvertibleTo(t) {
		return v.Convert(t)
	}
	return reflect.Value{}
}

func preComputeJSONKey(name string) []byte {
	if name == "" {
		return nil
	}
	return append(appendJSONString(make([]byte, 0, len(name)+3), name), ':')
}

func newRuleDef(sf reflect.StructField, defStr string, defVal any, rules []ruleOpts, required bool, present bool, max *float64, properties map[string]*RuleDef, items *RuleDef, addProps *RuleDef) *RuleDef {
	props := make(map[string]*RuleDef)
	if properties != nil {
		props = properties
	}
	var ordered []*RuleDef

	// Parse JSON tag for name if needed
	var fieldName string
	var tagName string
	if tag, ok := sf.Tag.Lookup("json"); ok {
		parts := strings.Split(tag, ",")
		if len(parts) > 0 && parts[0] != "" {
			tagName = parts[0]
		}
	}
	if tagName == "" {
		tagName = sf.Name
	}
	fieldName = sf.Name

	return &RuleDef{
		typ:                  sf.Type,
		kind:                 sf.Type.Kind(),
		ptrMarshaler:         sf.Type != nil && hasPointerMarshaler(sf.Type),
		field:                tagName,
		fieldName:            fieldName,
		defStr:               defStr,
		defVal:               defVal,
		rules:                rules,
		required:             required,
		present:              present,
		max:                  max,
		item:                 items,
		properties:           props,
		orderedProps:         ordered,
		additionalProperties: addProps,
		accessor: fieldAccessor{
			offset:    sf.Offset,
			index:     sf.Index,
			fieldType: sf.Type,
			kind:      sf.Type.Kind(),
			name:      sf.Name,
		},
		jsonKeyBytes: preComputeJSONKey(tagName),
	}
}

// bodyRequired reports whether an empty request body fails r: the body itself,
// or one of its properties, is required or present. A property with a default
// is filled, and so passes, only when the parser fills defaults, as JSON does.
func (r *RuleDef) bodyRequired(fillsDefaults bool) bool {
	if r.required || r.present {
		return true
	}
	if fillsDefaults {
		return r.needsJSONBody
	}
	return r.needsBody
}

// propertyNeedsValue reports whether a property of r is required or present,
// and, when fillsDefaults is set, has no default. A missing property is walked
// only when it needs a value, so properties deeper down are checked only
// through such a property.
func propertyNeedsValue(r *RuleDef, fillsDefaults bool) bool {
	for _, child := range r.orderedProps {
		if (child.required || child.present) && (!fillsDefaults || !child.hasDefault()) {
			return true
		}
	}
	return false
}

// propertyHasDefault reports whether a property of r has a default.
func propertyHasDefault(r *RuleDef) bool {
	for _, child := range r.orderedProps {
		if child.hasDefault() {
			return true
		}
	}
	return false
}

func (r *RuleDef) hasDefault() bool {
	return r.defVal != nil || (r.spec != nil && r.spec.defVal != nil)
}

func (r *RuleDef) hasRule(rule string) bool {
	if r == nil {
		return false
	}

	for _, l := range r.rules {
		if l.rule == rule {
			return true
		}
	}
	return false
}

func (r *RuleDef) attach(name string, item *RuleDef) {
	if r == nil && item == nil {
		return
	}

	if r != nil {
		r.properties[name] = item
		r.orderedProps = append(r.orderedProps, item)
	}
}

func (r *RuleDef) append(item *RuleDef) {
	if r == nil && item == nil {
		return
	}

	if r == nil && item != nil {
		r = &RuleDef{}
	} else {
		r.item = item
	}
}

func (r *RuleDef) addProps(props *RuleDef) {
	if r == nil && props == nil {
		return
	}

	if r != nil {
		r.additionalProperties = props
	}
}

func (r *RuleDef) ruleOptions(rule string) []string {
	if r == nil {
		return nil
	}

	for _, l := range r.rules {
		if l.rule == rule {
			return l.args
		}
	}
	return nil
}

// bound returns the first number given to one of the named rules.
func (r *RuleDef) bound(names ...string) *float64 {
	for _, name := range names {
		for _, opt := range r.ruleOptions(name) {
			if v, err := strconv.ParseFloat(opt, 64); err == nil {
				return &v
			}
		}
	}
	return nil
}

func (r *RuleDef) findRules(rules []string, fallback string) string {
	if r == nil {
		return fallback
	}
	for _, l := range r.rules {
		for _, r := range rules {
			if l.rule == r {
				return l.rule
			}
		}
	}
	return fallback
}

func getItemRuleDef(typ reflect.Type) *RuleDef {
	// Create a dummy StructField to reuse newRuleDef
	sf := reflect.StructField{
		Type: typ,
		Name: "",
	}
	return newRuleDef(sf, "", nil, nil, false, false, nil, nil, nil, nil)
}

type ruleDefMap map[string]RuleDef

type schemaRules struct {
	req        map[string]RuleDef
	responses  map[string]map[string]RuleDef
	websocket  *compiledWebSocketContract
	schemaType reflect.Type
}

func newSchemaRules(typ reflect.Type) schemaRules {
	return schemaRules{
		req:        make(map[string]RuleDef),
		responses:  make(map[string]map[string]RuleDef),
		schemaType: typ,
	}
}

func (s *schemaRules) setReq(key string, rules *RuleDef) {
	if rules == nil {
		return
	}
	s.req[key+"."+rules.field] = *rules
}

func (s *schemaRules) setResps(key string, rules *RuleDef) {
	if rules == nil {
		return
	}

	if _, ok := s.responses[key]; ok {
		s.responses[key][rules.field] = *rules
	} else {
		s.responses[key] = map[string]RuleDef{
			rules.field: *rules,
		}
	}
}

func (s *schemaRules) getReqRules(key schemaField) *RuleDef {
	if s == nil {
		return nil
	}

	prefix := string(schemaReq)
	if rtn, ok := s.req[prefix+"."+string(key)]; ok {
		return &rtn
	}
	return nil
}

// reqContent returns the request content type the schema declares in a
// content-type header's default tag, and whether it declares one. Without one,
// the body is JSON.
func (s *schemaRules) reqContent() (cont.ContentType, bool) {
	hs := s.getReqRules(schemaHeaders)
	if hs != nil {
		// Header names are compiled in lower case.
		if v, ok := hs.properties["content-type"]; ok && len(v.defStr) > 0 {
			return cont.ContentType(v.defStr), true
		}
	}

	return cont.ApplicationJson, false
}

func (s *schemaRules) respContent(code int) cont.ContentType {
	_, hsc, _ := s.getRespRulesByCode(code)
	if hsc != nil {
		if hs, ok := hsc[string(schemaHeaders)]; ok {
			// The content-type field is compiled under this name, whatever
			// its case.
			if v, ok := hs.properties["content-type"]; ok && len(v.defStr) > 0 {
				return cont.ContentType(v.defStr)
			}
		}
	}
	return cont.ApplicationJson
}

func (s *schemaRules) getRespRulesByCode(code int) (string, ruleDefMap, error) {

	handleDefaults := func() (string, ruleDefMap, error) {
		// Check if falls within the range of Success, Err or Default
		if code >= 100 && code <= 199 {
			if resp, ok := s.responses[informational]; ok {
				return informational, resp, nil
			}
		} else if code >= 200 && code <= 299 { // Should have a success field
			if resp, ok := s.responses[successFieldName]; ok {
				return successFieldName, resp, nil
			}
		} else if code >= 300 && code <= 399 {
			if resp, ok := s.responses[redirectFieldName]; ok {
				return redirectFieldName, resp, nil
			}
		} else if code >= 400 && code <= 499 {
			if resp, ok := s.responses[clientErr]; ok {
				return clientErr, resp, nil
			} else if resp, ok := s.responses[errFieldName]; ok {
				return errFieldName, resp, nil
			}
		} else if code >= 500 && code <= 599 {
			if resp, ok := s.responses[serverErr]; ok {
				return serverErr, resp, nil
			} else if resp, ok := s.responses[errFieldName]; ok {
				return errFieldName, resp, nil
			}
		}

		if resp, ok := s.responses[defaultFieldName]; ok {
			return defaultFieldName, resp, nil
		} else {
			return "", nil, fmt.Errorf("no matching response rules for the given status code %d", code)
		}
	}

	if info, ok := codeToStatuses[code]; ok {
		if resp, ok := s.responses[info.Field]; ok {
			return info.Field, resp, nil
		}
		if info.Alias != "" {
			if resp, ok := s.responses[info.Alias]; ok {
				return info.Alias, resp, nil
			}
		}
		return handleDefaults()
	}
	return handleDefaults()
}

type SchemaRuleDefinition struct {
	Rule    string
	Arg     any
	Message string
}
