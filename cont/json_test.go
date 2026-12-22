package cont

import (
	"math"
	"reflect"
	"testing"

	"github.com/michaelolof/gofi/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fastjson"
)

func parseJSON(t *testing.T, s string) *fastjson.Value {
	t.Helper()
	v, err := fastjson.Parse(s)
	require.NoError(t, err, s)
	return v
}

// fastjson reads NaN, Inf and 1e400 as numbers; JSON has no form for them, so
// every reader of a float refuses them.
func TestFiniteFloatRefusesNonFiniteNumbers(t *testing.T) {
	for _, s := range []string{"NaN", "Inf", "-Inf", "1e400", "-1e400"} {
		node := parseJSON(t, s)
		_, err := finiteFloat(node)
		assert.Error(t, err, s)
		_, err = GetNodeByKind(node, reflect.Float64, "")
		assert.Error(t, err, "float64 %s", s)
		_, err = GetNodeByKind(node, reflect.Float32, "")
		assert.Error(t, err, "float32 %s", s)
		_, err = GetAnyValueFromNode(node)
		assert.Error(t, err, "any %s", s)
		_, err = extractRawValue(node)
		assert.Error(t, err, "raw %s", s)
	}

	// The error quotes the number as it was sent.
	_, err := finiteFloat(parseJSON(t, "1e400"))
	assert.EqualError(t, err, "value 1e400 overflows float64")

	v, err := finiteFloat(parseJSON(t, "-2.5e3"))
	require.NoError(t, err)
	assert.Equal(t, -2500.0, v)
}

func TestGetNodeByKindChecksRanges(t *testing.T) {
	for _, tc := range []struct {
		kind reflect.Kind
		json string
		want any
	}{
		{reflect.Int8, "127", int8(127)},
		{reflect.Int8, "-128", int8(-128)},
		{reflect.Int16, "-32768", int16(-32768)},
		{reflect.Int32, "2147483647", int32(math.MaxInt32)},
		{reflect.Int64, "-9223372036854775808", int64(math.MinInt64)},
		{reflect.Int, "42", 42},
		{reflect.Uint8, "255", uint8(255)},
		{reflect.Uint16, "65535", uint16(65535)},
		{reflect.Uint32, "4294967295", uint32(math.MaxUint32)},
		{reflect.Uint64, "18446744073709551615", uint64(math.MaxUint64)},
		{reflect.Uint, "7", uint(7)},
		{reflect.Float32, "3.5", float32(3.5)},
		{reflect.Float64, "1e308", 1e308},
		{reflect.Bool, "true", true},
	} {
		got, err := GetNodeByKind(parseJSON(t, tc.json), tc.kind, "")
		require.NoError(t, err, "%s %s", tc.kind, tc.json)
		assert.Equal(t, tc.want, got, "%s %s", tc.kind, tc.json)
	}

	for _, tc := range []struct {
		kind reflect.Kind
		json string
	}{
		{reflect.Int8, "128"},
		{reflect.Int8, "-129"},
		{reflect.Int16, "32768"},
		{reflect.Int32, "-2147483649"},
		{reflect.Uint8, "256"},
		{reflect.Uint8, "-1"},
		{reflect.Uint16, "65536"},
		{reflect.Uint32, "4294967296"},
		{reflect.Float32, "1e39"},
		{reflect.Int, "1.5"},
		{reflect.Bool, `"true"`},
		{reflect.String, "1"},
	} {
		_, err := GetNodeByKind(parseJSON(t, tc.json), tc.kind, "")
		assert.Error(t, err, "%s %s", tc.kind, tc.json)
	}
}

