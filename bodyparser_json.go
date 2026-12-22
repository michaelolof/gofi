package gofi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/michaelolof/gofi/cont"
	"github.com/michaelolof/gofi/utils"
	"github.com/valyala/fastjson"
)

type JSONBodyParser struct {
	MaxRequestSize int64
	MaxDepth       int
	MaintainOrder  bool
}

// jsonRequestOptions is the value-based walker state used by the JSON parser.
// RequestOptions keeps its pointer-based Body field for compatibility with
// custom body parsers, but the recursive JSON hot path must not take the
// address of a new reflect.Value for every visited field.
type jsonRequestOptions struct {
	SchemaRules *RuleDef
	ShouldBind  bool
	Context     ParserContext
	Body        reflect.Value
	HasBody     bool
}

type requestPathSegment struct {
	name    string
	index   int
	isIndex bool
}

// requestPath is shared by every recursive walker frame. Successful requests
// only push and pop segments; a string is materialized when an error is built.
type requestPath struct {
	segments []requestPathSegment
}

func (p *requestPath) pushField(name string) {
	p.segments = append(p.segments, requestPathSegment{name: name})
}

func (p *requestPath) pushIndex(index int) {
	p.segments = append(p.segments, requestPathSegment{index: index, isIndex: true})
}

func (p *requestPath) pop() {
	last := len(p.segments) - 1
	p.segments[last] = requestPathSegment{}
	p.segments = p.segments[:last]
}

func (p *requestPath) String() string {
	if p == nil || len(p.segments) == 0 {
		return ""
	}

	var builder strings.Builder
	for i, segment := range p.segments {
		if i > 0 {
			builder.WriteByte('.')
		}
		if segment.isIndex {
			builder.WriteString(strconv.Itoa(segment.index))
		} else {
			builder.WriteString(segment.name)
		}
	}
	return builder.String()
}

var jsonBodyPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

func getJSONBuffer() *bytes.Buffer {
	buf := jsonBodyPool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

// putJSONBuffer returns buf to the pool unless one large body grew it past
// 1 MiB, so the pool does not pin peak-sized buffers.
func putJSONBuffer(buf *bytes.Buffer) {
	if buf.Cap() <= 1<<20 {
		jsonBodyPool.Put(buf)
	}
}

func (j *JSONBodyParser) Match(contentType string) bool {
	return jsonMediaType(contentType)
}

// jsonMediaType reports whether contentType is JSON: application/json, or a
// +json media type.
func jsonMediaType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}

	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// errBodyRequired is the error for an empty body that a property of the
// schema needs.
func errBodyRequired() error {
	return newErrReport(RequestErr, schemaBody, "", "required", errors.New("request body is required"))
}

