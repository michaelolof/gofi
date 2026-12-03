package gofi

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/michaelolof/gofi/utils"
	"github.com/michaelolof/gofi/validators"
)

var tagFieldRegex = regexp.MustCompile(`([a-zA-Z0-9_]+)(?:=([^,]+)|@([^,]+))?`)

type compiledSchema struct {
	specs openapiOperationObject
	rules schemaRules
}

func (s *serveMux) compileSchema(schema any, info Info) compiledSchema {

	var strct = reflect.TypeOf(schema)
	if strct.Kind() == reflect.Pointer || strct.Kind() == reflect.Interface {
		strct = strct.Elem()
	}

	optsObj := initOpenapiOperationObject()
	sRules := newSchemaRules(strct)

	optsObj.OperationId = info.OperationId
	optsObj.method = info.Method
	optsObj.Summary = info.Summary
	optsObj.urlPath = info.Url
	optsObj.Description = info.Description
	optsObj.ExternalDocs = info.ExternalDocs
	optsObj.Tags = info.Tags
	if info.Deprecated {
		optsObj.Deprecated = &info.Deprecated
	}
	if info.Security != nil {
		security := slices.Clone(info.Security)
		optsObj.Security = &security
	}

	for _, sf := range reflect.VisibleFields(strct) {

		// Schena fields must be a struct to be valid
		if sf.Type.Kind() != reflect.Struct {
			continue
		}

		obj := reflect.ValueOf(schema).Elem().FieldByName(sf.Name)

		if sf.Name == string(schemaReq) {
			for _, rqf := range reflect.VisibleFields(sf.Type) {
				rqn := schemaField(rqf.Name)
				kind := rqf.Type.Kind()

				switch rqn {
				case schemaHeaders, schemaCookies, schemaQuery, schemaPath:
					if kind != reflect.Struct {
						continue
					}

					sfummy := reflect.StructField{Type: rqf.Type, Name: string(rqn)}
					pruleDefs := newRuleDef(sfummy, "", nil, nil, false, false, nil, nil, nil, nil)
					in := rqn.reqSchemaIn()

					for _, rqff := range reflect.VisibleFields(rqf.Type) {
						if isPromotedEmbed(rqff) || !rqff.IsExported() {
							continue // children are emitted as their own promoted entries
						}
						mustNotPromoteThroughPointer(rqf.Type, rqff, in)

						name := getFieldName(rqff)
						if name == "-" {
							continue
						}
						if rqn == schemaCookies && !compileCookieField(rqff) {
							continue
						}

						val := getPrimitiveValFromParent(obj.FieldByName(rqf.Name), rqff)
						if in == "header" {
							name = strings.ToLower(name)
						}
						ruleDefs := s.getFieldRuleDefs(rqff, true, val)
						pruleDefs.attach(name, ruleDefs)
						var required *bool
						if v := ruleDefs.hasRule("required"); v {
							required = &v
						}

						tInfo := s.getTypeInfo(rqff.Type, val, name, ruleDefs)
						if rqn != schemaCookies && !paramReadsFromText(ruleDefs) {
							panic(fmt.Sprintf("gofi: %s field %s of type %s can't be read from text; use a primitive type, time.Time or a custom spec", in, rqff.Name, rqff.Type))
						}
						optsObj.Parameters = append(
							optsObj.Parameters,
							newOpenapiParameter(in, name, required, tInfo),
						)
						sRules.setReq(sf.Name, pruleDefs)
					}

				case schemaBody:
					val := getPrimitiveValFromParent(obj, rqf)
					name := getFieldName(rqf)
					ruleDefs := s.getFieldRuleDefs(rqf, false, val)
					optsObj.bodySchema = s.getTypeInfo(rqf.Type, val, name, ruleDefs)
					optsObj.bodySchema.Nullable = false // a request body of null is rejected
					optsObj.bodyDeclared = true
					ruleDefs.jsonBindMaxDepth = compileJSONBindMaxDepth(ruleDefs)
					sRules.setReq(sf.Name, ruleDefs)
				}
			}
		} else if sf.Name == string(schemaWebSocket) {
			if protocol, ok := ExtractWebSocketSchema(schema); ok {
				optsObj.websocketSchema = s.compileWebSocketSchema(protocol)
				sRules.websocket = compileWebSocketContract(protocol, s.opts.customValidatorsOrNil())
			}
		} else if _, ok := statuses[sf.Name]; ok {
			for _, rqf := range reflect.VisibleFields(sf.Type) {
				rqn := schemaField(rqf.Name)
				kind := rqf.Type.Kind()
				responseParameters := make(openapiParameters, 0, 10)

				switch rqn {
				case schemaHeaders, schemaCookies:
					if kind != reflect.Struct {
						continue
					}

					// ruleDefs := getFieldRuleDefs(rqf, string(rqn), nil)
					sfummy := reflect.StructField{Type: rqf.Type, Name: string(rqn)}
					pruleDefs := newRuleDef(sfummy, "", nil, nil, false, false, nil, nil, nil, nil)
					in := rqn.reqSchemaIn()

					for _, rqff := range reflect.VisibleFields(rqf.Type) {
						if isPromotedEmbed(rqff) || !rqff.IsExported() {
							continue // children are emitted as their own promoted entries
						}
						mustNotPromoteThroughPointer(rqf.Type, rqff, in)

						name := getFieldName(rqff)
						if name == "-" {
							continue
						}
						if rqn == schemaCookies && !compileCookieField(rqff) {
							continue
						}

						val := getPrimitiveValFromParent(obj.FieldByName(rqf.Name), rqff)
						ruleDefs := s.getFieldRuleDefs(rqff, true, val)
						pruleDefs.attach(name, ruleDefs)
						var required *bool
						if v := ruleDefs.hasRule("required"); v {
							required = &v
						}

						tInfo := s.getTypeInfo(rqff.Type, val, name, ruleDefs)
						if rqn == schemaHeaders && !paramReadsFromText(ruleDefs) {
							panic(fmt.Sprintf("gofi: response header field %s of type %s can't be written as text; use a primitive type, time.Time or a custom spec", rqff.Name, rqff.Type))
						}
						responseParameters = append(
							responseParameters,
							newOpenapiParameter(in, name, required, tInfo),
						)
						sRules.setResps(sf.Name, pruleDefs)
					}
					optsObj.responsesParameters[sf.Name] = responseParameters

				case schemaBody:
					val := getPrimitiveValFromParent(obj, rqf)
					name := getFieldName(rqf)
					ruleDefs := s.getFieldRuleDefs(rqf, false, val)
					optsObj.responsesSchema[sf.Name] = s.getTypeInfo(rqf.Type, val, name, ruleDefs)
					sRules.setResps(sf.Name, ruleDefs)
				}
			}
		}
	}

	return compiledSchema{
		specs: optsObj,
		rules: sRules,
	}
}

