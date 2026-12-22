package gofi

import (
	"encoding/json"
	"fmt"
	"math"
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

	// A schema is usually a pointer to a struct; a struct value or a typed
	// nil pointer describes the same schema.
	var strct = reflect.TypeOf(schema)
	schemaVal := reflect.ValueOf(schema)
	if strct.Kind() == reflect.Pointer {
		strct = strct.Elem()
		if schemaVal.IsNil() {
			schemaVal = reflect.New(strct).Elem()
		} else {
			schemaVal = schemaVal.Elem()
		}
	}

	optsObj := initOpenapiOperationObject()
	sRules := newSchemaRules(strct)

	optsObj.OperationId = info.OperationId
	optsObj.method = info.Method
	optsObj.Summary = info.Summary
	optsObj.urlPath = info.Url
	optsObj.Description = info.Description
	switch n := len(info.ExternalDocs); {
	case n > 1:
		panic(fmt.Sprintf("gofi: Info.ExternalDocs has %d entries; an OpenAPI operation documents one", n))
	case n == 1:
		docs := info.ExternalDocs[0]
		optsObj.ExternalDocs = &docs
	}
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

		obj := schemaVal.FieldByName(sf.Name)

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
						ruleDefs := s.getFieldRuleDefs(rqff, val)
						pruleDefs.attach(name, ruleDefs)
						var required *bool
						if v := ruleDefs.hasRule("required"); v {
							required = &v
						}

						tInfo := s.getTypeInfo(rqff.Type, val, name, ruleDefs)
						mustUseTextSpec(ruleDefs, in, rqff)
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
					ruleDefs := s.getFieldRuleDefs(rqf, val)
					optsObj.bodySchema = s.getTypeInfo(rqf.Type, val, name, ruleDefs)
					optsObj.bodySchema.Nullable = false // a request body of null is rejected
					optsObj.bodyDeclared = true
					ruleDefs.jsonBindMaxDepth = compileJSONBindMaxDepth(ruleDefs)
					// A pointer body stays nil when no body is sent, and a
					// spec body is decoded by its spec, so neither is filled
					// from {}, and a default there doesn't stand in for a
					// required or present property.
					fillable := rqf.Type.Kind() == reflect.Struct && ruleDefs.spec == nil
					ruleDefs.needsBody = propertyNeedsValue(ruleDefs, false)
					ruleDefs.needsJSONBody = propertyNeedsValue(ruleDefs, fillable)
					ruleDefs.fillsEmptyBody = fillable && propertyHasDefault(ruleDefs)
					sRules.setReq(sf.Name, ruleDefs)
				}
			}
		} else if sf.Name == string(schemaWebSocket) {
			if protocol, ok := ExtractWebSocketSchema(schema); ok {
				optsObj.websocketSchema = s.compileWebSocketSchema(protocol)
				sRules.websocket = compileWebSocketContract(protocol, s.opts.customValidatorsOrNil())
			}
		} else if _, ok := statuses[sf.Name]; ok {
			// Header and Cookie parameters of the block are documented together.
			responseParameters := make(openapiParameters, 0, 10)
			for _, rqf := range reflect.VisibleFields(sf.Type) {
				rqn := schemaField(rqf.Name)
				kind := rqf.Type.Kind()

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
						ruleDefs := s.getFieldRuleDefs(rqff, val)
						// Response headers keep the case they are written
						// in; the content type, which picks the serializer,
						// is found by one name, as request headers are.
						key := name
						if rqn == schemaHeaders && strings.EqualFold(name, "content-type") {
							key = "content-type"
						}
						pruleDefs.attach(key, ruleDefs)
						var required *bool
						if v := ruleDefs.hasRule("required"); v {
							required = &v
						}

						tInfo := s.getTypeInfo(rqff.Type, val, name, ruleDefs)
						mustUseTextSpec(ruleDefs, "response header", rqff)
						if rqn == schemaHeaders && !paramReadsFromText(ruleDefs) {
							panic(fmt.Sprintf("gofi: response header field %s of type %s can't be written as text; use a primitive type, time.Time or a custom spec", rqff.Name, rqff.Type))
						}
						responseParameters = append(
							responseParameters,
							newOpenapiParameter(in, name, required, tInfo),
						)
						sRules.setResps(sf.Name, pruleDefs)
					}

				case schemaBody:
					val := getPrimitiveValFromParent(obj, rqf)
					name := getFieldName(rqf)
					ruleDefs := s.getFieldRuleDefs(rqf, val)
					optsObj.responsesSchema[sf.Name] = s.getTypeInfo(rqf.Type, val, name, ruleDefs)
					sRules.setResps(sf.Name, ruleDefs)
				}
			}
			// Every block is a response, including one with nothing in it
			// (NoContent struct{}): it has its status and its description.
			optsObj.responsesParameters[sf.Name] = responseParameters
			if _, ok := sRules.responses[sf.Name]; !ok {
				sRules.responses[sf.Name] = map[string]RuleDef{}
			}
		}
	}

	return compiledSchema{
		specs: optsObj,
		rules: sRules,
	}
}