func (j *JSONBodyParser) ValidateAndDecodeRequest(body io.ReadCloser, opts RequestOptions) error {
	bsMax := j.MaxRequestSize
	if bsMax == 0 {
		bsMax = requestBodyLimit(opts.Context, 1<<20)
	}

	buf := getJSONBuffer()
	defer putJSONBuffer(buf)

	// Reject, rather than truncate, bodies over the limit.
	err := LimitBody(buf, body, bsMax)
	bs := buf.Bytes()

	var tooLarge *HTTPError
	if errors.As(err, &tooLarge) {
		return err
	} else if err != nil {
		return newErrReport(RequestErr, schemaBody, "", "reader", err)
	} else if len(bs) == 0 && opts.SchemaRules != nil && opts.SchemaRules.bodyRequired(true) {
		return errBodyRequired()
	} else if len(bs) == 0 {
		if opts.SchemaRules == nil || !opts.SchemaRules.fillsEmptyBody {
			return nil
		}
		// An empty body is decoded as {}, which fills defaults.
		bs = []byte("{}")
	}

	// Use empty rules if nil (shouldn't happen if properly initialized)
	if opts.SchemaRules == nil {
		// fallback or error? Assuming initialized.
		return errors.New("SchemaRules is nil")
	}

	// The compiled schema already identifies primitive bodies. Structured JSON
	// must not stringify the entire payload only to rediscover its schema kind.
	// A custom spec decodes the value itself, so it takes the JSON path below.
	if utils.IsPrimitiveKind(opts.SchemaRules.kind) && opts.SchemaRules.spec == nil {
		val, err := utils.PrimitiveFromStr(opts.SchemaRules.kind, string(bs))
		if err != nil {
			return newErrReport(RequestErr, schemaBody, "", "encoder", err)
		}

		if err := runValidation(val, RequestErr, schemaBody, "", opts.SchemaRules.rules); err != nil {
			return err
		}

		if opts.ShouldBind && opts.Body != nil {
			if len(opts.SchemaRules.accessor.index) > 1 && !requestFieldParentsReady(*opts.Body, opts.SchemaRules.accessor.index) {
				return newErrReport(RequestErr, schemaBody, "", "binding", fmt.Errorf("field index %v traverses a nil or invalid parent", opts.SchemaRules.accessor.index))
			}
			sf := requestCompiledField(*opts.Body, opts.SchemaRules.accessor.index)
			switch sf.Kind() {
			case reflect.Pointer:
				sfp := reflect.New(sf.Type().Elem())
				sfp.Elem().Set(reflect.ValueOf(val).Convert(sf.Type().Elem()))
				sf.Set(sfp)
			default:
				sf.Set(reflect.ValueOf(val).Convert(sf.Type()))
			}
		}

		return nil
	}

	// Handle non primitives with FastJSON
	p := opts.Context.getParser()

	pv, err := p.ParseBytes(bs)
	if err != nil {
		return newErrReport(RequestErr, schemaBody, "", "parser", err)
	}
	if err := checkJSONStructure(pv, requestLimits(opts.Context)); err != nil {
		return err
	}

	walkOpts := jsonRequestOptions{
		SchemaRules: opts.SchemaRules,
		ShouldBind:  opts.ShouldBind,
		Context:     opts.Context,
	}
	if opts.ShouldBind && opts.Body != nil {
		if len(opts.SchemaRules.accessor.index) > 1 && !requestFieldParentsReady(*opts.Body, opts.SchemaRules.accessor.index) {
			return newErrReport(RequestErr, schemaBody, "", "binding", fmt.Errorf("field index %v traverses a nil or invalid parent", opts.SchemaRules.accessor.index))
		}
		walkOpts.Body = requestCompiledField(*opts.Body, opts.SchemaRules.accessor.index)
		walkOpts.HasBody = true
	}

	// Schemas identified as a common, safe shape at registration time can bind
	// directly from fastjson nodes without the generic walker's interface
	// conversions and per-node feature checks. A mismatch falls back to the
	// generic walker so supported values and errors remain unchanged.
	jsonBindMaxDepth := opts.SchemaRules.jsonBindMaxDepth
	if walkOpts.ShouldBind && walkOpts.HasBody && jsonBindMaxDepth > 0 {
		maxDepth := j.MaxDepth
		if maxDepth == 0 {
			maxDepth = 100
		}
		if int(jsonBindMaxDepth) <= maxDepth {
			if bindCompiledJSONNode(opts.SchemaRules, pv, walkOpts.Body) {
				return nil
			}
			walkOpts.Body.SetZero()
		}
	}

	var path requestPath
	status, err := j.walkStruct(pv, schemaBody, walkOpts, &path)
	if err != nil {
		return err
	}

	if status != nil && *status == walkFinished {
		return nil
	} else {
		return newErrReport(RequestErr, schemaBody, "", "parser", errors.New("couldn't parse request body"))
	}
}

func (j *JSONBodyParser) ValidateAndEncodeResponse(obj any, opts ResponseOptions) ([]byte, error) {
	buf := getJSONBuffer()
	defer putJSONBuffer(buf)
	if err := j.encodeResponse(buf, opts); err != nil {
		return nil, err
	}
	return bytes.Clone(buf.Bytes()), nil
}

// encodeResponse validates and encodes opts.Body into buf.
func (j *JSONBodyParser) encodeResponse(buf *bytes.Buffer, opts ResponseOptions) error {
	body := opts.Body
	if body.Kind() == reflect.Pointer {
		body = body.Elem()
	}

	if opts.SchemaRules != nil && (opts.SchemaRules.required || opts.SchemaRules.present) && !body.IsValid() {
		return newErrReport(ResponseErr, schemaBody, "", "required", errors.New("value is required for body"))
	}

	// A nil pointer body is JSON null, the same as a nil pointer field.
	if !body.IsValid() {
		buf.WriteString("null")
		return nil
	}

	// A spec checks the payload's type itself.
	if opts.SchemaRules != nil && opts.SchemaRules.spec == nil && opts.SchemaRules.kind != body.Kind() {
		return newErrReport(ResponseErr, schemaBody, "", "typeMismatch", errors.New("body schema and payload mismatch"))
	}

	e := jsonEncoder{buf: buf}
	if err := e.encode(opts.Body, opts.SchemaRules, false); err != nil {
		return newErrReport(ResponseErr, schemaBody, "", "encoder", err)
	}
	return nil
}