// getFieldRuleDefs builds a field's rules from its tags. fromText says the field's
// value arrives as text (a param, header or cookie) rather than in a body.
func (s *serveMux) getFieldRuleDefs(sf reflect.StructField, fromText bool, defVal any) *RuleDef {
	if _, opts, _ := strings.Cut(sf.Tag.Get("json"), ","); slices.Contains(strings.Split(opts, ","), "string") {
		panic(fmt.Sprintf("gofi: the json \",string\" option on field %s isn't supported", sf.Name))
	}
	supportedTags := []string{
		"json",
		"validate",
		"default",
		"example",
		"deprecated",
		"description",
		"pattern",
		"spec",
	}

	tagList := make(map[string][]string)
	var defStr string
	var specID string
	var fieldSpec CustomSpec
	var rules []ruleOpts
	var required bool
	var present bool
	var max *float64

	for _, stag := range supportedTags {
		if tag, ok := sf.Tag.Lookup(stag); ok {
			switch stag {
			case "json":
				if len(strings.TrimSpace(tag)) == 0 {
					continue
				}

				tagList[stag] = strings.Split(tag, ",")
			case "example", "deprecated", "description", "pattern":
				if len(strings.TrimSpace(tag)) == 0 {
					continue
				}

				tagList[stag] = []string{parseTagValue(tag, sf.Type)}
			case "spec":
				if len(strings.TrimSpace(tag)) == 0 {
					continue
				}

				specID = parseTagValue(tag, sf.Type)
				var ok bool
				if fieldSpec, ok = s.opts.customSpecs.Find(specID); !ok {
					panic(fmt.Sprintf("gofi: unknown spec %q in spec tag on field %s; register custom specs with RegisterSpec before the routes that use them", specID, sf.Name))
				}
				tagList[stag] = []string{specID}
			case "default":
				if len(strings.TrimSpace(tag)) == 0 {
					continue
				}

				defStr = parseTagValue(tag, sf.Type)
			case "validate":
				if len(strings.TrimSpace(tag)) == 0 {
					continue
				}

				vtags := strings.Split(tag, ",")

				var allowZero, omitEmpty bool
				// Rules on a pointer field check the value it points to.
				ruleType := sf.Type
				for ruleType.Kind() == reflect.Pointer {
					ruleType = ruleType.Elem()
				}
				rules = make([]ruleOpts, 0, len(vtags))
				for _, tag := range vtags {
					maches := tagFieldRegex.FindStringSubmatch(tag)
					if maches == nil {
						panic(fmt.Sprintf("gofi: malformed validate tag %q on field %s", sf.Tag.Get("validate"), sf.Name))
					}
					ruleName := maches[1]
					if !s.opts.isKnownRule(ruleName) {
						panic(fmt.Sprintf("gofi: unknown validation rule %q in validate tag %q on field %s; register custom rules with RegisterValidator before the routes that use them", ruleName, sf.Tag.Get("validate"), sf.Name))
					}
					if ruleName == validators.OmitEmpty {
						omitEmpty = true
						continue
					}
					optionStr := maches[2]

					if v := maches[3]; len(v) != 0 {
						if ts, ok := checkTagReference(v, sf.Type); ok {
							optionStr = ts
						}
					}

					var options []string
					if len(optionStr) > 0 {
						options = strings.Split(optionStr, " ")
					}

					if ruleName == "required" {
						required = true
					}
					if ruleName == "present" {
						present = true
					}
					if ruleName == "allow_zero" {
						allowZero = true
					}

					if (ruleName == "max" || ruleName == "lte") && len(options) > 0 {
						flt, err := strconv.ParseFloat(options[0], 64)
						if err == nil {
							max = &flt
						}
					}

					rules = append(rules, newRuleOpts(ruleType, ruleType.Kind(), ruleName, options, s.opts))
				}

				// Normalize required+allow_zero → present: relax zero-value check to nil-only.
				// Replace the IsRequired validator with IsPresent in the rules slice.
				if required && allowZero {
					present = true
					for i, r := range rules {
						if r.rule == "required" {
							rules[i] = newRuleOpts(ruleType, ruleType.Kind(), "present", nil, s.opts)
							break
						}
					}
				}

				if sf.Tag.Get("spec") != "" {
					for i := range rules {
						rules[i] = rules[i].plainValues()
					}
				}

				// omitempty skips every other rule on the field when its value
				// is empty, so it cannot be combined with rules that demand a value.
				if omitEmpty {
					if required || present {
						panic(fmt.Sprintf("gofi: omitempty cannot be combined with required or present in validate tag %q on field %s", sf.Tag.Get("validate"), sf.Name))
					}
					for i := range rules {
						rules[i] = rules[i].skipWhenEmpty()
					}
				}

				if sf.Type.Kind() == reflect.Pointer {
					for i := range rules {
						rules[i] = rules[i].derefPointers()
					}
				}
			}
		}
	}

	// A spec decodes its own default, whatever the field's kind. One that doesn't
	// decode is a schema mistake, so it fails here rather than on every request.
	var specDefault any
	if fieldSpec != nil && defStr != "" {
		var input any = defStr
		if !fromText {
			input = specDefaultInput(sf.Type, defStr)
			defVal = input
		}
		decoded, err := decodeSpecValue(fieldSpec, input)
		if err != nil {
			panic(fmt.Sprintf("gofi: invalid default %q for spec %q on field %s: %v", defStr, specID, sf.Name, err))
		}
		specDefault = decoded
	}

	rtn := newRuleDef(sf, defStr, defVal, rules, required, present, max, nil, nil, nil)
	rtn.tags = tagList
	rtn.specDefault = specDefault
	if parts, ok := tagList["json"]; ok {
		rtn.skipJSON = len(parts) == 1 && parts[0] == "-"
		rtn.omitEmpty = slices.Contains(parts[1:], "omitempty")
		rtn.omitZero = slices.Contains(parts[1:], "omitzero")
	}
	return rtn
}

