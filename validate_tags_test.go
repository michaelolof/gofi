package gofi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type omitEmptySchema struct {
	Request struct {
		Query struct {
			Site string `json:"site" validate:"omitempty,url"`
		}
		Body struct {
			Email string   `json:"email" validate:"omitempty,email"`
			Tags  []string `json:"tags" validate:"omitempty,min=2"`
			Age   int      `json:"age" validate:"omitempty,gte=18"`
		}
	}
}

func newOmitEmptyRouter() Router {
	r := NewRouter()
	r.Post("/p", RouteOptions{
		Schema: &omitEmptySchema{},
		Handler: func(c Context) error {
			if _, err := ValidateAndBind[omitEmptySchema](c); err != nil {
				return err
			}
			return c.SendString(200, "ok")
		},
	})
	return r
}

func TestValidate_OmitEmpty(t *testing.T) {
	r := newOmitEmptyRouter()
	cases := []struct {
		name string
		path string
		body string
		want int
	}{
		{"empty string skips rules", "/p", `{"email":""}`, 200},
		{"empty slice skips rules", "/p", `{"tags":[]}`, 200},
		{"zero number skips rules", "/p", `{"age":0}`, 200},
		{"empty query skips rules", "/p?site=", `{}`, 200},
		{"non-empty string is validated", "/p", `{"email":"nope"}`, 400},
		{"non-empty slice is validated", "/p", `{"tags":["a"]}`, 400},
		{"non-zero number is validated", "/p", `{"age":12}`, 400},
		{"non-empty query is validated", "/p?site=nope", `{}`, 400},
		{"valid values pass", "/p?site=https://example.com", `{"email":"a@b.co","tags":["a","b"],"age":30}`, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := r.Test(TestOptions{
				Method:  "POST",
				Path:    tc.path,
				Headers: map[string]string{"content-type": "application/json"},
				Body:    strings.NewReader(tc.body),
			})
			require.NoError(t, err)
			assert.Equal(t, tc.want, resp.Code(), resp.BodyString())
		})
	}
}

func TestCompile_RejectsUnknownRule(t *testing.T) {
	type schema struct {
		Request struct {
			Body struct {
				Items []string `json:"items" validate:"required,dive"`
			}
		}
	}
	r := NewRouter()
	assert.PanicsWithValue(t,
		`gofi: unknown validation rule "dive" in validate tag "required,dive" on field Items; register custom rules with RegisterValidator before the routes that use them`,
		func() { r.Post("/p", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }}) },
	)
}

func TestCompile_RejectsOmitEmptyWithRequired(t *testing.T) {
	type schema struct {
		Request struct {
			Body struct {
				Name string `json:"name" validate:"required,omitempty,min=2"`
			}
		}
	}
	r := NewRouter()
	assert.Panics(t, func() {
		r.Post("/p", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }})
	})
}

type evenValidator struct{}

func (evenValidator) Name() string { return "even" }

func (evenValidator) Rule(c ValidatorContext) func(val any) error {
	return func(val any) error {
		if n, ok := val.(int); ok && n%2 == 0 {
			return nil
		}
		return errors.New("value must be even")
	}
}

func TestCompile_AcceptsCustomRuleRegisteredFirst(t *testing.T) {
	type schema struct {
		Request struct {
			Body struct {
				N int `json:"n" validate:"even"`
			}
		}
	}
	r := NewRouter()
	r.RegisterValidator(evenValidator{})
	assert.NotPanics(t, func() {
		r.Post("/p", RouteOptions{
			Schema: &schema{},
			Handler: func(c Context) error {
				if _, err := ValidateAndBind[schema](c); err != nil {
					return err
				}
				return c.SendString(200, "ok")
			},
		})
	})

	resp, err := r.Test(TestOptions{Method: "POST", Path: "/p", Body: strings.NewReader(`{"n":3}`)})
	require.NoError(t, err)
	assert.Equal(t, 400, resp.Code())
}

func TestCompile_RejectsCustomRuleRegisteredLate(t *testing.T) {
	type schema struct {
		Request struct {
			Body struct {
				N int `json:"n" validate:"even"`
			}
		}
	}
	r := NewRouter()
	assert.Panics(t, func() {
		r.Post("/p", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }})
	})
}

// registrationPanic registers schema and returns what the registration panicked with.
func registrationPanic(specs []CustomSpec, schema any) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	r := NewRouter()
	if len(specs) > 0 {
		r.RegisterSpec(specs...)
	}
	r.Post("/p", RouteOptions{Schema: schema, Handler: func(c Context) error { return nil }})
	return ""
}

