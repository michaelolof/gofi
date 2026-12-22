package cont

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"

	"github.com/michaelolof/gofi/utils"

	"github.com/valyala/fastjson"
)

type ParsedJson struct {
	pv *fastjson.Value
}

type JsonDefinition uint8

const (
	ArrayDefinition     JsonDefinition = 1
	ObjectDefinition    JsonDefinition = 2
	MapDefinition       JsonDefinition = 3
	InterfaceDefinition JsonDefinition = 4
)

type eof struct{}

var EOF eof

// finiteFloat reads node as a float64. fastjson also reads NaN and Inf, and
// 1e400 as an infinity; JSON has no form for them, so they are refused.
func finiteFloat(node *fastjson.Value) (any, error) {
	v, err := node.Float64()
	if err != nil {
		return nil, err
	}
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return nil, rangeError(string(node.MarshalTo(nil)), reflect.Float64)
	}
	return v, nil
}

// rangeError reports a JSON number that does not fit the target kind.
func rangeError(v any, kind reflect.Kind) error {
	return fmt.Errorf("value %v overflows %s", v, kind)
}

// GetByKind returns the value at keys cast to kind. Numbers that do not fit
// kind return an error instead of wrapping.
func (p *ParsedJson) GetByKind(kind reflect.Kind, format utils.ObjectFormats, keys ...string) (any, error) {
	obj := p.pv.Get(keys...)
	if obj == nil || obj.Type() == fastjson.TypeNull {
		return EOF, nil
	}

	switch kind {
	case reflect.String:
		v, err := obj.StringBytes()
		if err != nil {
			return nil, err
		}
		return string(v), nil
	case reflect.Int:
		v, err := obj.Int()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Int8:
		v, err := obj.Int()
		if err != nil {
			return nil, err
		}
		if v < math.MinInt8 || v > math.MaxInt8 {
			return nil, rangeError(v, kind)
		}
		return int8(v), nil
	case reflect.Int16:
		v, err := obj.Int()
		if err != nil {
			return nil, err
		}
		if v < math.MinInt16 || v > math.MaxInt16 {
			return nil, rangeError(v, kind)
		}
		return int16(v), nil
	case reflect.Int32:
		v, err := obj.Int()
		if err != nil {
			return nil, err
		}
		if v < math.MinInt32 || v > math.MaxInt32 {
			return nil, rangeError(v, kind)
		}
		return int32(v), nil
	case reflect.Int64:
		v, err := obj.Int64()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Uint:
		v, err := obj.Uint()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Uint8:
		v, err := obj.Uint()
		if err != nil {
			return nil, err
		}
		if v > math.MaxUint8 {
			return nil, rangeError(v, kind)
		}
		return uint8(v), nil
	case reflect.Uint16:
		v, err := obj.Uint()
		if err != nil {
			return nil, err
		}
		if v > math.MaxUint16 {
			return nil, rangeError(v, kind)
		}
		return uint16(v), nil
	case reflect.Uint32:
		v, err := obj.Uint()
		if err != nil {
			return nil, err
		}
		if v > math.MaxUint32 {
			return nil, rangeError(v, kind)
		}
		return uint32(v), nil
	case reflect.Uint64:
		v, err := obj.Uint64()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Float32:
		v, err := obj.Float64()
		if err != nil {
			return nil, err
		}
		if math.Abs(v) > math.MaxFloat32 || math.IsNaN(v) {
			// The number as sent: 1e400 reads as an infinity.
			return nil, rangeError(string(obj.MarshalTo(nil)), kind)
		}
		return float32(v), nil
	case reflect.Float64:
		v, err := obj.Float64()
		if err != nil {
			return nil, err
		}
		if math.IsInf(v, 0) || math.IsNaN(v) {
			// The number as sent: 1e400 reads as an infinity.
			return nil, rangeError(string(obj.MarshalTo(nil)), kind)
		}
		return v, nil
	case reflect.Bool:
		v, err := obj.Bool()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Array, reflect.Slice:
		// peek into the array to see if its a list of primitives
		if format == utils.RawJSONFormat || format == utils.ByteFormat {
			return obj.MarshalTo(nil), nil
		}
		return ArrayDefinition, nil
	case reflect.Struct:
		switch format {
		case utils.TimeObjectFormat:
			v, err := obj.StringBytes()
			if err != nil {
				return nil, err
			}
			return string(v), nil
		default:
			// peek into the array to see if its a list of primitives
			return ObjectDefinition, nil
		}
	case reflect.Map:
		return MapDefinition, nil
	case reflect.Interface:
		return InterfaceDefinition, nil
	default:
		panic(fmt.Sprintf("unsupported kind '%s' passed in GetByKind(...)", kind.String()))
	}
}