// specDefaultInput returns what Decode receives for a default tag on a body field:
// what it would receive had the client sent that value. A number or bool field
// reads as its own kind, and anything else is the tag's text.
func specDefaultInput(t reflect.Type, text string) any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if k := t.Kind(); k != reflect.String && utils.IsPrimitiveKind(k) {
		if v, err := utils.PrimitiveFromStr(k, text); err == nil {
			return v
		}
	}
	return text
}

// compileCookieField reports whether a cookie field is compiled, and panics on
// one Gofi can't read or write: a cookie is a primitive type or http.Cookie.
func compileCookieField(f reflect.StructField) bool {
	if !f.IsExported() {
		return utils.ValidCookieType(f.Type)
	}
	if f.Tag.Get("spec") != "" {
		panic(fmt.Sprintf("gofi: spec tag on cookie field %s; a cookie is a primitive type or http.Cookie, and doesn't use a spec", f.Name))
	}
	if !utils.ValidCookieType(f.Type) {
		panic(fmt.Sprintf("gofi: unsupported type %s on cookie field %s; use a primitive type or http.Cookie", f.Type, f.Name))
	}
	return true
}

// paramReadsFromText reports whether a compiled path, query or header field can
// be read from its text value.
// mustNotPromoteThroughPointer rejects a param, header or cookie field promoted
// through an embedded pointer. Those locations have no value to allocate from.
func mustNotPromoteThroughPointer(parent reflect.Type, f reflect.StructField, in string) {
	for _, i := range f.Index[:len(f.Index)-1] {
		embedded := parent.Field(i)
		if embedded.Type.Kind() == reflect.Pointer {
			panic(fmt.Sprintf("gofi: %s field %s is promoted through the embedded pointer %s, which isn't supported; embed the struct by value", in, f.Name, embedded.Type))
		}
		parent = embedded.Type
	}
}