func TestCompile_InvalidOneOfOptionPanics(t *testing.T) {
	type intField struct {
		Request struct {
			Body struct {
				V int `json:"v" validate:"oneof=abc"`
			}
		}
	}
	type smallField struct {
		Request struct {
			Body struct {
				V int8 `json:"v" validate:"oneof=1 abc"`
			}
		}
	}
	type floatField struct {
		Request struct {
			Query struct {
				V float64 `json:"v" validate:"oneof=abc"`
			}
		}
	}
	for name, tc := range map[string]struct {
		schema any
		option string
	}{
		"int":   {&intField{}, "abc"},
		"int8":  {&smallField{}, "abc"},
		"float": {&floatField{}, "abc"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, fmt.Sprintf(`gofi: invalid oneof option %q on field v; it must be a number`, tc.option), registrationPanic(nil, tc.schema))
		})
	}
}

// A rule that takes a number (min, max, len, lt, gt, lte, gte) panics at
// registration when its argument is not one number, instead of failing every
// request (it used to act as 0).
func TestCompile_RejectsNonNumericLimit(t *testing.T) {
	type bad struct {
		Request struct {
			Body struct {
				V string `json:"v" validate:"min=abc"`
			}
		}
	}
	type missing struct {
		Request struct {
			Query struct {
				V int `json:"v" validate:"lte"`
			}
		}
	}
	type two struct {
		Request struct {
			Body struct {
				V []int `json:"v" validate:"len=1 2"`
			}
		}
	}
	type ok struct {
		Request struct {
			Body struct {
				V string `json:"v" validate:"min=1,max=2.5,eq=admin"`
			}
		}
	}
	assert.Equal(t, `gofi: rule "min" in validate tag "min=abc" on field V needs one number, got "abc"`, registrationPanic(nil, &bad{}))
	assert.Equal(t, `gofi: rule "lte" in validate tag "lte" on field V needs one number, got ""`, registrationPanic(nil, &missing{}))
	assert.Equal(t, `gofi: rule "len" in validate tag "len=1 2" on field V needs one number, got "1 2"`, registrationPanic(nil, &two{}))
	assert.Equal(t, "", registrationPanic(nil, &ok{}))

	// NaN and ±Inf parse as floats, but no value compares with NaN and the
	// OpenAPI document can't carry either (council CR-03).
	type nan struct {
		Request struct {
			Body struct {
				V float64 `json:"v" validate:"min=NaN"`
			}
		}
	}
	type inf struct {
		Request struct {
			Query struct {
				V float64 `json:"v" validate:"max=+Inf"`
			}
		}
	}
	type negInf struct {
		Request struct {
			Body struct {
				V int `json:"v" validate:"gte=-Infinity"`
			}
		}
	}
	type nanOption struct {
		Request struct {
			Body struct {
				V float64 `json:"v" validate:"oneof=1 NaN"`
			}
		}
	}
	type infOption struct {
		Request struct {
			Body struct {
				V float32 `json:"v" validate:"oneof=Inf"`
			}
		}
	}
	assert.Equal(t, `gofi: rule "min" in validate tag "min=NaN" on field V needs one number, got "NaN"`, registrationPanic(nil, &nan{}))
	assert.Equal(t, `gofi: rule "max" in validate tag "max=+Inf" on field V needs one number, got "+Inf"`, registrationPanic(nil, &inf{}))
	assert.Equal(t, `gofi: rule "gte" in validate tag "gte=-Infinity" on field V needs one number, got "-Infinity"`, registrationPanic(nil, &negInf{}))
	assert.Equal(t, `gofi: invalid oneof option "NaN" on field v; it must be a number`, registrationPanic(nil, &nanOption{}))
	assert.Equal(t, `gofi: invalid oneof option "Inf" on field v; it must be a number`, registrationPanic(nil, &infOption{}))
}

