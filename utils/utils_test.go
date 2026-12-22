package utils

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type region string
type level int8
type ratio float32

func TestPrimitiveFromStr(t *testing.T) {
	for _, tc := range []struct {
		kind reflect.Kind
		in   string
		want any
	}{
		{reflect.String, "", ""},
		{reflect.String, "ann", "ann"},
		{reflect.Bool, "true", true},
		{reflect.Int, "-3", -3},
		{reflect.Int8, "-128", int8(-128)},
		{reflect.Int16, "32767", int16(32767)},
		{reflect.Int32, "-2147483648", int32(math.MinInt32)},
		{reflect.Int64, "9223372036854775807", int64(math.MaxInt64)},
		{reflect.Uint, "3", uint(3)},
		{reflect.Uint8, "255", uint8(255)},
		{reflect.Uint16, "65535", uint16(65535)},
		{reflect.Uint32, "4294967295", uint32(math.MaxUint32)},
		{reflect.Uint64, "18446744073709551615", uint64(math.MaxUint64)},
		{reflect.Float32, "1.5", float32(1.5)},
		{reflect.Float64, "-2.25", -2.25},
	} {
		got, err := PrimitiveFromStr(tc.kind, tc.in)
		require.NoError(t, err, "%s %q", tc.kind, tc.in)
		assert.Equal(t, tc.want, got, "%s %q", tc.kind, tc.in)
	}

	// The empty string is a value only for a string; anything out of range
	// for the width, or of the wrong shape, is an error.
	for _, tc := range []struct {
		kind reflect.Kind
		in   string
	}{
		{reflect.Int, ""}, {reflect.Bool, ""}, {reflect.Float64, ""},
		{reflect.Int8, "128"}, {reflect.Int16, "-32769"}, {reflect.Int32, "2147483648"},
		{reflect.Uint8, "256"}, {reflect.Uint8, "-1"}, {reflect.Uint32, "4294967296"},
		{reflect.Int, "1.5"}, {reflect.Bool, "yes"}, {reflect.Float32, "1e39"}, {reflect.Float64, "1e400"},
	} {
		_, err := PrimitiveFromStr(tc.kind, tc.in)
		assert.Error(t, err, "%s %q", tc.kind, tc.in)
	}

	// strconv reads NaN and ±Inf; a float must be finite, as in a JSON body
	// (council CR-10).
	for _, kind := range []reflect.Kind{reflect.Float32, reflect.Float64} {
		for _, in := range []string{"NaN", "nan", "Inf", "-Inf", "+Inf", "Infinity", "+Infinity", "-Infinity", "infinity"} {
			got, err := PrimitiveFromStr(kind, in)
			assert.EqualError(t, err, fmt.Sprintf("%q is not a finite number", in), "%s %q", kind, in)
			assert.Nil(t, got, "%s %q", kind, in)
		}
	}

	got, err := PrimitiveFromStr(reflect.Struct, "x")
	require.NoError(t, err)
	assert.True(t, NotPrimitive(got))
	assert.False(t, IsPrimitive(got))
}

func TestPrimitiveKindIsEmpty(t *testing.T) {
	for _, val := range []any{nil, "", 0, int8(0), int16(0), int32(0), int64(0), uint(0), uint8(0), uint16(0),
		uint32(0), uint64(0), float32(0), 0.0, false, region(""), level(0), ratio(0)} {
		kind := reflect.String
		if val != nil {
			kind = reflect.TypeOf(val).Kind()
		}
		assert.True(t, PrimitiveKindIsEmpty(kind, val), "%T %v", val, val)
	}
	for _, val := range []any{"x", -1, int8(1), uint64(1), float32(0.5), true, region("eu"), level(-1), ratio(1)} {
		assert.False(t, PrimitiveKindIsEmpty(reflect.TypeOf(val).Kind(), val), "%T %v", val, val)
	}
	// Kinds that aren't primitive are never empty here.
	assert.False(t, PrimitiveKindIsEmpty(reflect.Slice, nil))
	assert.False(t, PrimitiveKindIsEmpty(reflect.Struct, struct{}{}))
	// A value whose own kind isn't primitive is not a primitive zero.
	assert.False(t, PrimitiveKindIsEmpty(reflect.String, []string{}))
}