func paramReadsFromText(r *RuleDef) bool {
	return r.specKind != reflect.Invalid || utils.IsPrimitiveKind(r.kind) || r.format == utils.TimeObjectFormat
}

// numericOneOfOption is the panic for a oneof option that isn't a number.
func numericOneOfOption(option, field string) string {
	return fmt.Sprintf("gofi: invalid oneof option %q on field %s; it must be a number", option, field)
}

// specExample returns a spec field's example tag in the type the spec documents.
func specExample(specType, text string) any {
	switch specType {
	case "integer":
		if v, err := strconv.ParseInt(text, 10, 64); err == nil {
			return v
		}
	case "number":
		if v, err := strconv.ParseFloat(text, 64); err == nil {
			return v
		}
	case "boolean":
		if v, err := strconv.ParseBool(text); err == nil {
			return v
		}
	}
	return text
}

// jsonExample reads the example tag on a list, map or object field as JSON
// text, which must be a JSON array or object as want says. Anything else is a
// registration mistake.
func jsonExample(text, field, want string) any {
	var v any
	if json.Valid([]byte(text)) {
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		_ = dec.Decode(&v)
	}
	switch v.(type) {
	case []any:
		if want == "array" {
			return v
		}
	case map[string]any:
		if want == "object" {
			return v
		}
	}
	panic(fmt.Sprintf("gofi: invalid example %q on field %s; it must be a JSON %s", text, field, want))
}

func (s *serveMux) getTypeInfo(typ reflect.Type, value any, name string, ruleDefs *RuleDef) openapiSchema {
	return s.getTypeInfoRecursive(typ, value, name, ruleDefs)
}