func (j *JSONBodyParser) walkStruct(node *fastjson.Value, schemaField schemaField, opts jsonRequestOptions, path *requestPath) (*walkFinishStatus, error) {
	maxDepth := j.MaxDepth
	if maxDepth == 0 {
		maxDepth = 100
	}
	if len(path.segments) > maxDepth {
		return nil, newErrReport(RequestErr, schemaField, path.String(), "depth", errors.New("max recursion depth exceeded"))
	}

	// A custom spec's JSON form decides how the value is read, not the field's kind.
	isSpec := opts.SchemaRules.spec != nil

	var val any
	var err error
	if isSpec {
		val = cont.EOF
		if node != nil && node.Type() != fastjson.TypeNull {
			val = node
		}
	} else if opts.SchemaRules.format == utils.RawJSONFormat && node != nil && node.Type() != fastjson.TypeNull {
		val = node.MarshalTo(nil)
	} else {
		val, err = cont.GetNodeByKind(node, opts.SchemaRules.kind, opts.SchemaRules.format)
	}
	if err != nil {
		return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", err)
	}

	// fromDefault records that a missing or null value was replaced by the
	// field's default, so there is no JSON value left to walk.
	fromDefault := false
	if (val == nil || val == cont.EOF) && opts.SchemaRules.defVal != nil {
		val = opts.SchemaRules.defVal
		fromDefault = true
	} else if val == cont.EOF {
		val = nil
	}

	if !opts.SchemaRules.required && !opts.SchemaRules.present && val == nil {
		return nil, nil
	}

	// Missing required or present values must fail before walking their shape.
	// In particular, calling Array, Object, or Get on a nil fastjson node can
	// panic. Only presence rules are meaningful for a missing value; running
	// length rules such as min/max against nil would panic in the validator.
	if val == nil {
		if rule, err := checkPresence(opts.SchemaRules.rules); err != nil {
			return nil, newErrReport(RequestErr, schemaField, path.String(), rule, err)
		}
		return &walkFinished, nil
	}

	// A spec field allocates only once Decode has returned a value.
	if opts.ShouldBind && opts.HasBody && opts.Body.Kind() == reflect.Pointer && !isSpec {
		opts.Body.Set(reflect.New(opts.Body.Type().Elem()))
	}

	if opts.SchemaRules.format == utils.TimeObjectFormat || opts.SchemaRules.format == utils.CookieObjectFormat {
		if err := runValidationLazy(val, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
			return nil, err
		}

		if opts.ShouldBind && opts.HasBody {
			if err = j.decodeFieldValue(opts.Body, val, opts.SchemaRules.pattern); err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
			}
		}

		return &walkFinished, nil
	}

	if isSpec {
		var decoded any
		switch {
		case !fromDefault:
			decoded, err = j.decodeSpecNode(node, schemaField, opts, path)
		case opts.SchemaRules.defStr != "":
			// Decoded again for each request, which then owns the value.
			if decoded, err = opts.SchemaRules.decodeSpecText(opts.SchemaRules.defStr); err != nil {
				err = newErrReport(RequestErr, schemaField, path.String(), "typeCast", err)
			}
		default:
			decoded = opts.SchemaRules.spec.defVal
		}
		if err != nil {
			return nil, err
		}

		// nil means the spec found no value: the field stays unset.
		if decoded == nil {
			if rule, err := checkPresence(opts.SchemaRules.rules); err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), rule, err)
			}
			return &walkFinished, nil
		}

		if err := runValidationLazy(decoded, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
			return nil, err
		}

		if opts.ShouldBind && opts.HasBody {
			bindSpecValue(opts.Body, decoded)
		}

		return &walkFinished, nil
	}

	// json.RawMessage / json.Marshaler → verbatim JSON binding
	if opts.SchemaRules.format == utils.RawJSONFormat {
		raw, ok := val.([]byte)
		if !ok {
			return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", errors.New("expected raw JSON bytes"))
		}

		// A type that decodes itself is validated as the value it decodes to.
		var checked any = raw
		var decoded reflect.Value
		if t := selfDecodingType(opts.SchemaRules.typ); t != nil {
			decoded = reflect.New(t).Elem()
			if err := j.decodeRawJSONField(decoded, raw); err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
			}
			checked = decoded.Interface()
		}

		if err := runValidationLazy(checked, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
			return nil, err
		}

		if opts.ShouldBind && opts.HasBody {
			if decoded.IsValid() {
				target := opts.Body
				if target.Kind() == reflect.Pointer {
					target = target.Elem()
				}
				target.Set(decoded)
				return &walkFinished, nil
			}
			if err := j.decodeRawJSONField(opts.Body, raw); err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
			}
		}

		return &walkFinished, nil
	}

	// []byte (no custom marshaler) → base64 string binding
	if opts.SchemaRules.format == utils.ByteFormat {
		raw, ok := val.([]byte)
		if !ok {
			return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", errors.New("expected raw JSON bytes"))
		}

		decoded, err := decodeBase64Field(raw)
		if err != nil {
			return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
		}

		if err := checkByteArrayLen(opts.SchemaRules.typ, decoded); err != nil {
			return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
		}

		if err := runValidationLazy(decoded, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
			return nil, err
		}

		if opts.ShouldBind && opts.HasBody {
			bindDecodedBytes(opts.Body, decoded)
		}

		return &walkFinished, nil
	}

	// A list that was left out or sent as null takes its default. The list
	// branches below read the JSON array, so the default is checked and bound
	// here instead. The default is an empty slice with no capacity, so requests
	// can share it: an append always allocates a new array.
	if fromDefault && (opts.SchemaRules.kind == reflect.Slice || opts.SchemaRules.kind == reflect.Array) {
		if err := runValidationLazy(val, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
			return nil, err
		}
		if opts.ShouldBind && opts.HasBody {
			target := opts.Body
			if target.Kind() == reflect.Pointer {
				target = target.Elem()
			}
			if def := opts.SchemaRules.defaultValue(target.Type()); def.IsValid() {
				target.Set(def)
			}
		}
		return &walkFinished, nil
	}

	switch opts.SchemaRules.kind {
	case reflect.Struct:
		if node != nil && node.Type() != fastjson.TypeObject {
			return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", fmt.Errorf("expected a JSON object, got %s", node.Type()))
		}
		// Fast path: use pre-ordered props slice when available
		if len(opts.SchemaRules.orderedProps) > 0 {
			for _, childDef := range opts.SchemaRules.orderedProps {
				path.pushField(childDef.field)
				childNode := node.Get(childDef.field)
				var childStruct reflect.Value
				if opts.ShouldBind && opts.HasBody {
					indexNeedsValue := len(childDef.accessor.index) > 1
					if !indexNeedsValue || childNode != nil || childDef.defVal != nil {
						if indexNeedsValue && !requestFieldParentsReady(opts.Body, childDef.accessor.index) {
							errPath := path.String()
							path.pop()
							return nil, newErrReport(RequestErr, schemaField, errPath, "binding", fmt.Errorf("field index %v traverses a nil or invalid parent", childDef.accessor.index))
						}
						childStruct = requestCompiledField(opts.Body, childDef.accessor.index)
					}
				}
				childOpts := j.getFieldOptions(opts, childStruct, childDef)
				_, err := j.walkStruct(childNode, schemaBody, childOpts, path)
				path.pop()
				if err != nil {
					return nil, err
				}
			}
		} else if j.MaintainOrder && opts.SchemaRules.typ != nil {
			for _, field := range reflect.VisibleFields(opts.SchemaRules.typ) {
				if isPromotedEmbed(field) {
					continue
				}
				jsonTags := strings.Split(field.Tag.Get("json"), ",")
				var name string
				if len(jsonTags) > 0 && jsonTags[0] != "" {
					name = jsonTags[0]
				} else {
					name = field.Name
				}
				childDef, ok := opts.SchemaRules.properties[name]
				if !ok {
					continue
				}
				path.pushField(name)
				childNode := node.Get(name)
				var childStruct reflect.Value
				if opts.ShouldBind && opts.HasBody {
					indexNeedsValue := len(childDef.accessor.index) > 1
					if !indexNeedsValue || childNode != nil || childDef.defVal != nil {
						if indexNeedsValue && !requestFieldParentsReady(opts.Body, childDef.accessor.index) {
							errPath := path.String()
							path.pop()
							return nil, newErrReport(RequestErr, schemaField, errPath, "binding", fmt.Errorf("field index %v traverses a nil or invalid parent", childDef.accessor.index))
						}
						childStruct = requestCompiledField(opts.Body, childDef.accessor.index)
					}
				}
				childOpts := j.getFieldOptions(opts, childStruct, childDef)
				_, err := j.walkStruct(childNode, schemaBody, childOpts, path)
				path.pop()
				if err != nil {
					return nil, err
				}
			}
		} else {
			for childKey, childDef := range opts.SchemaRules.properties {
				path.pushField(childKey)
				childNode := node.Get(childKey)
				var childStruct reflect.Value
				if opts.ShouldBind && opts.HasBody {
					indexNeedsValue := len(childDef.accessor.index) > 1
					if !indexNeedsValue || childNode != nil || childDef.defVal != nil {
						if indexNeedsValue && !requestFieldParentsReady(opts.Body, childDef.accessor.index) {
							errPath := path.String()
							path.pop()
							return nil, newErrReport(RequestErr, schemaField, errPath, "binding", fmt.Errorf("field index %v traverses a nil or invalid parent", childDef.accessor.index))
						}
						childStruct = requestCompiledField(opts.Body, childDef.accessor.index)
					}
				}
				childOpts := j.getFieldOptions(opts, childStruct, childDef)
				_, err := j.walkStruct(childNode, schemaBody, childOpts, path)
				path.pop()
				if err != nil {
					return nil, err
				}
			}
		}

		return &walkFinished, nil

	case reflect.Map:
		if opts.SchemaRules.additionalProperties == nil {
			return &walkFinished, nil
		}

		obj, err := node.Object()
		if err != nil {
			return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", err)
		}

		if opts.ShouldBind && opts.HasBody {
			opts.Body.Set(reflect.MakeMap(opts.Body.Type()))
		}

		var mapErr error
		obj.Visit(func(key []byte, v *fastjson.Value) {
			// Visit has no early exit: once an entry fails, skip the rest
			// so the first failure is the one reported.
			if mapErr != nil {
				return
			}
			var cstrct reflect.Value
			if opts.ShouldBind && opts.HasBody {
				cstrct = reflect.New(opts.Body.Type().Elem()).Elem()
			}

			ckey := string(key)
			path.pushField(ckey)
			if nullSpecItem(v, opts.SchemaRules.additionalProperties) {
				mapErr = newErrReport(RequestErr, schemaField, path.String(), "typeMismatch", errNullItem)
				path.pop()
				return
			}
			copts := j.getFieldOptions(opts, cstrct, opts.SchemaRules.additionalProperties)
			_, err := j.walkStruct(v, schemaBody, copts, path)
			path.pop()
			if err != nil {
				mapErr = err
				return
			}

			if opts.ShouldBind && opts.HasBody {
				opts.Body.SetMapIndex(reflect.ValueOf(ckey).Convert(opts.Body.Type().Key()), cstrct)
			}

		})

		if mapErr != nil {
			return nil, mapErr
		}

		// Map rules such as min, max and not_empty judge the number of
		// entries. A validation-only request has no map, so it passes a
		// stand-in of the same length.
		if len(opts.SchemaRules.rules) > 0 {
			var mapVal any
			if opts.ShouldBind && opts.HasBody {
				mapVal = opts.Body.Interface()
			} else {
				mapVal = make([]struct{}, obj.Len())
			}
			if err := runValidationLazy(mapVal, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
				return nil, err
			}
		}

		return &walkFinished, nil

	case reflect.Slice, reflect.Array:
		rules := opts.SchemaRules

		switch true {
		case utils.IsPrimitiveKind(opts.SchemaRules.item.kind) && opts.SchemaRules.item.format != utils.RawJSONFormat && opts.SchemaRules.item.spec == nil:
			// Handle array of primitive values
			arrNodes, err := node.Array()
			if err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", err)
			}
			if err := rejectNullElements(arrNodes, rules.item, schemaField, path); err != nil {
				return nil, err
			}
			arr, err := cont.GetPrimitiveArrValsFromNode(arrNodes, rules.item.kind, rules.format, len(arrNodes))
			if err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", err)
			}
			if err := runValidationLazy(arr, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
				return nil, err
			}

			if opts.ShouldBind && opts.HasBody {
				if err = j.decodeFieldValue(opts.Body, arr, ""); err != nil {
					return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
				}
			}

			return &walkFinished, nil

		case utils.NotPrimitiveKind(opts.SchemaRules.item.kind) || opts.SchemaRules.item.format == utils.RawJSONFormat || opts.SchemaRules.item.spec != nil:
			// Handle array of Non primitives
			arrNodes, err := node.Array()
			if err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", err)
			}
			if err := rejectNullElements(arrNodes, rules.item, schemaField, path); err != nil {
				return nil, err
			}

			if len(arrNodes) == 0 && rules.required && !rules.present {
				path.pushIndex(0)
				errPath := path.String()
				path.pop()
				return nil, newErrReport(RequestErr, schemaField, errPath, "required", errors.New("value must not be empty"))
			}
			// Reject oversized input before reserving destination memory. The
			// limit is compiled once with the schema, so successful requests do
			// not pay for a second validator call or a temporary destination.
			if rules.max != nil && float64(len(arrNodes)) > *rules.max {
				for _, rule := range rules.rules {
					if rule.rule == "max" || rule.rule == "lte" {
						return nil, newErrReport(RequestErr, schemaField, path.String(), rule.rule, fmt.Errorf("value must be equal or lesser than maximum limit of %f", *rules.max))
					}
				}
			}

			var collection reflect.Value
			var collectionType reflect.Type
			if opts.ShouldBind && opts.HasBody {
				collectionType = opts.Body.Type()
				if collectionType.Kind() == reflect.Pointer {
					collectionType = collectionType.Elem()
				}
				if collectionType.Kind() == reflect.Array {
					collection = reflect.New(collectionType).Elem()
				} else {
					collection = reflect.MakeSlice(collectionType, len(arrNodes), len(arrNodes))
				}
			}

			for i, childNode := range arrNodes {
				var istrct reflect.Value
				if opts.ShouldBind && opts.HasBody {
					if i < collection.Len() {
						istrct = collection.Index(i)
					} else {
						// Fixed arrays ignore excess decoded values, but retain the
						// previous conversion and validation behavior for those items.
						istrct = reflect.New(collectionType.Elem()).Elem()
					}
				}

				path.pushIndex(i)
				fopts := j.getFieldOptions(opts, istrct, rules.item)
				_, err := j.walkStruct(childNode, schemaBody, fopts, path)
				path.pop()
				if err != nil {
					return nil, err
				}
			}

			// Validate collection-level rules without allocating the destination
			// slice when this is a validation-only request. Validators for slice
			// and array rules inspect collection length/presence, both of which are
			// represented by arrNodes.
			var sliceVal any = arrNodes
			if opts.ShouldBind && opts.HasBody {
				sliceVal = collection.Interface()
			}
			if err := runValidationLazy(sliceVal, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
				return nil, err
			}

			if opts.ShouldBind && opts.HasBody {
				if opts.Body.Kind() == reflect.Pointer {
					opts.Body.Elem().Set(collection)
				} else {
					opts.Body.Set(collection)
				}
			}

			return &walkFinished, nil
		}

	case reflect.Interface:
		v, err := cont.GetAnyValueFromNode(node)
		if err != nil {
			return nil, newErrReport(RequestErr, schemaField, path.String(), "parser", err)
		}

		if err := runValidationLazy(v, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
			return nil, err
		}

		if opts.ShouldBind && opts.HasBody {
			if err = j.decodeFieldValue(opts.Body, v, ""); err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
			}
		}

		return &walkFinished, nil

	default:
		if err := runValidationLazy(val, RequestErr, schemaField, path, opts.SchemaRules.rules); err != nil {
			return nil, err
		}

		if opts.ShouldBind && opts.HasBody {
			if err = j.decodeFieldValue(opts.Body, val, opts.SchemaRules.pattern); err != nil {
				return nil, newErrReport(RequestErr, schemaField, path.String(), "decode", err)
			}
		}

		return &walkFinished, nil
	}

	return &walkFinished, nil
}

