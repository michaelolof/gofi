package utils

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"unsafe"
)

func Append[T any](arr *[]T, val T) {
	*arr = append(*arr, val)
}

func KindIsNumber(k reflect.Kind) bool {
	switch k {
	case reflect.Int,
		reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// PrimitiveKindIsEmpty reports whether val, a value of the primitive kind k,
// is nil or the zero value of its type: of any width, and of named types such
// as `type Region string`. It reports false for kinds that aren't primitive.
func PrimitiveKindIsEmpty(k reflect.Kind, val any) bool {
	if !IsPrimitiveKind(k) {
		return false
	}
	if val == nil {
		return true
	}
	v := reflect.ValueOf(val)
	return IsPrimitiveKind(v.Kind()) && v.IsZero()
}

func AnyValueToFloat(val any) (float64, error) {
	switch t := val.(type) {
	case int:
		return float64(t), nil
	case int8:
		return float64(t), nil
	case int16:
		return float64(t), nil
	case int32:
		return float64(t), nil
	case int64:
		return float64(t), nil
	case uint:
		return float64(t), nil
	case uint8:
		return float64(t), nil
	case uint16:
		return float64(t), nil
	case uint32:
		return float64(t), nil
	case uint64:
		return float64(t), nil
	case float32:
		return float64(t), nil
	case float64:
		return t, nil
	case string:
		return strconv.ParseFloat(t, 64)
	}

	var floatType = reflect.TypeOf(float64(0))
	var stringType = reflect.TypeOf("")
	v := reflect.ValueOf(val)
	v = reflect.Indirect(v)
	if v.Type().ConvertibleTo(floatType) {
		fv := v.Convert(floatType)
		return fv.Float(), nil
	} else if v.Type().ConvertibleTo(stringType) {
		sv := v.Convert(stringType)
		s := sv.String()
		return strconv.ParseFloat(s, 64)
	} else {
		return math.NaN(), fmt.Errorf("cannot convert %v to float64", v.Type())
	}
}

func TryAsReader(m any) io.Reader {
	bs, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return bytes.NewReader(bs)
}

func SafeConvert(v reflect.Value, t reflect.Type) (reflect.Value, error) {
	if !v.IsValid() {
		return reflect.Value{}, fmt.Errorf("cannot convert invalid value to %v", t)
	}

	// Numbers convert with range and fraction checks; a plain reflect
	// conversion would wrap or truncate silently.
	if KindIsNumber(v.Kind()) && KindIsNumber(t.Kind()) {
		out := reflect.New(t).Elem()
		if _, err := SetNumberChecked(out, v); err != nil {
			return reflect.Value{}, err
		}
		return out, nil
	}

	// Go converts a number to the string of that code point (65 to "A"), which
	// is never what a value means.
	if KindIsNumber(v.Kind()) && t.Kind() == reflect.String {
		return reflect.Value{}, fmt.Errorf("cannot convert %v to %v", v.Type(), t)
	}

	if v.Type().ConvertibleTo(t) {
		return v.Convert(t), nil
	}

	// Try soft conversions for common types
	if KindIsNumber(v.Kind()) && KindIsNumber(t.Kind()) {
		// Number to Number
		f, _ := AnyValueToFloat(v.Interface())
		switch t.Kind() {
		case reflect.Int:
			return reflect.ValueOf(int(f)).Convert(t), nil
		case reflect.Int8:
			return reflect.ValueOf(int8(f)).Convert(t), nil
		case reflect.Int16:
			return reflect.ValueOf(int16(f)).Convert(t), nil
		case reflect.Int32:
			return reflect.ValueOf(int32(f)).Convert(t), nil
		case reflect.Int64:
			return reflect.ValueOf(int64(f)).Convert(t), nil
		case reflect.Uint:
			return reflect.ValueOf(uint(f)).Convert(t), nil
		case reflect.Uint8:
			return reflect.ValueOf(uint8(f)).Convert(t), nil
		case reflect.Uint16:
			return reflect.ValueOf(uint16(f)).Convert(t), nil
		case reflect.Uint32:
			return reflect.ValueOf(uint32(f)).Convert(t), nil
		case reflect.Uint64:
			return reflect.ValueOf(uint64(f)).Convert(t), nil
		case reflect.Float32:
			return reflect.ValueOf(float32(f)).Convert(t), nil
		case reflect.Float64:
			return reflect.ValueOf(float64(f)).Convert(t), nil
		}
	}

	return reflect.Value{}, fmt.Errorf("cannot convert %v to %v", v.Type(), t)
}

// StringToBytes converts string to byte slice without a memory allocation.
func StringToBytes(s string) []byte {
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// BytesToString converts byte slice to string without a memory allocation.
func BytesToString(b []byte) string {
	return unsafe.String(unsafe.SliceData(b), len(b))
}