func TestCompile_RejectsUnreadableParam(t *testing.T) {
	type bytes4 [4]byte
	type path struct {
		Request struct {
			Path struct {
				V bytes4 `json:"v"`
			}
		}
	}
	type query struct {
		Request struct {
			Query struct {
				V bytes4 `json:"v"`
			}
		}
	}
	type header struct {
		Request struct {
			Header struct {
				V bytes4 `json:"x-v"`
			}
		}
	}
	type slice struct {
		Request struct {
			Query struct {
				V []string `json:"v"`
			}
		}
	}
	type structField struct {
		Request struct {
			Query struct {
				V struct{ A string } `json:"v"`
			}
		}
	}
	type pointerToArray struct {
		Request struct {
			Query struct {
				V *bytes4 `json:"v"`
			}
		}
	}

	t.Run("panics", func(t *testing.T) {
		for name, tc := range map[string]struct {
			schema any
			want   string
		}{
			"path":             {&path{}, "gofi: path field V of type gofi.bytes4 can't be read from text"},
			"query":            {&query{}, "gofi: query field V of type gofi.bytes4 can't be read from text"},
			"header":           {&header{}, "gofi: header field V of type gofi.bytes4 can't be read from text"},
			"slice":            {&slice{}, "gofi: query field V of type []string can't be read from text"},
			"struct":           {&structField{}, "gofi: query field V of type struct { A string } can't be read from text"},
			"pointer to array": {&pointerToArray{}, "gofi: query field V of type *gofi.bytes4 can't be read from text"},
		} {
			t.Run(name, func(t *testing.T) {
				assert.Contains(t, registrationPanic(nil, tc.schema), tc.want)
			})
		}
	})

	t.Run("readable types register", func(t *testing.T) {
		type named string
		type namedInt int
		type readable struct {
			Request struct {
				Path struct {
					P string `json:"p"`
				}
				Query struct {
					S  string     `json:"s"`
					N  named      `json:"n"`
					I  int        `json:"i"`
					NI namedInt   `json:"ni"`
					U  uint64     `json:"u"`
					F  float64    `json:"f"`
					B  bool       `json:"b"`
					PS *string    `json:"ps"`
					PN *named     `json:"pn"`
					T  time.Time  `json:"t"`
					PT *time.Time `json:"pt"`
				}
				Header struct {
					H string `json:"x-h"`
				}
			}
		}
		assert.Empty(t, registrationPanic(nil, &readable{}))
	})

	t.Run("a spec makes any type readable", func(t *testing.T) {
		type withSpec struct {
			Request struct {
				Query struct {
					A specID   `json:"a" spec:"spec-id"`
					B *specID  `json:"b" spec:"spec-id"`
					C specTags `json:"c" spec:"spec-tags"`
				}
			}
		}
		assert.Empty(t, registrationPanic(specKindSpecs(), &withSpec{}))
	})

	t.Run("a field left out of the schema is ignored", func(t *testing.T) {
		type skipped struct {
			Request struct {
				Query struct {
					V    string   `json:"v"`
					Skip []string `json:"-"`
				}
			}
		}
		assert.Empty(t, registrationPanic(nil, &skipped{}))
	})
}