var errNullItem = errors.New("a null element isn't allowed here; use a pointer element type to accept null")

// nullSpecItem reports whether a list or map item is a null that its spec has no
// value for. A pointer item can hold it, and stays nil.
func nullSpecItem(node *fastjson.Value, item *RuleDef) bool {
	return item.spec != nil && node.Type() == fastjson.TypeNull && item.typ.Kind() != reflect.Pointer
}

// rejectNullElements fails an array of a primitive kind or of spec values that
// holds a null, which has no value to bind. A pointer element can hold it, and
// stays nil.
func rejectNullElements(nodes []*fastjson.Value, item *RuleDef, field schemaField, path *requestPath) error {
	if (!utils.IsPrimitiveKind(item.kind) && item.spec == nil) || (item.typ != nil && item.typ.Kind() == reflect.Pointer) {
		return nil
	}
	for i, node := range nodes {
		if node.Type() == fastjson.TypeNull {
			path.pushIndex(i)
			errPath := path.String()
			path.pop()
			return newErrReport(RequestErr, field, errPath, "typeMismatch", errNullItem)
		}
	}
	return nil
}

// selfDecodingType returns t without its pointer if it decodes itself into a
// value validators can read. Raw JSON bytes such as json.RawMessage return nil.
func selfDecodingType(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return nil
	}
	return t
}