func TestGetNodeByKindStringsAndShapes(t *testing.T) {
	// Escapes are decoded, a surrogate pair included.
	got, err := GetNodeByKind(parseJSON(t, `"a\/b\u00e9\ud83d\ude00\n"`), reflect.String, "")
	require.NoError(t, err)
	assert.Equal(t, "a/bé😀\n", got)

	// A missing or null value is EOF, whatever the kind.
	for _, kind := range []reflect.Kind{reflect.String, reflect.Int, reflect.Struct} {
		got, err = GetNodeByKind(parseJSON(t, "null"), kind, "")
		require.NoError(t, err)
		assert.Equal(t, EOF, got)
		got, err = GetNodeByKind(nil, kind, "")
		require.NoError(t, err)
		assert.Equal(t, EOF, got)
	}

	got, err = GetNodeByKind(parseJSON(t, `"2026-12-22T10:00:00Z"`), reflect.Struct, utils.TimeObjectFormat)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-22T10:00:00Z", got)

	got, err = GetNodeByKind(parseJSON(t, `[1, 2]`), reflect.Slice, utils.RawJSONFormat)
	require.NoError(t, err)
	assert.Equal(t, []byte(`[1,2]`), got)

	for kind, want := range map[reflect.Kind]any{
		reflect.Slice: ArrayDefinition, reflect.Struct: ObjectDefinition,
		reflect.Map: MapDefinition, reflect.Interface: InterfaceDefinition,
	} {
		got, err = GetNodeByKind(parseJSON(t, `{}`), kind, "")
		require.NoError(t, err)
		assert.Equal(t, want, got, kind)
	}

	assert.Panics(t, func() { _, _ = GetNodeByKind(parseJSON(t, "1"), reflect.Chan, "") })
}

func TestGetAnyValue(t *testing.T) {
	for json, want := range map[string]any{
		`"x\/y"`:          "x/y",
		`true`:            true,
		`false`:           false,
		`null`:            nil,
		`12`:              12,
		`1.25`:            1.25,
		`[1,"a",null]`:    []any{1.0, "a", nil},
		`{"k":{"n":[2]}}`: map[string]any{"k": map[string]any{"n": []any{2.0}}},
	} {
		node := parseJSON(t, json)
		got, err := GetAnyValueFromNode(node)
		require.NoError(t, err, json)
		assert.Equal(t, want, got, json)

		got, err = (&ParsedJson{pv: node}).GetAnyValue(nil)
		require.NoError(t, err, json)
		assert.Equal(t, want, got, json)
	}

	_, err := GetAnyValueFromNode(nil)
	assert.Error(t, err)

	p := &ParsedJson{pv: parseJSON(t, `{"a":{"b":[10,20]}}`)}
	got, err := p.GetAnyValue([]string{"a", "b", "1"})
	require.NoError(t, err)
	assert.Equal(t, 20, got)
	_, err = p.GetAnyValue([]string{"missing"})
	assert.Error(t, err)
}

func TestParsedJsonPaths(t *testing.T) {
	p := &ParsedJson{pv: parseJSON(t, `{"name":"ann","n":300,"list":[1,2,3],"empty":[],"nil":null}`)}

	got, err := p.GetByKind(reflect.String, "", "name")
	require.NoError(t, err)
	assert.Equal(t, "ann", got)

	_, err = p.GetByKind(reflect.Uint8, "", "n")
	assert.EqualError(t, err, "value 300 overflows uint8")

	got, err = p.GetByKind(reflect.String, "", "absent")
	require.NoError(t, err)
	assert.Equal(t, EOF, got)

	assert.True(t, p.Exist("list"))
	assert.False(t, p.Exist("absent"))

	list, err := p.GetPrimitiveArrVals(reflect.Int, "", []string{"list"}, 3)
	require.NoError(t, err)
	assert.Equal(t, []any{1, 2, 3}, list)

	list, err = p.GetPrimitiveArrVals(reflect.Int, "", []string{"empty"}, 0)
	require.NoError(t, err)
	assert.Nil(t, list)
}

// A null element of a list keeps its position as nil.
func TestGetPrimitiveArrValsFromNode(t *testing.T) {
	nodes := parseJSON(t, `[1,null,3]`).GetArray()
	got, err := GetPrimitiveArrValsFromNode(nodes, reflect.Int64, "", len(nodes))
	require.NoError(t, err)
	assert.Equal(t, []any{int64(1), nil, int64(3)}, got)

	nodes = parseJSON(t, `[1,"x"]`).GetArray()
	_, err = GetPrimitiveArrValsFromNode(nodes, reflect.Int64, "", len(nodes))
	assert.Error(t, err)
}