// getFieldRuleDefs builds a field's rules from its tags.
func (s *serveMux) getFieldRuleDefs(sf reflect.StructField, defVal any) *RuleDef {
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
				if _, ok := s.opts.customSpecs.Find(specID); !ok {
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
					if numericLimitRules[ruleName] {
						if _, err := parseFiniteFloat(optionStr, 64); err != nil || len(options) != 1 {
							panic(fmt.Sprintf("gofi: rule %q in validate tag %q on field %s needs one number, got %q", ruleName, sf.Tag.Get("validate"), sf.Name, optionStr))
						}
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

	rtn := newRuleDef(sf, defStr, defVal, rules, required, present, max, nil, nil, nil)
	rtn.tags = tagList
	if parts, ok := tagList["json"]; ok {
		rtn.skipJSON = len(parts) == 1 && parts[0] == "-"
		rtn.omitEmpty = slices.Contains(parts[1:], "omitempty")
		rtn.omitZero = slices.Contains(parts[1:], "omitzero")
	}
	return rtn
}

// numericLimitRules take one number. A tag that gives them anything else is a
// schema mistake.
var numericLimitRules = map[string]bool{"min": true, "max": true, "len": true, "lt": true, "gt": true, "lte": true, "gte": true}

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

// paramReadsFromText reports whether a compiled path, query or header field can
// be read from its text value.
func paramReadsFromText(r *RuleDef) bool {
	return r.spec != nil || utils.IsPrimitiveKind(r.kind) || r.format == utils.TimeObjectFormat
}

// mustUseTextSpec rejects a param or header field whose spec's JSON form isn't
// text.
func mustUseTextSpec(r *RuleDef, in string, f reflect.StructField) {
	if r.spec != nil && !r.spec.wire.readsText() {
		panic(fmt.Sprintf("gofi: %s field %s can't use spec %q: its JSON form %s isn't text", in, f.Name, r.spec.SpecID(), r.spec.wireType()))
	}
}

// oneOfNumber reads a oneof option of a numeric field in the field's own
// type, panicking when the field can't hold it. Floats are documented as
// written, so a float32's 0.1 stays 0.1.
func oneOfNumber(option, field string, kind reflect.Kind) any {
	var v any
	var err error
	switch bits := kindBits(kind); kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v, err = strconv.ParseInt(option, 10, bits)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v, err = strconv.ParseUint(option, 10, bits)
	default:
		if _, err = parseFiniteFloat(option, bits); err == nil {
			v, err = strconv.ParseFloat(option, 64)
		}
	}
	if err != nil {
		panic(numericOneOfOption(option, field, kind))
	}
	return v
}

// parseFiniteFloat parses text as strconv.ParseFloat does, but also rejects
// NaN and ±Inf, which ParseFloat reads: no JSON document can carry them, and
// as a rule's limit or option no value compares with NaN.
func parseFiniteFloat(text string, bits int) (float64, error) {
	v, err := strconv.ParseFloat(text, bits)
	if err == nil && (math.IsNaN(v) || math.IsInf(v, 0)) {
		err = fmt.Errorf("%q is not a finite number", text)
	}
	return v, err
}

// kindBits is the size in bits of a numeric kind; int and uint count as 64.
func kindBits(kind reflect.Kind) int {
	switch kind {
	case reflect.Int8, reflect.Uint8:
		return 8
	case reflect.Int16, reflect.Uint16:
		return 16
	case reflect.Int32, reflect.Uint32, reflect.Float32:
		return 32
	}
	return 64
}

// numericOneOfOption is the panic for a oneof option a numeric field can't
// hold: one that isn't a number, or is out of the field type's range.
func numericOneOfOption(option, field string, kind reflect.Kind) string {
	if _, err := parseFiniteFloat(option, 64); err == nil {
		return fmt.Sprintf("gofi: invalid oneof option %q on field %s; it must be a number of type %s", option, field, kind)
	}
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
		if v, err := parseFiniteFloat(text, 64); err == nil {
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

	itemSpec := ""
	if tag := ruleDefs.tags["spec"]; len(tag) > 0 {
		if spec, _ := s.opts.customSpecs.Find(tag[0]); specReads(spec, typ) {
			return s.getSpecTypeInfo(spec, typ, value, name, ruleDefs)
		} else if !specReadsItems(spec, typ) {
			panic(fmt.Sprintf("gofi: spec %q is for %s, but field %s is %s", tag[0], spec.valueType(), name, typ))
		}
		itemSpec = tag[0]
	}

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
	properties := make(map[string]openapiSchema)
	requiredProps := make([]string, 0)

	var pRequired bool
	var isTime bool

	if ruleDefs != nil {
		min = ruleDefs.bound("min", "gte")
		max = ruleDefs.bound("max", "lte")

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
	}

	switch kind {
	case reflect.String:
		enum = optsMapper(optStr, nil)
		format = ruleDefs.findRules([]string{"date", "date-time", "password", "byte", "binary", "email", "uuid", "uri", "hostname", "ipv4", "ipv6"}, "")
		typeStr = "string"

	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint8, reflect.Uint16, reflect.Uint32,
		reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		enum = optsMapper(optStr, func(s string) any { return oneOfNumber(s, name, kind) })
		format = "int32"
		if bits := kindBits(kind); bits == 64 {
			format = "int64"
		}
		typeStr = "integer"

	case reflect.Float32, reflect.Float64:
		enum = optsMapper(optStr, func(s string) any { return oneOfNumber(s, name, kind) })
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
		if utils.IsByteSlice(typ) && itemSpec == "" {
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
		if itemSpec != "" {
			_ruleDefs.tags = map[string][]string{"spec": {itemSpec}}
		}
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
		if itemSpec != "" {
			_ruleDefs.tags = map[string][]string{"spec": {itemSpec}}
		}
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

				_ruleDefs := s.getFieldRuleDefs(sf, val)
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

	// A type that decodes itself reads the raw JSON value, whatever its kind.
	if ruleDefs != nil && typ != utils.TimeType && (typ == jsonNumberType || reflect.PointerTo(typ).Implements(jsonUnmarshalerType)) {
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

// specReads reports whether a field of type typ holds a value spec reads: its
// type or a pointer to it.
func specReads(spec CustomSpec, typ reflect.Type) bool {
	want := spec.valueType()
	return typ == want || (typ.Kind() == reflect.Pointer && typ.Elem() == want)
}

// specReadsItems reports whether typ is a list or map that can hold values spec
// reads. Its items are checked when they are compiled.
func specReadsItems(spec CustomSpec, typ reflect.Type) bool {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Slice, reflect.Array:
		// []byte and types that decode themselves are one value, not a list.
		return !utils.IsRawJSON(typ) && (!utils.IsByteSlice(typ) || typ.Elem() == spec.valueType())
	case reflect.Map:
		return !utils.IsRawJSON(typ)
	}
	return false
}

// getSpecTypeInfo compiles a field that a custom spec reads and writes. The spec's
// JSON form decides the document, and the field's tags add to it.
func (s *serveMux) getSpecTypeInfo(spec CustomSpec, typ reflect.Type, value any, name string, ruleDefs *RuleDef) openapiSchema {
	if slices.Contains(s.compilingSpecs, spec.SpecID()) {
		panic(fmt.Sprintf("gofi: spec %q contains itself, which isn't supported", spec.SpecID()))
	}
	s.compilingSpecs = append(s.compilingSpecs, spec.SpecID())
	defer func() { s.compilingSpecs = s.compilingSpecs[:len(s.compilingSpecs)-1] }()

	wire := getItemRuleDef(spec.wireType())
	if layout := ruleDefs.tags["pattern"]; len(layout) > 0 && spec.wireType() == utils.TimeType {
		wire.tags = map[string][]string{"pattern": layout}
	}
	rtn := s.getTypeInfoRecursive(spec.wireType(), nil, name, wire)
	rtn.Nullable = typ.Kind() == reflect.Pointer && !ruleDefs.required && !ruleDefs.present
	rtn.ParentRequired = ruleDefs.required || ruleDefs.present
	ruleDefs.spec = &fieldSpec{CustomSpec: spec, wire: wire}

	if v := spec.Format(); v != "" {
		rtn.Format = v
	}
	if tag := ruleDefs.tags["description"]; len(tag) > 0 {
		rtn.Description = tag[0]
	}
	if tag := ruleDefs.tags["deprecated"]; len(tag) > 0 {
		if v, err := strconv.ParseBool(tag[0]); err == nil && v {
			rtn.Deprecated = &v
		}
	}
	if tag := ruleDefs.tags["pattern"]; len(tag) > 0 && spec.wireType() != utils.TimeType {
		rtn.Pattern = tag[0]
	}
	if tag := ruleDefs.tags["example"]; len(tag) > 0 {
		switch rtn.Type {
		case "object", "array":
			rtn.Example = jsonExample(tag[0], name, rtn.Type)
		default:
			rtn.Example = specExample(rtn.Type, tag[0])
		}
	}

	// The field's rules check the decoded value. They describe what the client
	// sends only when that is one value too.
	if wire.readsText() {
		if options := ruleDefs.ruleOptions("oneof"); options != nil {
			rtn.Enum = optsMapper(options, func(option string) any { return specExample(rtn.Type, option) })
		}
		rtn.setBounds(ruleDefs.bound("min", "gte"), ruleDefs.bound("max", "lte"), wire.format == utils.TimeObjectFormat)
	}

	s.setSpecDefault(value, ruleDefs, &rtn)
	return rtn
}

// setSpecDefault decodes a spec field's default tag. One that doesn't decode is a
// schema mistake, so it fails here rather than on every request.
func (s *serveMux) setSpecDefault(value any, ruleDefs *RuleDef, doc *openapiSchema) {
	spec := ruleDefs.spec
	if ruleDefs.defStr == "" {
		// A value set on the schema itself is already decoded.
		ruleDefs.defVal = nil
		if v := reflect.ValueOf(value); v.IsValid() && specReads(spec, v.Type()) {
			if v.Type() != spec.valueType() {
				v = v.Elem()
			}
			if encoded, err := spec.encodeValue(v.Interface()); err == nil {
				ruleDefs.defVal = v.Interface()
				ruleDefs.spec.defVal = v.Interface()
				doc.Default = encoded
			}
		}
		return
	}

	if !ruleDefs.spec.wire.readsText() {
		panic(fmt.Sprintf("gofi: default tag on field %s isn't supported, because the JSON form of spec %q isn't text", ruleDefs.fieldName, spec.SpecID()))
	}
	decoded, err := ruleDefs.decodeSpecText(ruleDefs.defStr)
	if err != nil {
		panic(fmt.Sprintf("gofi: invalid default %q for spec %q on field %s: %v", ruleDefs.defStr, spec.SpecID(), ruleDefs.fieldName, err))
	}
	ruleDefs.defVal = ruleDefs.defStr
	ruleDefs.spec.defVal = decoded
	doc.Default = specExample(doc.Type, ruleDefs.defStr)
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
		if kind == reflect.String && tagVal == "" {
			return nil // no default tag, so no default
		}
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

// checkTagReference calls typ's method methodName for a tag's value. Only a
// method that takes no arguments is called; with any other, or none, the tag
// is read as written.
func checkTagReference(methodName string, typ reflect.Type) (string, bool) {
	method := reflect.New(typ).Elem().MethodByName(methodName)
	if method.IsValid() && !method.IsNil() && method.Type().NumIn() == 0 {
		if results := method.Call(nil); len(results) > 0 {
			if v, ok := (results[0].Interface()).(string); ok {
				return v, true
			}
		}
	}
	return "", false
}