// checkByteArrayLen rejects decoded base64 that doesn't fill a [N]byte field.
func checkByteArrayLen(t reflect.Type, decoded []byte) error {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Array && t.Len() != len(decoded) {
		return fmt.Errorf("expected %d bytes, got %d", t.Len(), len(decoded))
	}
	return nil
}

// bindDecodedBytes stores decoded base64 in a []byte or [N]byte field, or a
// pointer to one. The caller has checked an array's length.
func bindDecodedBytes(field reflect.Value, decoded []byte) {
	target := field
	if field.Kind() == reflect.Pointer {
		ptr := reflect.New(field.Type().Elem())
		field.Set(ptr)
		target = ptr.Elem()
	}
	src := reflect.ValueOf(decoded)
	if target.Kind() == reflect.Slice {
		if src.Type().AssignableTo(target.Type()) {
			target.Set(src)
			return
		}
		target.Set(reflect.MakeSlice(target.Type(), len(decoded), len(decoded)))
	}
	for i, b := range decoded {
		target.Index(i).SetUint(uint64(b))
	}
}

// bindSpecValue stores a custom spec's decoded value in field, which is of the
// spec's type or a pointer to it. Registration checked that.
func bindSpecValue(field reflect.Value, decoded any) {
	v := reflect.ValueOf(decoded)
	if v.Type().AssignableTo(field.Type()) {
		field.Set(v)
		return
	}
	ptr := reflect.New(field.Type().Elem())
	ptr.Elem().Set(v)
	field.Set(ptr)
}