// GetNodeByKind extracts and casts directly from a fastjson.Value node rather than looking up by path.
func GetNodeByKind(node *fastjson.Value, kind reflect.Kind, format utils.ObjectFormats) (any, error) {
	if node == nil || node.Type() == fastjson.TypeNull {
		return EOF, nil
	}

	switch kind {
	case reflect.String:
		v, err := node.StringBytes()
		if err != nil {
			return nil, err
		}
		return string(v), nil
	case reflect.Int:
		v, err := node.Int()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Int8:
		v, err := node.Int()
		if err != nil {
			return nil, err
		}
		if v < math.MinInt8 || v > math.MaxInt8 {
			return nil, rangeError(v, kind)
		}
		return int8(v), nil
	case reflect.Int16:
		v, err := node.Int()
		if err != nil {
			return nil, err
		}
		if v < math.MinInt16 || v > math.MaxInt16 {
			return nil, rangeError(v, kind)
		}
		return int16(v), nil
	case reflect.Int32:
		v, err := node.Int()
		if err != nil {
			return nil, err
		}
		if v < math.MinInt32 || v > math.MaxInt32 {
			return nil, rangeError(v, kind)
		}
		return int32(v), nil
	case reflect.Int64:
		v, err := node.Int64()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Uint:
		v, err := node.Uint()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Uint8:
		v, err := node.Uint()
		if err != nil {
			return nil, err
		}
		if v > math.MaxUint8 {
			return nil, rangeError(v, kind)
		}
		return uint8(v), nil
	case reflect.Uint16:
		v, err := node.Uint()
		if err != nil {
			return nil, err
		}
		if v > math.MaxUint16 {
			return nil, rangeError(v, kind)
		}
		return uint16(v), nil
	case reflect.Uint32:
		v, err := node.Uint()
		if err != nil {
			return nil, err
		}
		if v > math.MaxUint32 {
			return nil, rangeError(v, kind)
		}
		return uint32(v), nil
	case reflect.Uint64:
		v, err := node.Uint64()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Float32:
		v, err := node.Float64()
		if err != nil {
			return nil, err
		}
		if math.Abs(v) > math.MaxFloat32 || math.IsNaN(v) {
			// The number as sent: 1e400 reads as an infinity.
			return nil, rangeError(string(node.MarshalTo(nil)), kind)
		}
		return float32(v), nil
	case reflect.Float64:
		v, err := node.Float64()
		if err != nil {
			return nil, err
		}
		if math.IsInf(v, 0) || math.IsNaN(v) {
			// The number as sent: 1e400 reads as an infinity.
			return nil, rangeError(string(node.MarshalTo(nil)), kind)
		}
		return v, nil
	case reflect.Bool:
		v, err := node.Bool()
		if err != nil {
			return nil, err
		}
		return v, nil
	case reflect.Array, reflect.Slice:
		if format == utils.RawJSONFormat || format == utils.ByteFormat {
			return node.MarshalTo(nil), nil
		}
		return ArrayDefinition, nil
	case reflect.Struct:
		switch format {
		case utils.TimeObjectFormat:
			v, err := node.StringBytes()
			if err != nil {
				return nil, err
			}
			return string(v), nil
		default:
			// An http.Cookie is read as the value that was sent.
			if format != "" {
				v, err := extractRawValue(node)
				if err != nil {
					return nil, err
				}
				return v, nil
			}
			return ObjectDefinition, nil
		}
	case reflect.Map:
		return MapDefinition, nil
	case reflect.Interface:
		return InterfaceDefinition, nil
	default:
		panic(fmt.Sprintf("unsupported kind '%s' passed in GetNodeByKind(...)", kind.String()))
	}
}

func (p *ParsedJson) Exist(keys ...string) bool {
	return p.pv.Exists(keys...)
}

type ArrayValues uint8

const (
	PrimitiveArrVal ArrayValues = iota + 1
	ArrayArrVal
	ObjectArrVal
	UnknownArrVal
)