func (s *serveMux) getTypeInfoRecursive(typ reflect.Type, value any, name string, ruleDefs *RuleDef) openapiSchema {

	kind := typ.Kind()

	// A type that contains itself would recurse until the process dies, which
	// no recover can catch.
	if typ.Name() != "" && (kind == reflect.Struct || kind == reflect.Slice || kind == reflect.Map) {
		if slices.Contains(s.compiling, typ) {
			panic(fmt.Sprintf("gofi: recursive type %s isn't supported in a schema; use json.RawMessage or map[string]any for the recursive field", typ))
		}
		s.compiling = append(s.compiling, typ)
		defer func() { s.compiling = s.compiling[:len(s.compiling)-1] }()
	}

	var typeStr string
	var pattern string
	var format string
	var enum []any
	var optStr []string
	var min *float64
	var max *float64
	var items *openapiSchema
	var addProps *openapiSchema
	var example any
	var deprecated *bool
	var description string
	var specTag string
	properties := make(map[string]openapiSchema)
	requiredProps := make([]string, 0)

	var pRequired bool
	var isTime bool

	if ruleDefs != nil {
		minOpts := ruleDefs.ruleOptions("min")
		minOpts = append(minOpts, ruleDefs.ruleOptions("gte")...)
		for _, opt := range minOpts {
			i, err := strconv.ParseFloat(opt, 64)
			if err == nil {
				min = &i
				break
			}
		}

		maxOpts := ruleDefs.ruleOptions("max")
		maxOpts = append(maxOpts, ruleDefs.ruleOptions("lte")...)
		for _, opt := range maxOpts {
			i, err := strconv.ParseFloat(opt, 64)
			if err == nil {
				max = &i
				break
			}
		}

		// var items structFieldInfo
		optStr = ruleDefs.ruleOptions("oneof")
		pRequired = ruleDefs.required || ruleDefs.present

		if v, ok := ruleDefs.tags["example"]; ok && len(v) > 0 {
			if v, err := utils.PrimitiveFromStr(typ.Kind(), v[0]); err == nil && utils.IsPrimitive(v) {
				example = v
			}
		}

		if v, ok := ruleDefs.tags["deprecated"]; ok && len(v) > 0 {
			if v, err := strconv.ParseBool(v[0]); err == nil && v {
				deprecated = &v
			}
		}

		if v, ok := ruleDefs.tags["description"]; ok && len(v) > 0 {
			description = v[0]
		}

		if v, ok := ruleDefs.tags["pattern"]; ok && len(v) > 0 {
			pattern = v[0]
		}

		if v, ok := ruleDefs.tags["spec"]; ok && len(v) > 0 {
			specTag = v[0]
		}
	}

	isCustom := false
	if v, ok := s.opts.customSpecs.Find(specTag); ok {
		enum = optsMapper(optStr, nil)
		typeStr = v.Type()
		format = v.Format()
		ruleDefs.format = utils.ObjectFormats(specTag)
		ruleDefs.specKind = kind
		if kind == reflect.Pointer {
			ruleDefs.specKind = typ.Elem().Kind()
		}
		if tag := ruleDefs.tags["example"]; len(tag) > 0 {
			example = specExample(v.Type(), tag[0])
		}
		if value == nil && ruleDefs.defStr != "" {
			value = ruleDefs.defStr
		}
		isCustom = true
	}

	if !isCustom {
		switch kind {
		case reflect.String:
			enum = optsMapper(optStr, nil)
			format = ruleDefs.findRules([]string{"date", "date-time", "password", "byte", "binary", "email", "uuid", "uri", "hostname", "ipv4", "ipv6"}, "")
			typeStr = "string"

		case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint8, reflect.Uint16, reflect.Uint32:
			enum = optsMapper(optStr, func(s string) any {
				v, err := strconv.Atoi(s)
				if err != nil {
					panic(numericOneOfOption(s, name))
				}
				return int32(v)
			})
			format = "int32"
			typeStr = "integer"

		case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
			enum = optsMapper(optStr, func(s string) any {
				v, err := strconv.Atoi(s)
				if err != nil {
					panic(numericOneOfOption(s, name))
				}
				return int64(v)
			})
			format = "int64"
			typeStr = "integer"

		case reflect.Float32, reflect.Float64:
			enum = optsMapper(optStr, func(s string) any {
				v, err := strconv.ParseFloat(s, 32)
				if err != nil {
					panic(numericOneOfOption(s, name))
				}
				return float64(v)
			})
			format = "float"
			if kind == reflect.Float64 {
				format = "double"
			}
			typeStr = "number"

		case reflect.Bool:
			enum = []any{true, false}
			format = "bool"
			typeStr = "boolean"

		case reflect.Slice, reflect.Array:
			// []byte (no custom marshaler) → base64 string
			if utils.IsByteSlice(typ) {
				typeStr = "string"
				format = "byte"
				ruleDefs.format = utils.ByteFormat
				break
			}
			// json.RawMessage / json.Marshaler → free-form ("any JSON")
			if utils.IsRawJSON(typ) {
				typeStr = ""
				format = ""
				ruleDefs.format = utils.RawJSONFormat
				break
			}
			typeStr = "array"
			if tag := ruleDefs.tags["example"]; len(tag) > 0 {
				example = jsonExample(tag[0], name, "array")
			}
			_ruleDefs := getItemRuleDef(typ.Elem())
			ruleDefs.append(_ruleDefs)
			i := s.getTypeInfoRecursive(typ.Elem(), value, name, _ruleDefs)
			items = &i

		case reflect.Map:
			if typ.Key().Kind() != reflect.String {
				panic(fmt.Sprintf("gofi: map field %s of type %s isn't supported; a map key must be a string type", name, typ))
			}
			typeStr = "object"
			if tag := ruleDefs.tags["example"]; len(tag) > 0 && !utils.IsRawJSON(typ) {
				example = jsonExample(tag[0], name, "object")
			}
			_ruleDefs := getItemRuleDef(typ.Elem())
			ruleDefs.addProps(_ruleDefs)
			i := s.getTypeInfoRecursive(typ.Elem(), value, name, _ruleDefs)
			addProps = &i

		case reflect.Struct:
			switch typ {
			case utils.TimeType:
				enum = optsMapper(optStr, nil)
				typeStr = "string"
				ruleDefs.format = utils.TimeObjectFormat
				if pattern == "" {
					pattern = time.RFC3339Nano
				}
				isTime = true
				var layoutExample string
				format, layoutExample = timeLayoutDocs(pattern)
				if v, ok := ruleDefs.tags["example"]; ok && len(v) > 0 {
					example = v[0]
				} else if layoutExample != "" {
					example = layoutExample
				}

			case utils.CookieType:
				enum = optsMapper(optStr, nil)
				typeStr = "string"
				format = string(utils.CookieObjectFormat)
				ruleDefs.format = utils.CookieObjectFormat

			case utils.MultipartFile:
				typeStr = "string"
				format = "binary"
				if v, ok := ruleDefs.tags["example"]; ok && len(v) > 0 {
					example = v[0]
				}

			default:
				typeStr = "object"
				if tag := ruleDefs.tags["example"]; len(tag) > 0 && !utils.IsRawJSON(typ) {
					example = jsonExample(tag[0], name, "object")
				}
				obj := reflect.ValueOf(value)
				for _, sf := range reflect.VisibleFields(typ) {
					if isPromotedEmbed(sf) || !sf.IsExported() {
						continue
					}
					val := getPrimitiveValFromParent(obj, sf)
					name := getFieldName(sf)
					if name == "-" {
						continue
					}

					_ruleDefs := s.getFieldRuleDefs(sf, false, val)
					ruleDefs.attach(name, _ruleDefs)
					if _ruleDefs.hasRule("required") || _ruleDefs.hasRule("present") {
						requiredProps = append(requiredProps, name)
					}
					properties[name] = s.getTypeInfoRecursive(sf.Type, val, name, _ruleDefs)
				}

			}

		case reflect.Pointer:
			ruleDefs.kind = typ.Elem().Kind()
			elem := s.getTypeInfoRecursive(typ.Elem(), value, name, ruleDefs)
			// A nil pointer is written as null, so the document says it can be,
			// unless a rule rejects it.
			elem.Nullable = !ruleDefs.required && !ruleDefs.present
			return elem

		}
	}

	// A type that decodes itself reads the raw JSON value, whatever its kind.
	if ruleDefs != nil && specTag == "" && typ != utils.TimeType && (typ == jsonNumberType || reflect.PointerTo(typ).Implements(jsonUnmarshalerType)) {
		ruleDefs.format = utils.RawJSONFormat
	}
	if typ == jsonNumberType {
		typeStr = "number"
	}

	// The runtime parses and formats times with pattern (a Go layout).
	// OpenAPI's pattern is a regular expression, so a time layout is
	// documented through format and example instead.
	ruleDefs.pattern = pattern
	docPattern := pattern
	if isTime {
		docPattern = ""
	}

	rtn := newOpenapiSchema(
		format,
		typeStr,
		docPattern,
		value,
		min,
		max,
		enum,
		items,
		addProps,
		properties,
		requiredProps,
		deprecated,
		description,
		example,
		pRequired,
	)
	rtn.setBounds(min, max, isTime)

	return rtn
}