func (j *JSONBodyParser) decodeFieldValue(field reflect.Value, val any, timeLayout string) error {
	if val == nil {
		return nil
	}

	// Fast path: if the value is raw JSON bytes and the field implements json.Unmarshaler,
	// delegate to it (covers json.RawMessage and custom marshaler types in collections).
	if raw, ok := val.([]byte); ok && field.CanAddr() {
		if u, ok2 := field.Addr().Interface().(json.Unmarshaler); ok2 {
			return u.UnmarshalJSON(raw)
		}
	}

	switch field.Kind() {
	case reflect.Pointer:
		// *time.Time → parse string into time using the provided layout
		if field.Type().Elem() == utils.TimeType {
			if s, ok := val.(string); ok {
				t, err := parseTime(s, timeLayout)
				if err != nil {
					return err
				}
				field.Set(reflect.ValueOf(&t))
				return nil
			}
		}
		switch field.Type().Elem().Kind() {
		case reflect.Slice, reflect.Array:
			if v, ok := val.([]any); ok {
				collection := reflect.New(field.Type().Elem())
				if err := bindCollectionValues(collection.Elem(), v); err != nil {
					return err
				}
				field.Set(collection)
				return nil
			} else {
				return fmt.Errorf("type mismatch. expected array value got %T", val)
			}
		default:
			ptype := reflect.New(field.Type().Elem())
			if err := setConvertedReflectValue(ptype.Elem(), val); err != nil {
				return err
			}
			field.Set(ptype)
			return nil
		}
	case reflect.Slice, reflect.Array:
		if v, ok := val.([]any); ok {
			return bindCollectionValues(field, v)
		} else {
			return fmt.Errorf("type mismatch. expected array value got %T", val)
		}
	default:
		if field.Type() == utils.TimeType {
			if s, ok := val.(string); ok {
				t, err := parseTime(s, timeLayout)
				if err != nil {
					return err
				}
				field.Set(reflect.ValueOf(t))
				return nil
			}
		}

		return setConvertedReflectValue(field, val)
	}
}