func (p *ParsedJson) GetPrimitiveArrVals(kind reflect.Kind, format utils.ObjectFormats, keys []string, size int) ([]any, error) {
	arr := make([]any, 0, size)

	i := 0
	v, err := p.GetByKind(kind, format, append(keys, fmt.Sprintf("%d", i))...)
	if err != nil {
		return nil, err
	} else if v == EOF {
		return nil, nil
	}

	arr = append(arr, v)

	for {
		i++
		v, err := p.GetByKind(kind, format, append(keys, fmt.Sprintf("%d", i))...)
		if err != nil {
			return nil, err
		} else if v == EOF {
			break
		}

		arr = append(arr, v)
	}

	return arr, nil
}

// GetPrimitiveArrValsFromNode extracts primitive array values directly from a
// *fastjson.Value array block. A null element stays in its position as nil.
func GetPrimitiveArrValsFromNode(nodes []*fastjson.Value, kind reflect.Kind, format utils.ObjectFormats, size int) ([]any, error) {
	arr := make([]any, 0, len(nodes))

	for _, node := range nodes {
		v, err := GetNodeByKind(node, kind, format)
		if err != nil {
			return nil, err
		} else if v == EOF {
			arr = append(arr, nil)
			continue
		}
		arr = append(arr, v)
	}

	return arr, nil
}

func (p *ParsedJson) GetRawObject(keys []string) (*fastjson.Object, error) {
	obj := p.pv.Get(keys...)
	return obj.Object()
}

func (p *ParsedJson) GetRawValue() *fastjson.Value {
	return p.pv
}

func (p *ParsedJson) GetAnyValue(keys []string) (any, error) {
	v := p.pv
	if len(keys) > 0 {
		v = p.pv.Get(keys...)
	}

	if v == nil {
		return nil, errors.New("error getting any value")
	}

	switch v.Type() {
	case fastjson.TypeString:
		b, err := v.StringBytes()
		if err != nil {
			return nil, err
		}
		return string(b), nil
	case fastjson.TypeTrue:
		return true, nil
	case fastjson.TypeFalse:
		return false, nil
	case fastjson.TypeNull:
		return nil, nil
	case fastjson.TypeArray, fastjson.TypeObject:
		var vany any
		if err := json.Unmarshal(v.MarshalTo(nil), &vany); err != nil {
			return nil, err
		}
		return vany, nil
	case fastjson.TypeNumber:
		iv, err := v.Int()
		if err == nil {
			return iv, nil
		}

		return finiteFloat(v)
	}

	return nil, errors.New("unknown value passed")
}

// GetAnyValueFromNode resolves an arbitrary type dynamically straight from a specific *fastjson.Value node.
func GetAnyValueFromNode(node *fastjson.Value) (any, error) {
	if node == nil {
		return nil, errors.New("error getting any value string from node")
	}

	switch node.Type() {
	case fastjson.TypeString:
		b, err := node.StringBytes()
		if err != nil {
			return nil, err
		}
		return string(b), nil
	case fastjson.TypeTrue:
		return true, nil
	case fastjson.TypeFalse:
		return false, nil
	case fastjson.TypeNull:
		return nil, nil
	case fastjson.TypeArray, fastjson.TypeObject:
		var vany any
		if err := json.Unmarshal(node.MarshalTo(nil), &vany); err != nil {
			return nil, err
		}
		return vany, nil
	case fastjson.TypeNumber:
		iv, err := node.Int()
		if err == nil {
			return iv, nil
		}

		return finiteFloat(node)
	}

	return nil, errors.New("unknown value passed to GetAnyValueFromNode")
}

// extractRawValue extracts the raw value from a fastjson node.
// For string nodes, returns the string; for numbers, returns float64; for bools, returns bool.
func extractRawValue(node *fastjson.Value) (any, error) {
	switch node.Type() {
	case fastjson.TypeString:
		v, err := node.StringBytes()
		if err != nil {
			return nil, err
		}
		return string(v), nil
	case fastjson.TypeNumber:
		return finiteFloat(node)
	case fastjson.TypeTrue:
		return true, nil
	case fastjson.TypeFalse:
		return false, nil
	default:
		// For objects and arrays, return the raw representation
		return node.MarshalTo([]byte{}), nil
	}
}