func TestCompile_SpecMustFitItsField(t *testing.T) {
	type body[F any] struct {
		Request struct {
			Body struct {
				V F `json:"v" spec:"spec-money"`
			}
		}
	}
	type raw []byte
	type plain string
	type self struct{ n int }

	for name, tc := range map[string]struct {
		schema any
		want   string
	}{
		"another type":           {new(body[string]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is string`},
		"the JSON form":          {new(body[specMoneyJSON]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is gofi.specMoneyJSON`},
		"pointer to another":     {new(body[*string]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is *string`},
		"pointer to a pointer":   {new(body[**specMoney]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is **gofi.specMoney`},
		"list of another":        {new(body[[]string]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is string`},
		"map of another":         {new(body[map[string]int]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is int`},
		"map with other keys":    {new(body[map[int]specMoney]), `gofi: map field v of type map[int]gofi.specMoney isn't supported; a map key must be a string type`},
		"bytes":                  {new(body[[]byte]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is []uint8`},
		"named bytes":            {new(body[raw]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is gofi.raw`},
		"raw JSON":               {new(body[json.RawMessage]), fmt.Sprintf(`gofi: spec "spec-money" is for gofi.specMoney, but field v is %T`, json.RawMessage{})},
		"any":                    {new(body[any]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is interface {}`},
		"a struct that holds it": {new(body[struct{ M specMoney }]), `gofi: spec "spec-money" is for gofi.specMoney, but field v is struct { M gofi.specMoney }`},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, registrationPanic(specKindSpecs(), tc.schema))
		})
	}

	t.Run("a named type of the same kind", func(t *testing.T) {
		type schema struct {
			Request struct {
				Query struct {
					V plain `json:"v" spec:"spec-name"`
				}
			}
		}
		assert.Equal(t, `gofi: spec "spec-name" is for gofi.specName, but field v is gofi.plain`, registrationPanic(specKindSpecs(), &schema{}))
	})

	t.Run("an object spec in a param or header", func(t *testing.T) {
		type query struct {
			Request struct {
				Query struct {
					V specMoney `json:"v" spec:"spec-money"`
				}
			}
		}
		type path struct {
			Request struct {
				Path struct {
					V *specPoint `json:"v" spec:"spec-point"`
				}
			}
		}
		type header struct {
			Request struct {
				Header struct {
					V specMoney `json:"v" spec:"spec-money"`
				}
			}
		}
		type respHeader struct {
			Ok struct {
				Header struct {
					V specMoney `json:"v" spec:"spec-money"`
				}
			}
		}
		type anyForm struct {
			Request struct {
				Query struct {
					V specID `json:"v" spec:"spec-unchecked-id"`
				}
			}
		}
		type list struct {
			Request struct {
				Query struct {
					V []specID `json:"v" spec:"spec-id"`
				}
			}
		}
		for want, schema := range map[string]any{
			`gofi: query field V can't use spec "spec-money": its JSON form gofi.specMoneyJSON isn't text`:                        &query{},
			`gofi: path field V can't use spec "spec-point": its JSON form []float64 isn't text`:                                  &path{},
			`gofi: header field V can't use spec "spec-money": its JSON form gofi.specMoneyJSON isn't text`:                       &header{},
			`gofi: response header field V can't use spec "spec-money": its JSON form gofi.specMoneyJSON isn't text`:              &respHeader{},
			`gofi: query field V can't use spec "spec-unchecked-id": its JSON form interface {} isn't text`:                       &anyForm{},
			`gofi: query field V of type []gofi.specID can't be read from text; use a primitive type, time.Time or a custom spec`: &list{},
		} {
			assert.Equal(t, want, registrationPanic(specKindSpecs(), schema))
		}
	})

	t.Run("a default on an object spec", func(t *testing.T) {
		type schema struct {
			Request struct {
				Body struct {
					V specMoney `json:"v" spec:"spec-money" default:"{}"`
				}
			}
		}
		assert.Equal(t, `gofi: default tag on field V isn't supported, because the JSON form of spec "spec-money" isn't text`, registrationPanic(specKindSpecs(), &schema{}))
	})

	t.Run("an example that isn't the spec's JSON form", func(t *testing.T) {
		type schema struct {
			Request struct {
				Body struct {
					V specMoney `json:"v" spec:"spec-money" example:"five"`
				}
			}
		}
		assert.Equal(t, `gofi: invalid example "five" on field v; it must be a JSON object`, registrationPanic(specKindSpecs(), &schema{}))
	})

	t.Run("a spec that contains itself", func(t *testing.T) {
		type named struct {
			Next *self `json:"next" spec:"self"`
		}
		type schema struct {
			Ok struct {
				Body struct {
					V self `json:"v" spec:"self"`
				}
			}
		}
		const want = `gofi: spec "self" contains itself, which isn't supported`
		for _, spec := range []CustomSpec{
			DefineCustomSpec(SpecDefinition[self, named]{SpecID: "self"}),
			DefineCustomSpec(SpecDefinition[self, struct {
				Next []self `json:"next" spec:"self"`
			}]{SpecID: "self"}),
		} {
			assert.Equal(t, want, registrationPanic([]CustomSpec{spec}, &schema{}))
		}
	})

	t.Run("a spec can be used many times in one schema", func(t *testing.T) {
		type schema struct {
			Request struct {
				Body struct {
					A specOrder   `json:"a" spec:"spec-order"`
					B []specOrder `json:"b" spec:"spec-order"`
					C specMoney   `json:"c" spec:"spec-money"`
				}
			}
		}
		assert.Empty(t, registrationPanic(specKindSpecs(), &schema{}))
	})
}

func TestCompile_RejectsUnsupportedCookie(t *testing.T) {
	type bytes4 [4]byte
	type reqType struct {
		Request struct {
			Cookie struct {
				V bytes4 `json:"v"`
			}
		}
	}
	type reqRequired struct {
		Request struct {
			Cookie struct {
				V bytes4 `json:"v" validate:"required"`
			}
		}
	}
	type reqSpec struct {
		Request struct {
			Cookie struct {
				V string `json:"v" spec:"spec-name"`
			}
		}
	}
	type reqSpecAndType struct {
		Request struct {
			Cookie struct {
				V specID `json:"v" spec:"spec-id"`
			}
		}
	}
	type respType struct {
		Ok struct {
			Cookie struct {
				V bytes4 `json:"v"`
			}
			Body string
		}
	}
	type respSpec struct {
		Ok struct {
			Cookie struct {
				V string `json:"v" spec:"spec-name"`
			}
			Body string
		}
	}

	const badType = "gofi: unsupported type gofi.bytes4 on cookie field V; use a primitive type or http.Cookie"
	const badSpec = "gofi: spec tag on cookie field V; a cookie is a primitive type or http.Cookie, and doesn't use a spec"
	for name, tc := range map[string]struct {
		schema any
		want   string
	}{
		"request type":          {&reqType{}, badType},
		"request type required": {&reqRequired{}, badType},
		"request spec":          {&reqSpec{}, badSpec},
		"request spec and type": {&reqSpecAndType{}, badSpec},
		"response type":         {&respType{}, badType},
		"response spec":         {&respSpec{}, badSpec},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, registrationPanic(specKindSpecs(), tc.schema))
		})
	}

	t.Run("supported cookies register and bind", func(t *testing.T) {
		type named string
		type schema struct {
			Request struct {
				Cookie struct {
					S    string       `json:"s" validate:"required"`
					I    int          `json:"i"`
					N    named        `json:"n"`
					PS   *string      `json:"ps"`
					C    http.Cookie  `json:"c"`
					PC   *http.Cookie `json:"pc"`
					Skip []string     `json:"-"`
				}
			}
		}
		r := NewRouter()
		var bound *schema
		r.Post("/p", RouteOptions{Schema: &schema{}, Handler: func(c Context) error {
			s, err := ValidateAndBind[schema](c)
			bound = s
			return err
		}})
		resp, err := r.Test(TestOptions{Method: "POST", Path: "/p", Cookies: []http.Cookie{
			{Name: "s", Value: "a"}, {Name: "i", Value: "7"}, {Name: "n", Value: "b"},
			{Name: "ps", Value: "c"}, {Name: "c", Value: "d"}, {Name: "pc", Value: "e"},
		}})
		require.NoError(t, err)
		require.Equal(t, 200, resp.StatusCode)
		q := bound.Request.Cookie
		assert.Equal(t, "a", q.S)
		assert.Equal(t, 7, q.I)
		assert.Equal(t, named("b"), q.N)
		assert.Equal(t, "c", *q.PS)
		assert.Equal(t, "d", q.C.Value)
		assert.Equal(t, "e", q.PC.Value)
	})
}

// Audit API-11: oneof options are read in the field's own type, so a uint64
// option above the int64 range is accepted, a float64 option is documented as
// written, and an option the field can't hold panics at registration.
func TestAuditOneOfOptionsMatchFieldType(t *testing.T) {
	type S struct {
		Ok struct {
			Body struct {
				U64 uint64  `json:"u64" validate:"oneof=18446744073709551615 1"`
				U32 uint32  `json:"u32" validate:"oneof=4294967295"`
				I64 int64   `json:"i64" validate:"oneof=-9223372036854775808"`
				F64 float64 `json:"f64" validate:"oneof=0.1 0.2"`
				F32 float32 `json:"f32" validate:"oneof=0.1"`
			}
		}
	}
	compiled := NewRouter().(*serveMux).compileSchema(&S{}, Info{})
	props := compiled.specs.responsesSchema["Ok"].Properties
	for field, want := range map[string]string{
		"u64": `[18446744073709551615,1]`,
		"u32": `[4294967295]`,
		"i64": `[-9223372036854775808]`,
		"f64": `[0.1,0.2]`,
		"f32": `[0.1]`,
	} {
		got, err := json.Marshal(props[field].Enum)
		require.NoError(t, err)
		assert.Equal(t, want, string(got), field)
	}

	type Int8 struct {
		Request struct {
			Body struct {
				V int8 `json:"v" validate:"oneof=1 300"`
			}
		}
	}
	type Uint8 struct {
		Request struct {
			Body struct {
				V uint8 `json:"v" validate:"oneof=-1"`
			}
		}
	}
	assert.Equal(t, `gofi: invalid oneof option "300" on field v; it must be a number of type int8`, registrationPanic(nil, &Int8{}))
	assert.Equal(t, `gofi: invalid oneof option "-1" on field v; it must be a number of type uint8`, registrationPanic(nil, &Uint8{}))
}