// timeLayoutReference is formatted with a field's layout to show clients the
// shape of a time value. The day is above 12 so day and month cannot be
// confused.
var timeLayoutReference = time.Date(2026, time.March, 14, 15, 4, 5, 0, time.UTC)

// timeLayoutDocs returns the OpenAPI format for a Go time layout, and an
// example value when no standard format describes it.
func timeLayoutDocs(layout string) (format string, example string) {
	sample := timeLayoutReference.Format(layout)
	if _, err := time.Parse(time.RFC3339Nano, sample); err == nil {
		return "date-time", ""
	}
	if _, err := time.Parse(time.DateOnly, sample); err == nil {
		return "date", ""
	}
	return "", sample
}

func getPrimitiveValFromParent(parent reflect.Value, f reflect.StructField) any {
	var fieldVal any
	if parent.IsValid() && parent.Kind() == reflect.Struct {
		fv := parent.FieldByName(f.Name)
		if fv.IsValid() && fv.Comparable() {
			fieldVal = fv.Interface()
			if kt := reflect.New(f.Type).Elem(); kt.IsValid() && kt.Comparable() {
				ktv := kt.Interface()
				if fieldVal != ktv {
					return fieldVal
				}
			}
		}
	}

	tagVal := f.Tag.Get("default")
	kind := f.Type.Kind()

	// A pointer's default is the value it points to, and a time's is text the
	// binder parses with the field's layout. Without a tag there is no default.
	target := f.Type
	if kind == reflect.Pointer {
		target = target.Elem()
	}
	if tagVal != "" && f.Tag.Get("spec") == "" {
		if target == utils.TimeType {
			layout := f.Tag.Get("pattern")
			if layout == "" {
				layout = time.RFC3339Nano
			}
			if _, err := time.Parse(layout, tagVal); err != nil {
				panic(fmt.Sprintf("gofi: invalid default %q on time field %s: %v", tagVal, f.Name, err))
			}
			return tagVal
		}
		if kind == reflect.Pointer && utils.IsPrimitiveKind(target.Kind()) {
			val, err := utils.PrimitiveFromStr(target.Kind(), tagVal)
			if err != nil {
				panic(fmt.Sprintf("gofi: invalid default %q on field %s: %v", tagVal, f.Name, err))
			}
			return val
		}
	}

	switch true {
	case utils.IsPrimitiveKind(kind):
		val, err := utils.PrimitiveFromStr(kind, tagVal)
		if err != nil {
			if tagVal != "" && f.Tag.Get("spec") == "" {
				panic(fmt.Sprintf("gofi: invalid default %q on field %s: %v", tagVal, f.Name, err))
			}
			if fieldVal != nil {
				return fieldVal
			} else {
				return nil
			}
		}
		return val
	case kind == reflect.Slice && tagVal == "[]":
		return reflect.MakeSlice(reflect.SliceOf(f.Type.Elem()), 0, 0).Interface()
	default:
		return nil
	}
}