func TestAnyValueToFloat(t *testing.T) {
	for _, val := range []any{3, int8(3), int16(3), int32(3), int64(3), uint(3), uint8(3), uint16(3), uint32(3),
		uint64(3), float32(3), 3.0, "3", level(3), ratio(3), region("3")} {
		got, err := AnyValueToFloat(val)
		require.NoError(t, err, "%T", val)
		assert.Equal(t, 3.0, got, "%T", val)
	}
	n := 4
	got, err := AnyValueToFloat(&n)
	require.NoError(t, err)
	assert.Equal(t, 4.0, got)

	_, err = AnyValueToFloat("abc")
	assert.Error(t, err)
	_, err = AnyValueToFloat(region("abc"))
	assert.Error(t, err)
}

func TestSetNumberChecked(t *testing.T) {
	set := func(dst any, src any) (any, error) {
		out := reflect.New(reflect.TypeOf(dst)).Elem()
		ok, err := SetNumberChecked(out, reflect.ValueOf(src))
		require.True(t, ok, "%T <- %T", dst, src)
		return out.Interface(), err
	}

	got, err := set(int8(0), 127.0)
	require.NoError(t, err)
	assert.Equal(t, int8(127), got)
	got, err = set(uint16(0), int64(65535))
	require.NoError(t, err)
	assert.Equal(t, uint16(65535), got)
	got, err = set(float32(0), 2)
	require.NoError(t, err)
	assert.Equal(t, float32(2), got)

	for _, tc := range []struct{ dst, src any }{
		{int8(0), 128}, {int8(0), 1.5}, {uint8(0), -1}, {uint8(0), -1.0}, {uint32(0), uint64(math.MaxUint64)},
		{int64(0), uint64(math.MaxUint64)}, {int64(0), 1e19}, {uint64(0), 1e20}, {float32(0), 1e39},
	} {
		_, err := set(tc.dst, tc.src)
		assert.Error(t, err, "%T <- %T %v", tc.dst, tc.src, tc.src)
	}

	ok, err := SetNumberChecked(reflect.New(reflect.TypeOf("")).Elem(), reflect.ValueOf(1))
	assert.False(t, ok)
	assert.NoError(t, err)
}

func TestSafeConvert(t *testing.T) {
	got, err := SafeConvert(reflect.ValueOf(200), reflect.TypeOf(uint8(0)))
	require.NoError(t, err)
	assert.Equal(t, uint8(200), got.Interface())

	got, err = SafeConvert(reflect.ValueOf("eu"), reflect.TypeOf(region("")))
	require.NoError(t, err)
	assert.Equal(t, region("eu"), got.Interface())

	// A number never becomes the string of its code point.
	_, err = SafeConvert(reflect.ValueOf(65), reflect.TypeOf(""))
	assert.Error(t, err)
	_, err = SafeConvert(reflect.ValueOf(300), reflect.TypeOf(uint8(0)))
	assert.Error(t, err)
	_, err = SafeConvert(reflect.Value{}, reflect.TypeOf(0))
	assert.Error(t, err)
	_, err = SafeConvert(reflect.ValueOf([]int{1}), reflect.TypeOf(0))
	assert.Error(t, err)
}

func TestTypeHelpers(t *testing.T) {
	assert.True(t, IsByteSlice(reflect.TypeOf([]byte(nil))))
	assert.True(t, IsByteSlice(reflect.TypeOf([4]byte{})))
	assert.False(t, IsByteSlice(reflect.TypeOf(json.RawMessage(nil))), "RawMessage is written verbatim")
	assert.False(t, IsByteSlice(reflect.TypeOf([]int8(nil))))

	assert.True(t, IsRawJSON(reflect.TypeOf(json.RawMessage(nil))))
	assert.True(t, IsRawJSON(reflect.TypeOf(time.Time{})), "time.Time marshals itself")
	assert.False(t, IsRawJSON(reflect.TypeOf("")))

	assert.True(t, ValidCookieType(reflect.TypeOf("")))
	assert.True(t, ValidCookieType(reflect.TypeOf(&http.Cookie{})))
	assert.False(t, ValidCookieType(reflect.TypeOf([]string{})))

	for _, k := range []reflect.Kind{reflect.Int, reflect.Uint8, reflect.Float32} {
		assert.True(t, KindIsNumber(k), k)
		assert.True(t, IsPrimitiveKind(k), k)
	}
	assert.False(t, KindIsNumber(reflect.String))
	assert.True(t, NotPrimitiveKind(reflect.Map))
}

func TestStringBytesViews(t *testing.T) {
	s := "héllo"
	b := StringToBytes(s)
	assert.Equal(t, []byte(s), b)
	assert.Equal(t, s, BytesToString(b))
	assert.Empty(t, StringToBytes(""))
	assert.Equal(t, "", BytesToString(nil))
}