func bindCollectionValues(field reflect.Value, values []any) error {
	collection := field
	if field.Kind() == reflect.Slice {
		collection = reflect.MakeSlice(field.Type(), len(values), len(values))
	}

	for i, item := range values {
		// A null element stays nil. rejectNullElements only lets one through to a pointer.
		if item == nil {
			continue
		}
		var elem reflect.Value
		if i < collection.Len() {
			elem = collection.Index(i)
		} else {
			// Preserve fixed-array behavior: excess values are ignored after
			// undergoing the same conversion checks as in-range values.
			elem = reflect.New(collection.Type().Elem()).Elem()
		}

		if elem.Kind() == reflect.Pointer {
			value := reflect.New(elem.Type().Elem())
			if err := bindValOnElem(value.Elem(), item); err != nil {
				return err
			}
			if i < collection.Len() {
				elem.Set(value)
			}
		} else if err := bindValOnElem(elem, item); err != nil {
			return err
		}
	}

	if field.Kind() == reflect.Slice {
		field.Set(collection)
	}
	return nil
}

// decodeRawJSONField binds raw JSON bytes into a field, supporting json.RawMessage
// and other types implementing json.Unmarshaler.
func (j *JSONBodyParser) decodeRawJSONField(field reflect.Value, raw []byte) error {
	if number := field; number.Type() == jsonNumberType || (number.Kind() == reflect.Pointer && number.Type().Elem() == jsonNumberType) {
		text := strings.Trim(string(raw), `"`)
		if !isJSONScalar(text, "number") {
			return fmt.Errorf("%q is not a number", text)
		}
		if number.Kind() == reflect.Pointer {
			number = number.Elem()
		}
		number.SetString(text)
		return nil
	}
	// Try json.Unmarshaler on the addressable value (covers non-pointer json.RawMessage)
	if field.CanAddr() {
		if u, ok := field.Addr().Interface().(json.Unmarshaler); ok {
			return u.UnmarshalJSON(raw)
		}
	}
	// For pointer fields that implement json.Unmarshaler (e.g. *json.RawMessage passed directly)
	if field.Kind() == reflect.Pointer {
		// Allocate if nil
		if field.IsNil() {
			elemType := field.Type().Elem()
			// Check if *Elem implements json.Unmarshaler
			if reflect.PointerTo(elemType).Implements(reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()) {
				field.Set(reflect.New(elemType))
			}
		}
		if !field.IsNil() {
			if u, ok := field.Interface().(json.Unmarshaler); ok {
				return u.UnmarshalJSON(raw)
			}
		}
	}
	// Fallback: assign raw bytes directly for []byte-compatible fields
	if field.Kind() == reflect.Slice && field.Type().Elem().Kind() == reflect.Uint8 {
		field.Set(reflect.ValueOf(raw))
		return nil
	}
	return fmt.Errorf("cannot bind raw JSON to field of type %s", field.Type())
}