// isPromotedEmbed reports whether f is an anonymous (embedded) struct field
// whose children encoding/json would promote into the parent — in which case
// gofi must NOT emit the carrier field itself, only its promoted children
// (which reflect.VisibleFields already returns separately).
//
// An embed WITH an explicit json name is NOT promoted by encoding/json; it is
// treated as a normal nested object and must be emitted as one field.
func isPromotedEmbed(f reflect.StructField) bool {
	if !f.Anonymous {
		return false
	}
	t := f.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem() // encoding/json promotes through embedded *struct
	}
	if t.Kind() != reflect.Struct {
		return false // embedded non-struct (e.g. named scalar) is a real field
	}
	// An explicit, non-empty json name disables promotion.
	if tag, ok := f.Tag.Lookup("json"); ok {
		name := strings.Split(tag, ",")[0]
		if name != "" && name != "-" {
			return false
		}
	}
	return true
}

func getFieldName(sf reflect.StructField) string {
	jsonTags := strings.Split(sf.Tag.Get("json"), ",")
	var name string
	if len(jsonTags) > 0 && jsonTags[0] != "" {
		name = jsonTags[0]
	} else {
		name = sf.Name
	}
	return name
}

func optsMapper(opts []string, fn func(string) any) []any {
	if opts == nil {
		return nil
	}

	ropts := make([]any, 0, len(opts))
	for _, opt := range opts {
		var v any
		if fn != nil {
			v = fn(opt)
		} else {
			v = opt
		}

		ropts = append(ropts, v)
	}
	return ropts
}

func parseTagValue(tag string, typ reflect.Type) string {
	if methodName, found := strings.CutPrefix(tag, "@"); found {
		if v, ok := checkTagReference(methodName, typ); ok {
			return v
		}
	}
	return tag
}

func checkTagReference(methodName string, typ reflect.Type) (string, bool) {
	method := reflect.New(typ).Elem().MethodByName(methodName)
	if method.IsValid() && !method.IsNil() {
		if results := method.Call(nil); len(results) > 0 {
			if v, ok := (results[0].Interface()).(string); ok {
				return v, true
			}
		}
	}
	return "", false
}