// decodeBase64Field decodes a base64-encoded JSON string value into raw bytes.
func decodeBase64Field(raw []byte) ([]byte, error) {
	// raw is the JSON representation, e.g. "SGVsbG8=" (with quotes)
	s := string(raw)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	} else {
		return nil, fmt.Errorf("expected base64-encoded JSON string, got %s", s)
	}
	return base64.StdEncoding.DecodeString(s)
}

// parseTime parses a time string using the provided layout.
// When layout is non-empty it tries that first, then falls back to RFC3339 and RFC3339Nano.
// This mirrors the encode side which uses rules.pattern for time.Format.
func parseTime(s string, layout string) (time.Time, error) {
	if layout != "" {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339Nano, s)
}

func requestFieldParentsReady(parent reflect.Value, index []int) bool {
	if !parent.IsValid() || len(index) == 0 {
		return false
	}
	for parent.Kind() == reflect.Pointer {
		if parent.IsNil() {
			return false
		}
		parent = parent.Elem()
	}
	if parent.Kind() != reflect.Struct {
		return false
	}
	for _, fieldIndex := range index[:len(index)-1] {
		if parent.Kind() != reflect.Struct || fieldIndex < 0 || fieldIndex >= parent.NumField() {
			return false
		}
		parent = parent.Field(fieldIndex)
		if parent.Kind() == reflect.Pointer {
			if parent.IsNil() {
				if !parent.CanSet() {
					return false
				}
				parent.Set(reflect.New(parent.Type().Elem()))
			}
			parent = parent.Elem()
		}
	}
	last := index[len(index)-1]
	return parent.Kind() == reflect.Struct && last >= 0 && last < parent.NumField()
}

func requestCompiledField(parent reflect.Value, index []int) reflect.Value {
	if parent.Kind() == reflect.Pointer {
		parent = parent.Elem()
	}
	return parent.FieldByIndex(index)
}

func (j *JSONBodyParser) getFieldOptions(opts jsonRequestOptions, fieldStruct reflect.Value, fieldRule *RuleDef) jsonRequestOptions {
	rtn := opts
	rtn.Body = fieldStruct
	rtn.HasBody = fieldStruct.IsValid()
	rtn.SchemaRules = fieldRule
	return rtn
}
