package gofi

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type customStruct struct {
}

func TestSend(t *testing.T) {

	type xcamile struct {
		Ding string `json:"ding" validate:"required"`
	}

	type varmin struct {
		One   string       `json:"one,omitempty" validate:"required"`
		Two   int          `json:"two" validate:"required"`
		Three [][]xcamile  `json:"three"`
		Four  time.Time    `json:"four" validate:"required"`
		Five  customStruct `json:"five" validate:"required"`
	}

	type testSchema struct {
		Ok struct {
			Header struct {
				Une  string    `validate:"required" default:"one-in-french"`
				Duex time.Time `json:"deux" validate:"required"`
			}

			Cookie struct {
				One string       `validate:"required" default:"startings"`
				Two *http.Cookie `validate:"required" default:"two"`
			}

			Body struct {
				Two     int               `json:"two" validate:"required" default:"20"`
				One     string            `json:"one" validate:"required"`
				Casttro map[string]varmin `json:"castor" validate:"required"`
			} `validate:"required"`
		}
	}

	mux := NewRouter()

	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			s, _ := ValidateAndBind[testSchema](c)
			// s.Ok.Body.Casttro = map[string]varmin{
			// 	"action": {One: "Unxier", Two: 344, Three: nil, Four: time.Now()},
			// }
			return c.Send(200, s.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Nil(t, err)
	fmt.Println(res)
}

func TestCheckStuff(t *testing.T) {
}

func TestTypeAliasResponse(t *testing.T) {

	type TypeHint string

	type testSchema struct {
		Ok struct {
			Body struct {
				Hint TypeHint `json:"hint" validate:"required,oneof=good bad ugly"`
			}
		}
	}

	mux := NewRouter()
	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			s, _ := ValidateAndBind[testSchema](c)
			s.Ok.Body.Hint = "good"
			return c.Send(200, s.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Equal(t, string(res.Body), `{"hint":"good"}`)
	assert.Nil(t, err)
}

// TestSend_StructRequiredWithZeroFields verifies that a response body struct tagged
// validate:"required" does not produce a validation error when its inner fields are
// zero-valued (e.g. a nil slice). The struct itself is always present — IsRequired
// must not call IsZero() on struct kinds.
func TestSend_StructRequiredWithZeroFields(t *testing.T) {

	type Item struct {
		Name string `json:"name"`
	}

	type testSchema struct {
		Ok struct {
			Body struct {
				Items []Item `json:"items"`
			} `validate:"required"`
		}
	}

	mux := NewRouter()
	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			// Send with a nil Items slice — the body struct itself is present.
			return c.Send(200, testSchema{}.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Nil(t, err, "expected no validation error for a required struct with zero-valued inner fields")
	assert.Equal(t, `{"items":[]}`, string(res.Body))
}

func TestAnyValueResponse(t *testing.T) {

	type testSchema struct {
		Ok struct {
			Body struct {
				Value any `json:"value" validate:"required"`
			}
		}
	}

	mux := NewRouter()
	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			s, _ := ValidateAndBind[testSchema](c)
			s.Ok.Body.Value = "foo"
			return c.Send(200, s.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Equal(t, string(res.Body), `{"value":"foo"}`)
	assert.Nil(t, err)
}

// TestResponse_PresentTag_SliceEmpty verifies that validate:"present" on a direct Body slice
// does not produce a validation error when the slice is nil/empty in the response.
func TestResponse_PresentTag_SliceEmpty(t *testing.T) {

	type Item struct {
		Name string `json:"name"`
	}

	type testSchema struct {
		Ok struct {
			Body []Item `validate:"present"`
		}
	}

	mux := NewRouter()
	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			return c.Send(200, testSchema{}.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Nil(t, err, "present tag should allow nil/empty slice in response")
	assert.Equal(t, `[]`, string(res.Body))
}

// TestResponse_PresentTag_FloatZero verifies that validate:"present" on a direct Body float64
// does not produce a validation error when the value is 0 in the response.
func TestResponse_PresentTag_FloatZero(t *testing.T) {

	type testSchema struct {
		Ok struct {
			Body float64 `validate:"present"`
		}
	}

	mux := NewRouter()
	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			return c.Send(200, testSchema{}.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Nil(t, err, "present tag should allow zero float in response")
	assert.Equal(t, `0`, string(res.Body))
}

// TestResponse_RequiredRegression_SliceEmpty verifies that validate:"required" on a direct Body
// slice still rejects an empty slice (existing behavior preserved). When validation fails,
// the handler returns an error which errHandler converts to a 500 HTTP response.
func TestResponse_RequiredRegression_SliceEmpty(t *testing.T) {

	type Item struct {
		Name string `json:"name"`
	}

	type testSchema struct {
		Ok struct {
			Body []Item `validate:"required"`
		}
	}

	mux := NewRouter()
	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			var ok testSchema
			ok.Ok.Body = []Item{}
			return c.Send(200, ok.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Nil(t, err) // Inject only propagates panics, not handler errors
	assert.Equal(t, 500, res.StatusCode, "required should reject empty slice in response (regression guard)")
}

// =============================================================================
// Embedded (anonymous) struct response encoding tests
// =============================================================================

func TestEmbeddedStruct_EncodeResponse(t *testing.T) {
	// An untagged embedded struct in a response body should be flattened,
	// NOT emitted as a nested object named after the Go type.
	type Info struct {
		Status  string `json:"status"`
		Version int    `json:"version"`
	}

	type testSchema struct {
		Ok struct {
			Body struct {
				Message string `json:"message"`
				Info           // promoted
			}
		}
	}

	mux := NewRouter()
	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			var ok testSchema
			ok.Ok.Body.Message = "hello"
			ok.Ok.Body.Status = "active"
			ok.Ok.Body.Version = 2
			return c.Send(200, ok.Ok)
		},
	}

	res, err := mux.Inject(InjectOptions{
		Path:    "/test",
		Method:  "GET",
		Handler: &handler,
	})

	assert.Nil(t, err)
	// The response should be a flat object: {"message":"hello","status":"active","version":2}
	// NOT: {"message":"hello","Info":{"status":"active","version":2}}
	assert.JSONEq(t, `{"message":"hello","status":"active","version":2}`, string(res.Body))
}

// sendSpecResponse runs a GET route with schema S and returns what fill sends.
func sendSpecResponse[S any](t *testing.T, fill func(*S) any) (*InjectResponse, error) {
	t.Helper()
	m := NewRouter()
	m.RegisterSpec(specKindSpecs()...)
	m.Get("/t", RouteOptions{Schema: new(S), Handler: func(c Context) error {
		var s S
		return c.Send(200, fill(&s))
	}})
	resp, err := m.Test(TestOptions{Method: "GET", Path: "/t"})
	require.NotNil(t, resp)
	return resp, err
}

// Encode receives the value a pointer points to, as Decode returns it, and a nil
// pointer is null without calling Encode. The spec-name spec asserts val.(specName).
func TestCustomSpecResponse_PointerField(t *testing.T) {
	name := specName("deposit")

	type body struct {
		Ok struct {
			Body struct {
				V *specName `json:"v" spec:"spec-name"`
			}
		}
	}

	t.Run("set", func(t *testing.T) {
		resp, err := sendSpecResponse(t, func(s *body) any { s.Ok.Body.V = &name; return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, `{"v":"deposit"}`, string(resp.Body))
	})

	t.Run("nil is null", func(t *testing.T) {
		resp, err := sendSpecResponse(t, func(s *body) any { return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, `{"v":null}`, string(resp.Body))
	})

	t.Run("nil with omitempty is left out", func(t *testing.T) {
		type omit struct {
			Ok struct {
				Body struct {
					V *specName `json:"v,omitempty" spec:"spec-name"`
				}
			}
		}
		resp, err := sendSpecResponse(t, func(s *omit) any { return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, `{}`, string(resp.Body))
	})

	t.Run("nil and required is still rejected", func(t *testing.T) {
		type required struct {
			Ok struct {
				Body struct {
					V *specName `json:"v" spec:"spec-name" validate:"required"`
				}
			}
		}
		resp, _ := sendSpecResponse(t, func(s *required) any { return s.Ok })
		assert.Equal(t, 500, resp.StatusCode)
	})

	t.Run("not a pointer", func(t *testing.T) {
		type plain struct {
			Ok struct {
				Body struct {
					V specName `json:"v" spec:"spec-name"`
				}
			}
		}
		resp, err := sendSpecResponse(t, func(s *plain) any { s.Ok.Body.V = name; return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, `{"v":"deposit"}`, string(resp.Body))
	})

	t.Run("top-level pointer Body", func(t *testing.T) {
		type top struct {
			Ok struct {
				Body *specName `spec:"spec-name"`
			}
		}
		resp, err := sendSpecResponse(t, func(s *top) any { s.Ok.Body = &name; return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, `"deposit"`, string(resp.Body))
	})

	t.Run("header", func(t *testing.T) {
		type header struct {
			Ok struct {
				Header struct {
					V *specName `json:"x-v" spec:"spec-name"`
				}
				Body string
			}
		}
		resp, err := sendSpecResponse(t, func(s *header) any { s.Ok.Header.V = &name; return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, "deposit", resp.HeaderMap.Get("x-v"))

		resp, err = sendSpecResponse(t, func(s *header) any { return s.Ok })
		require.NoError(t, err, "a nil pointer doesn't call Encode")
		assert.Equal(t, 200, resp.StatusCode)
		assert.Empty(t, resp.HeaderMap.Get("x-v"))
	})
}

func TestCustomSpecResponse_ObjectsListsAndItems(t *testing.T) {
	type schema struct {
		Ok struct {
			Body struct {
				Money  specMoney            `json:"money" spec:"spec-money"`
				Ptr    *specMoney           `json:"ptr" spec:"spec-money"`
				Omit   *specMoney           `json:"omit,omitempty" spec:"spec-money"`
				Point  specPoint            `json:"point" spec:"spec-point"`
				Order  specOrder            `json:"order" spec:"spec-order"`
				IDs    []specID             `json:"ids" spec:"spec-id"`
				PIDs   []*specID            `json:"pids" spec:"spec-id"`
				Array  [1]specID            `json:"array" spec:"spec-id"`
				Map    map[string]specID    `json:"map" spec:"spec-id"`
				Nested [][]specName         `json:"nested" spec:"spec-name"`
				Moneys []specMoney          `json:"moneys" spec:"spec-money"`
				MMoney map[string]specMoney `json:"mmoney" spec:"spec-money"`
			}
		}
	}
	money := specMoney{5, "NGN"}
	resp, err := sendSpecResponse(t, func(s *schema) any {
		b := &s.Ok.Body
		b.Money, b.Ptr, b.Point = money, &money, specPoint{1, 2.5}
		b.Order = specOrder{wantSpecID, money, []specID{wantSpecID}}
		b.IDs, b.PIDs, b.Array = []specID{wantSpecID}, []*specID{&wantSpecID, nil}, [1]specID{wantSpecID}
		b.Map, b.Nested = map[string]specID{"a": wantSpecID}, [][]specName{{"x"}, nil}
		b.Moneys, b.MMoney = []specMoney{money}, map[string]specMoney{"fee": money}
		return s.Ok
	})
	require.NoError(t, err)
	const m, id = `{"amount":5,"currency":"NGN"}`, `"` + specIDHex + `"`
	assert.Equal(t, `{"money":`+m+`,"ptr":`+m+`,"point":[1,2.5],"order":{"id":`+id+`,"total":`+m+`,"tags":[`+id+`]},`+
		`"ids":[`+id+`],"pids":[`+id+`,null],"array":[`+id+`],"map":{"a":`+id+`},"nested":[["x"],[]],"moneys":[`+m+`],"mmoney":{"fee":`+m+`}}`,
		strings.TrimSpace(string(resp.Body)))

	t.Run("empty lists, maps and pointers", func(t *testing.T) {
		type empty struct {
			Ok struct {
				Body struct {
					IDs    []specID          `json:"ids" spec:"spec-id"`
					Map    map[string]specID `json:"map" spec:"spec-id"`
					Ptr    *specMoney        `json:"ptr" spec:"spec-money"`
					Points []specPoint       `json:"points" spec:"spec-point"`
				}
			}
		}
		resp, err := sendSpecResponse(t, func(s *empty) any { return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, `{"ids":[],"map":{},"ptr":null,"points":[]}`, strings.TrimSpace(string(resp.Body)))
	})

	t.Run("the JSON form's rules are checked", func(t *testing.T) {
		type list struct {
			Ok struct {
				Body struct {
					V []specMoney `json:"v" spec:"spec-money"`
				}
			}
		}
		var sendErr error
		m := NewRouter()
		m.RegisterSpec(specKindSpecs()...)
		m.Get("/t", RouteOptions{Schema: &list{}, Handler: func(c Context) error {
			var s list
			s.Ok.Body.V = []specMoney{money, {5, "XYZ"}}
			sendErr = c.Send(200, s.Ok)
			return sendErr
		}})
		resp, _ := m.Test(TestOptions{Method: "GET", Path: "/t"})
		assert.Equal(t, 500, resp.StatusCode)
		require.Error(t, sendErr)
		assert.Contains(t, sendErr.Error(), "value XYZ not in allowed options at response Body(v.1.currency)")
	})

	t.Run("whole body", func(t *testing.T) {
		type one struct {
			Ok struct {
				Body specMoney `spec:"spec-money"`
			}
		}
		resp, err := sendSpecResponse(t, func(s *one) any { s.Ok.Body = money; return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, m, strings.TrimSpace(string(resp.Body)))

		// Another response type can't be written through the spec.
		type other struct {
			Body string
		}
		resp, _ = sendSpecResponse(t, func(s *one) any { return other{"x"} })
		assert.Equal(t, 500, resp.StatusCode)
	})

	t.Run("a spec without Encode or Decode is a server fault", func(t *testing.T) {
		type empty struct {
			Request struct {
				Body struct {
					V specName `json:"v" spec:"none"`
				}
			}
			Ok struct {
				Body struct {
					V specName `json:"v" spec:"none"`
				}
			}
		}
		m := NewRouter()
		m.RegisterSpec(DefineCustomSpec(SpecDefinition[specName, string]{SpecID: "none"}))
		m.Get("/t", RouteOptions{Schema: &empty{}, Handler: func(c Context) error { return c.Send(200, empty{}.Ok) }})
		resp, _ := m.Test(TestOptions{Method: "GET", Path: "/t"})
		assert.Equal(t, 500, resp.StatusCode)
	})
}

func TestCustomSpecResponse_Default(t *testing.T) {
	type schema struct {
		Ok struct {
			Body struct {
				Tags specTags  `json:"tags" spec:"spec-tags" default:"a,b"`
				Ptr  *specName `json:"ptr" spec:"spec-name" default:"deposit"`
				Name specName  `json:"name" spec:"spec-name" default:"alice"`
			}
		}
	}

	t.Run("an empty field takes the default", func(t *testing.T) {
		resp, err := sendSpecResponse(t, func(s *schema) any { return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, `{"tags":"a,b","ptr":"deposit","name":"alice"}`, string(resp.Body))
	})

	t.Run("a set field wins", func(t *testing.T) {
		resp, err := sendSpecResponse(t, func(s *schema) any {
			s.Ok.Body.Tags = specTags{"x"}
			s.Ok.Body.Name = "bob"
			return s.Ok
		})
		require.NoError(t, err)
		assert.Equal(t, `{"tags":"x","ptr":"deposit","name":"bob"}`, string(resp.Body))
	})

	t.Run("header", func(t *testing.T) {
		type header struct {
			Ok struct {
				Header struct {
					V specName `json:"x-v" spec:"spec-name" default:"dflt"`
				}
				Body string
			}
		}
		resp, err := sendSpecResponse(t, func(s *header) any { return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, "dflt", resp.HeaderMap.Get("x-v"))
	})

	t.Run("a default tag on a plain pointer or slice doesn't panic", func(t *testing.T) {
		type plain struct {
			Ok struct {
				Body struct {
					P *string  `json:"p" default:"x"`
					S []string `json:"s" default:"x"`
				}
			}
		}
		resp, err := sendSpecResponse(t, func(s *plain) any { return s.Ok })
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, `{"p":"x","s":[]}`, string(resp.Body))
	})
}

// Rules treat a named type like its plain type, with or without a spec.
func TestSend_RulesOnNamedTypes(t *testing.T) {
	type schema struct {
		Ok struct {
			Body struct {
				Min   specName  `json:"min" validate:"min=3"`
				Email specName  `json:"email" validate:"email"`
				Num   specCents `json:"num" validate:"min=3"`
				Ptr   *specName `json:"ptr" validate:"min=3"`
			}
		}
	}
	short := specName("ab")

	t.Run("valid values pass", func(t *testing.T) {
		ok := specName("abc")
		resp, err := sendSpecResponse(t, func(s *schema) any {
			s.Ok.Body.Min, s.Ok.Body.Email, s.Ok.Body.Num, s.Ok.Body.Ptr = "abc", "a@b.co", 5, &ok
			return s.Ok
		})
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, `{"min":"abc","email":"a@b.co","num":5,"ptr":"abc"}`, string(resp.Body))
	})

	t.Run("invalid values fail", func(t *testing.T) {
		resp, _ := sendSpecResponse(t, func(s *schema) any {
			s.Ok.Body.Min, s.Ok.Body.Email, s.Ok.Body.Num, s.Ok.Body.Ptr = "abc", "a@b.co", 5, &short
			return s.Ok
		})
		assert.Equal(t, 500, resp.StatusCode, "a response that breaks its own schema is a server error")
	})
}

type zeroWhenSeven struct{ N int }

func (z zeroWhenSeven) IsZero() bool { return z.N == 7 }

type zeroWhenSevenPtr struct{ N int }

func (z *zeroWhenSevenPtr) IsZero() bool { return z != nil && z.N == 7 }

type omitZeroFields struct {
	Keep    int               `json:"keep"`
	Time    time.Time         `json:"time,omitzero"`
	PTime   *time.Time        `json:"ptime,omitzero"`
	Struct  struct{ A int }   `json:"struct,omitzero"`
	Array   [2]int            `json:"array,omitzero"`
	Int     int               `json:"int,omitzero"`
	Uint    uint              `json:"uint,omitzero"`
	Float   float64           `json:"float,omitzero"`
	Str     string            `json:"str,omitzero"`
	Bool    bool              `json:"bool,omitzero"`
	Ptr     *int              `json:"ptr,omitzero"`
	Slice   []string          `json:"slice,omitzero"`
	Map     map[string]int    `json:"map,omitzero"`
	Any     any               `json:"any,omitzero"`
	Value   zeroWhenSeven     `json:"value,omitzero"`
	Pointer zeroWhenSevenPtr  `json:"pointer,omitzero"`
	PPtr    *zeroWhenSevenPtr `json:"pptr,omitzero"`
	Both    string            `json:"both,omitempty,omitzero"`
}

// omitzero gives the same output as encoding/json.
func TestSend_OmitZeroMatchesEncodingJSON(t *testing.T) {
	zero := 0
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := map[string]omitZeroFields{
		"all zero": {},
		"all set": {
			Keep: 1, Time: now, PTime: &now, Struct: struct{ A int }{1}, Array: [2]int{1}, Int: 1, Uint: 1, Float: 1,
			Str: "s", Bool: true, Ptr: &zero, Slice: []string{"a"}, Map: map[string]int{"a": 1}, Any: 1,
			Value: zeroWhenSeven{1}, Pointer: zeroWhenSevenPtr{1}, PPtr: &zeroWhenSevenPtr{1}, Both: "b",
		},
		"a pointer to zero is kept":     {Ptr: &zero},
		"a pointer to zero time is out": {PTime: &time.Time{}},
		"empty but not nil is kept":     {Slice: []string{}, Map: map[string]int{}},
		"any holding zero is kept":      {Any: time.Time{}},
		"IsZero decides":                {Value: zeroWhenSeven{7}, Pointer: zeroWhenSevenPtr{7}, PPtr: &zeroWhenSevenPtr{7}},
		"IsZero says not zero":          {Value: zeroWhenSeven{0}, Pointer: zeroWhenSevenPtr{0}, PPtr: &zeroWhenSevenPtr{0}},
	}

	type typed struct {
		Ok struct{ Body omitZeroFields }
	}
	type schemaless struct {
		Ok struct {
			Body struct {
				W any `json:"w"`
			}
		}
	}

	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			want, err := json.Marshal(v)
			require.NoError(t, err)

			resp, err := sendSpecResponse(t, func(s *typed) any { s.Ok.Body = v; return s.Ok })
			require.NoError(t, err)
			assert.Equal(t, string(want), string(resp.Body), "with schema rules")

			resp, err = sendSpecResponse(t, func(s *schemaless) any { s.Ok.Body.W = v; return s.Ok })
			require.NoError(t, err)
			assert.Equal(t, `{"w":`+string(want)+`}`, string(resp.Body), "held in an any field")
		})
	}
}

// A [N]byte field is base64 on the wire, as OpenAPI documents it, so a client can
// send back what it was sent.
func TestByteArrayField_Response(t *testing.T) {
	b := [4]byte{1, 2, 3, 4}
	enc := base64.StdEncoding.EncodeToString(b[:])
	type schema struct {
		Ok struct {
			Body struct {
				V [4]byte            `json:"v"`
				P *[4]byte           `json:"p"`
				N specBytes          `json:"n"`
				L [][4]byte          `json:"l"`
				M map[string][4]byte `json:"m"`
				A any                `json:"a"`
				S []byte             `json:"s"`
				I [2]int             `json:"i"`
			}
		}
	}

	t.Run("every shape is base64", func(t *testing.T) {
		resp, err := sendSpecResponse(t, func(s *schema) any {
			o := &s.Ok.Body
			o.V, o.P, o.N, o.L, o.M, o.A, o.S, o.I = b, &b, specBytes(b), [][4]byte{b}, map[string][4]byte{"k": b}, b, b[:], [2]int{1, 2}
			return s.Ok
		})
		require.NoError(t, err)
		want := fmt.Sprintf(`{"v":%[1]q,"p":%[1]q,"n":%[1]q,"l":[%[1]q],"m":{"k":%[1]q},"a":%[1]q,"s":%[1]q,"i":[1,2]}`, enc)
		assert.Equal(t, want, string(resp.Body))
	})

	t.Run("a zero array is base64 too", func(t *testing.T) {
		resp, err := sendSpecResponse(t, func(s *schema) any { return s.Ok })
		require.NoError(t, err)
		assert.Contains(t, string(resp.Body), `"v":"AAAAAA=="`)
		assert.Contains(t, string(resp.Body), `"p":null`)
	})

	t.Run("a request binds what a response sent, and OpenAPI agrees", func(t *testing.T) {
		type echo struct {
			Request struct {
				Body struct {
					V [4]byte `json:"v"`
				}
			}
			Ok struct {
				Body struct {
					V [4]byte `json:"v"`
				}
			}
		}
		r := NewRouter()
		r.Post("/e", RouteOptions{Schema: &echo{}, Handler: func(c Context) error {
			s, err := ValidateAndBind[echo](c)
			if err != nil {
				return err
			}
			s.Ok.Body.V = s.Request.Body.V
			return c.Send(200, s.Ok)
		}})
		sent := `{"v":"` + enc + `"}`
		resp, err := r.Test(TestOptions{Method: "POST", Path: "/e", Headers: map[string]string{"Content-Type": "application/json"}, Body: strings.NewReader(sent)})
		require.NoError(t, err)
		assert.Equal(t, sent, string(resp.Body))

		spec := specJSON(t, r, DocsOptions{})
		prop := dig(t, spec, "paths", "/e", "post", "requestBody", "content", "application/json", "schema", "properties", "v").(map[string]any)
		assert.Equal(t, "string", prop["type"])
		assert.Equal(t, "byte", prop["format"])
	})
}

func TestGF05_PointerHeadersWriteTheirValue(t *testing.T) {
	type S struct {
		Ok struct {
			Header struct {
				V *string `json:"x-v"`
				I *int    `json:"x-i"`
				N *string `json:"x-n"`
				D *string `json:"x-d" default:"dflt"`
			}
			Cookie struct {
				A *string `json:"a"`
				B *string `json:"b"`
			}
		}
	}
	v, i := "val", 7
	r := NewRouter()
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
		var s S
		s.Ok.Header.V, s.Ok.Header.I = &v, &i
		s.Ok.Cookie.A = &v
		return c.Send(200, s.Ok)
	}}))
	resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	frEqual(t, `"val" "7" "" "dflt"`, fmt.Sprintf("%q %q %q %q", resp.Header("x-v"), resp.Header("x-i"), resp.Header("x-n"), resp.Header("x-d")))
	assert.Contains(t, resp.Header("set-cookie"), "a=val")
	assert.NotContains(t, resp.Header("set-cookie"), "b=")

	// A *time.Time writes the time, and a nil one writes nothing.
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	type T struct {
		Ok struct {
			Header struct {
				P *time.Time `json:"x-p"`
				N *time.Time `json:"x-n"`
				D *time.Time `json:"x-d" default:"2026-02-03T00:00:00Z"`
				Z time.Time  `json:"x-z" default:"2026-02-04T00:00:00Z"`
			}
		}
	}
	r = NewRouter()
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &T{}, Handler: func(c Context) error {
		var s T
		s.Ok.Header.P = &at
		return c.Send(200, s.Ok)
	}}))
	resp, err = r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	frEqual(t, `"2026-01-02T03:04:05Z" "" "2026-02-03T00:00:00Z" "2026-02-04T00:00:00Z"`, fmt.Sprintf("%q %q %q %q", resp.Header("x-p"), resp.Header("x-n"), resp.Header("x-d"), resp.Header("x-z")))

	// A required pointer that is nil still fails.
	type R struct {
		Ok struct {
			Header struct {
				S *string    `json:"x-s" validate:"required"`
				T *time.Time `json:"x-t" validate:"required"`
			}
		}
	}
	r = NewRouter()
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &R{}, Handler: func(c Context) error {
		var s R
		return c.Send(200, s.Ok)
	}}))
	resp, err = r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	frEqual(t, 500, resp.Code())

	type L struct {
		Ok struct {
			Header struct {
				L []string `json:"x-l"`
			}
		}
	}
	if msg := frPanics(func() { frRegister[L](NewRouter()) }); !strings.Contains(msg, "can't be written as text") {
		t.Fatalf("a slice header registered: %q", msg)
	}
}

func TestGF06_DefaultsInResponseBodies(t *testing.T) {
	frEqual(t, `{"t":"2026-01-10T00:00:00Z","p":"2026-01-11T00:00:00Z","i":4,"d":"2026-01-12"}`, frSend(t, struct {
		T time.Time  `json:"t" default:"2026-01-10T00:00:00Z"`
		P *time.Time `json:"p" default:"2026-01-11T00:00:00Z"`
		I *int       `json:"i" default:"4"`
		D time.Time  `json:"d" default:"2026-01-12" pattern:"2006-01-02"`
	}{}))
}

// A *time.Time was written by its own MarshalJSON, ignoring the field's
// pattern. It now uses the pattern, as a time.Time does.
func TestPointerTimesUseTheirPattern(t *testing.T) {
	at := time.Date(2026, 11, 28, 10, 0, 0, 123456789, time.UTC)
	frEqual(t, `{"required":"2026-11-28T10:00:00Z","optional":"2026-11-28T10:00:00Z"}`, frSend(t, struct {
		Required time.Time  `json:"required" validate:"required" pattern:"2006-01-02T15:04:05Z07:00"`
		Optional *time.Time `json:"optional" pattern:"2006-01-02T15:04:05Z07:00"`
	}{Required: at, Optional: &at}))
	frEqual(t, `{"day":"2026-11-28","unset":null,"plain":"2026-11-28T10:00:00.123456789Z"}`, frSend(t, struct {
		Day   *time.Time `json:"day" pattern:"2006-01-02"`
		Unset *time.Time `json:"unset" pattern:"2006-01-02"`
		Plain *time.Time `json:"plain"`
	}{Day: &at, Plain: &at}))
}

// sendSpecAs sends val through a spec whose JSON form is W.
func sendSpecAs[W any](t *testing.T, val W) (int, string) {
	t.Helper()
	type S struct {
		Ok struct {
			Body struct {
				V specName `json:"v" spec:"s"`
			}
		}
	}
	r := NewRouter()
	r.RegisterSpec(DefineCustomSpec(SpecDefinition[specName, W]{SpecID: "s",
		Encode: func(specName) (W, error) { return val, nil },
		Decode: func(W) (specName, error) { return "", nil }}))
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
		return c.Send(200, S{}.Ok)
	}}))
	resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	return resp.Code(), strings.TrimSpace(string(resp.Body))
}

func TestGF21_NumberSpecsAreNotQuoted(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for want, send := range map[string]func() (int, string){
		`{"v":7}`:                      func() (int, string) { return sendSpecAs(t, 7) },
		`{"v":12.5}`:                   func() (int, string) { return sendSpecAs(t, 12.5) },
		`{"v":true}`:                   func() (int, string) { return sendSpecAs(t, true) },
		`{"v":"7"}`:                    func() (int, string) { return sendSpecAs(t, "7") },
		`{"v":12.50}`:                  func() (int, string) { return sendSpecAs(t, json.Number("12.50")) },
		`{"v":"2026-12-04T10:00:00Z"}`: func() (int, string) { return sendSpecAs(t, at) },
		`{"v":"SGk="}`:                 func() (int, string) { return sendSpecAs(t, []byte("Hi")) },
		`{"v":[1,2]}`:                  func() (int, string) { return sendSpecAs(t, []int{1, 2}) },
		`{"v":[]}`:                     func() (int, string) { return sendSpecAs(t, []int(nil)) },
		`{"v":{"a":1}}`:                func() (int, string) { return sendSpecAs(t, map[string]int{"a": 1}) },
		`{"v":{}}`:                     func() (int, string) { return sendSpecAs(t, map[string]int(nil)) },
		`{"v":null}`:                   func() (int, string) { return sendSpecAs[*string](t, nil) },
		`{"v":[1,"x"]}`:                func() (int, string) { return sendSpecAs[any](t, []any{1, "x"}) },
		`{"v":{"amount":5,"currency":"NGN"}}`: func() (int, string) {
			return sendSpecAs(t, specMoneyJSON{5, "NGN"})
		},
	} {
		code, got := send()
		frEqual(t, "200 "+want, fmt.Sprint(code, " ", got))
	}
	// A value that can't be written as its JSON form, or breaks its rules, is the
	// server's bug.
	for name, send := range map[string]func() (int, string){
		"not a number":  func() (int, string) { return sendSpecAs(t, math.NaN()) },
		"an object":     func() (int, string) { return sendSpecAs(t, json.Number(` {"admin":true}`)) },
		"an array":      func() (int, string) { return sendSpecAs(t, json.Number("\n[1]")) },
		"trailing text": func() (int, string) { return sendSpecAs(t, json.Number("1 ")) },
		"invalid JSON":  func() (int, string) { return sendSpecAs(t, json.RawMessage(`{`)) },
		"broken rule":   func() (int, string) { return sendSpecAs(t, specMoneyJSON{5, "XYZ"}) },
	} {
		code, _ := send()
		frEqual(t, name+" 500", fmt.Sprint(name, " ", code))
	}

	type Num struct {
		Ok struct {
			Body struct {
				A json.Number `json:"a"`
			}
		}
	}
	nr := NewRouter()
	nr.Get("/n", DefineHandler(RouteOptions{Info: frInfo, Schema: &Num{}, Handler: func(c Context) error {
		var s Num
		s.Ok.Body.A = json.Number(c.Query("v"))
		return c.Send(200, s.Ok)
	}}))
	for v, want := range map[string]int{"12.5": 200, "%20%7B%22admin%22%3Atrue%7D": 500, "%0A%5B1%5D": 500} {
		resp, err := nr.Test(TestOptions{Method: "GET", Path: "/n?v=" + v})
		require.NoError(t, err)
		frEqual(t, fmt.Sprint(v, " ", want), fmt.Sprint(v, " ", resp.Code()))
	}

	type Top struct {
		Ok struct {
			Body int `spec:"num"`
		}
	}
	r := frSpecRouter()
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &Top{}, Handler: func(c Context) error {
		var s Top
		s.Ok.Body = 7
		return c.Send(200, s.Ok)
	}}))
	resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	frEqual(t, "7", strings.TrimSpace(string(resp.Body)))
}

type frBase struct {
	ID string `json:"id"`
}

func TestGF22_NilPointerBodyIsNull(t *testing.T) {
	frEqual(t, "null", frSend(t, (*frBase)(nil)))

	type R struct {
		Ok struct {
			Body *frBase `validate:"required"`
		}
	}
	r := NewRouter()
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &R{}, Handler: func(c Context) error {
		var s R
		return c.Send(200, s.Ok)
	}}))
	resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	frEqual(t, 500, resp.Code())
}

// A nil or zero cookie wrote an empty "Set-Cookie:" line. It now writes
// nothing, and a cookie with no valid name is an error.
func TestNilCookieObjectsWriteNothing(t *testing.T) {
	type S struct {
		Ok struct {
			Cookie struct {
				P *http.Cookie `json:"p"`
				V http.Cookie  `json:"v"`
			}
		}
	}
	type R struct {
		Ok struct {
			Cookie struct {
				P *http.Cookie `json:"p" validate:"required"`
			}
		}
	}
	type B struct {
		Ok struct {
			Cookie struct {
				S string `json:"bad name"`
			}
		}
	}
	r := NewRouter()
	send := func(path string, schema any, ok func() any) {
		r.Get(path, DefineHandler(RouteOptions{Info: frInfo, Schema: schema, Handler: func(c Context) error {
			return c.Send(200, ok())
		}}))
	}
	send("/unset", &S{}, func() any { return S{}.Ok })
	send("/set", &S{}, func() any {
		var s S
		s.Ok.Cookie.P = &http.Cookie{Name: "p", Value: "1"}
		s.Ok.Cookie.V = http.Cookie{Name: "v", MaxAge: -1}
		return s.Ok
	})
	send("/no-name", &S{}, func() any {
		var s S
		s.Ok.Cookie.P = &http.Cookie{Value: "1"}
		return s.Ok
	})
	send("/required", &R{}, func() any { return R{}.Ok })
	send("/bad-name", &B{}, func() any {
		var s B
		s.Ok.Cookie.S = "1"
		return s.Ok
	})

	for path, want := range map[string]struct {
		code    int
		cookies string
	}{
		"/unset":    {200, "[]"},
		"/set":      {200, `["p=1" "v=; Max-Age=0"]`},
		"/no-name":  {500, "[]"},
		"/required": {500, "[]"},
		"/bad-name": {500, "[]"},
	} {
		resp, err := r.Test(TestOptions{Method: "GET", Path: path})
		require.NoError(t, err)
		cookies := slices.Sorted(slices.Values(resp.HeaderMap.Values("Set-Cookie")))
		if got := fmt.Sprintf("%q", cookies); resp.Code() != want.code || got != want.cookies {
			t.Errorf("GET %s: got %d %s, want %d %s", path, resp.Code(), got, want.code, want.cookies)
		}
	}
}

// Audit API-01: ClientError and ServerError answer the 4xx and 5xx codes that
// have no block of their own, ahead of Err, and a 4xx never uses Redirect.
func TestAuditStatusRangeBlocks(t *testing.T) {
	type Ranges struct {
		Redirect struct {
			Header struct {
				Location string `json:"Location" validate:"required"`
			}
		}
		ClientError struct {
			Body struct {
				Client string `json:"client" validate:"required"`
			}
		}
		ServerError struct {
			Body struct {
				Server string `json:"server" validate:"required"`
			}
		}
		Err struct {
			Body struct {
				Message string `json:"message" validate:"required"`
			}
		}
	}
	type RedirectAndErr struct {
		Redirect struct {
			Header struct {
				Location string `json:"Location" validate:"required"`
			}
		}
		Err struct {
			Body struct {
				Message string `json:"message" validate:"required"`
			}
		}
	}
	r := NewRouter()
	r.Get("/ranges", DefineHandler(RouteOptions{Info: frInfo, Schema: &Ranges{}, Handler: func(c Context) error {
		var s Ranges
		s.ClientError.Body.Client = "c"
		s.ServerError.Body.Server = "s"
		if c.Query("code") == "404" {
			return c.Send(404, s.ClientError)
		}
		return c.Send(503, s.ServerError)
	}}))
	r.Get("/err", DefineHandler(RouteOptions{Info: frInfo, Schema: &RedirectAndErr{}, Handler: func(c Context) error {
		var s RedirectAndErr
		s.Err.Body.Message = "gone"
		return c.Send(404, s.Err)
	}}))
	for path, want := range map[string]string{
		"/ranges?code=404": `404 {"client":"c"}`,
		"/ranges?code=503": `503 {"server":"s"}`,
		"/err":             `404 {"message":"gone"}`,
	} {
		p, q, _ := strings.Cut(path, "?")
		opts := TestOptions{Method: "GET", Path: p}
		if q != "" {
			k, v, _ := strings.Cut(q, "=")
			opts.Query = map[string]string{k: v}
		}
		resp, err := r.Test(opts)
		require.NoError(t, err)
		assert.Equal(t, want, fmt.Sprint(resp.Code(), " ", strings.TrimSpace(resp.BodyString())), path)
	}
}

// Audit API-02: a status block with nothing in it (NoContent struct{}) is a
// response of its own: Send and SendStream use its status, and the OpenAPI
// document lists it.
func TestAuditEmptyResponseBlocks(t *testing.T) {
	type S struct {
		Ok        struct{}
		NoContent struct{}
	}
	r := NewRouter()
	r.Delete("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
		var s S
		return c.Send(204, s.NoContent)
	}}))
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
		var s S
		return c.SendStream(200, s.Ok, func(w *bufio.Writer) error {
			_, err := w.WriteString("streamed")
			return err
		})
	}}))
	resp, err := r.Test(TestOptions{Method: "DELETE", Path: "/x"})
	require.NoError(t, err)
	assert.Equal(t, 204, resp.Code())
	resp, err = r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	assert.Equal(t, "200 streamed", fmt.Sprint(resp.Code(), " ", resp.BodyString()))

	compiled := NewRouter().(*serveMux).compileSchema(&S{}, Info{})
	compiled.specs.normalize("DELETE", "/x")
	assert.Equal(t, "No Content Response", compiled.specs.Responses["204"].Description)
	assert.Equal(t, "OK Response", compiled.specs.Responses["200"].Description)
}

// Audit SEC-09: a response content type no body parser handles is the
// server's mistake, a 500, not the client's.
func TestAuditMissingResponseSerializerIsServerError(t *testing.T) {
	type S struct {
		Ok struct {
			Header struct {
				ContentType string `json:"content-type" default:"application/x-gofi-none"`
			}
			Body struct {
				Name string `json:"name"`
			}
		}
	}
	r := NewRouter()
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
		var s S
		s.Ok.Body.Name = "x"
		return c.Send(200, s.Ok)
	}}))
	resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	assert.Equal(t, 500, resp.Code(), resp.BodyString())
}

type auditRegion string

// Audit API-09: response headers and cookies treat the zero value of every
// primitive type as empty, so a default replaces it and a value already set by
// middleware is kept; a nil pointer cookie takes its default or is checked for
// presence; a nil or zero http.Cookie runs only the presence rules.
func TestAuditResponseDefaultsAndCookies(t *testing.T) {
	type Headers struct {
		Ok struct {
			Header struct {
				Count  int64       `json:"X-Count" default:"5"`
				Ratio  float32     `json:"X-Ratio" default:"0.5"`
				Flag   bool        `json:"X-Flag" default:"true"`
				Region auditRegion `json:"X-Region" default:"eu"`
				Kept   uint8       `json:"X-Kept"`
			}
		}
	}
	type Cookies struct {
		Ok struct {
			Cookie struct {
				Theme *string      `json:"theme" default:"dark"`
				Lang  *string      `json:"lang" validate:"required"`
				Mail  *http.Cookie `json:"mail" validate:"email"`
				Tag   http.Cookie  `json:"tag" validate:"email"`
			}
		}
	}
	r := NewRouter()
	r.Use(func(c Context) error {
		c.(*context).fctx.Response.Header.Set("X-Kept", "7")
		return c.Next()
	})
	r.Get("/headers", DefineHandler(RouteOptions{Info: frInfo, Schema: &Headers{}, Handler: func(c Context) error {
		return c.Send(200, Headers{}.Ok)
	}}))
	r.Get("/cookies", DefineHandler(RouteOptions{Info: frInfo, Schema: &Cookies{}, Handler: func(c Context) error {
		var s Cookies
		lang := "en"
		s.Ok.Cookie.Lang = &lang
		return c.Send(200, s.Ok)
	}}))
	r.Get("/missing", DefineHandler(RouteOptions{Info: frInfo, Schema: &Cookies{}, Handler: func(c Context) error {
		return c.Send(200, Cookies{}.Ok)
	}}))

	resp, err := r.Test(TestOptions{Method: "GET", Path: "/headers"})
	require.NoError(t, err)
	assert.Equal(t, 200, resp.Code(), resp.BodyString())
	for name, want := range map[string]string{"X-Count": "5", "X-Ratio": "0.5", "X-Flag": "true", "X-Region": "eu", "X-Kept": "7"} {
		assert.Equal(t, []string{want}, resp.HeaderMap.Values(name), name)
	}

	resp, err = r.Test(TestOptions{Method: "GET", Path: "/cookies"})
	require.NoError(t, err)
	assert.Equal(t, 200, resp.Code(), resp.BodyString())
	assert.Equal(t, `["lang=en" "theme=dark"]`, fmt.Sprintf("%q", slices.Sorted(slices.Values(resp.HeaderMap.Values("Set-Cookie")))))

	resp, err = r.Test(TestOptions{Method: "GET", Path: "/missing"})
	require.NoError(t, err)
	assert.Equal(t, 500, resp.Code(), "a nil required cookie")
}

// auditTagged has MarshalJSON on its pointer only.
type auditTagged struct{ N int }

func (p *auditTagged) MarshalJSON() ([]byte, error) { return []byte(fmt.Sprintf(`"n=%d"`, p.N)), nil }

// auditCounted counts how often its rule runs.
type auditCounted struct{ calls *int }

func (auditCounted) Name() string { return "counted" }
func (r auditCounted) Rule(ValidatorContext) func(val any) error {
	return func(any) error {
		*r.calls++
		return nil
	}
}

// Audit API-09: a MarshalJSON declared on the pointer is used for values of
// the type wherever they sit, as encoding/json v2 does, not only when the
// value happens to be addressable. An unnamed struct that embeds such a type
// has the method too (council CR-05).
func TestAuditJSONEncodePointerReceiverMarshaler(t *testing.T) {
	type S struct {
		Ok struct {
			Body struct {
				V auditTagged            `json:"v"`
				P *auditTagged           `json:"p"`
				L []auditTagged          `json:"l"`
				M map[string]auditTagged `json:"m"`
				A any                    `json:"a"`
				E any                    `json:"e"`
				U any                    `json:"u"`
				T struct{ auditTagged }  `json:"t"`
			}
		}
	}
	for _, byPointer := range []bool{false, true} {
		r := NewRouter()
		r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
			var s S
			b := &s.Ok.Body
			b.V, b.P, b.L = auditTagged{1}, &auditTagged{2}, []auditTagged{{3}}
			b.M, b.A = map[string]auditTagged{"k": {4}}, auditTagged{5}
			b.E, b.U = struct{ auditTagged }{auditTagged{6}}, []struct{ auditTagged }{{auditTagged{7}}}
			b.T = struct{ auditTagged }{auditTagged{8}}
			if byPointer {
				return c.Send(200, &s.Ok)
			}
			return c.Send(200, s.Ok)
		}}))
		resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
		require.NoError(t, err)
		assert.Equal(t, `200 {"v":"n=1","p":"n=2","l":["n=3"],"m":{"k":"n=4"},"a":"n=5","e":"n=6","u":["n=7"],"t":"n=8"}`, fmt.Sprint(resp.Code(), " ", resp.BodyString()), "sent by pointer: %v", byPointer)
	}
}

// Audit API-09: the rules on a pointer field run once, on the value it points to.
func TestAuditJSONEncodeValidatesPointerOnce(t *testing.T) {
	type S struct {
		Ok struct {
			Body struct {
				P *int `json:"p" validate:"counted"`
				A any  `json:"a" validate:"counted"`
			}
		}
	}
	var calls int
	r := NewRouter()
	r.RegisterValidator(auditCounted{&calls})
	r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
		var s S
		n := 1
		s.Ok.Body.P, s.Ok.Body.A = &n, &n
		return c.Send(200, s.Ok)
	}}))
	resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
	require.NoError(t, err)
	assert.Equal(t, `200 {"p":1,"a":1}`, fmt.Sprint(resp.Code(), " ", resp.BodyString()))
	assert.Equal(t, 2, calls, "one call for each field")
}

// Audit API-09: a value that nests too deeply, such as one that contains
// itself, is a server error rather than a stack overflow.
func TestAuditJSONEncodeDepthLimit(t *testing.T) {
	type S struct {
		Ok struct {
			Body struct {
				V any `json:"v"`
			}
		}
	}
	nested := func(levels int) any {
		var v any = "leaf"
		for range levels {
			v = []any{v}
		}
		return v
	}
	cyclicMap := map[string]any{}
	cyclicMap["self"] = cyclicMap
	cyclicSlice := []any{nil}
	cyclicSlice[0] = cyclicSlice
	var selfPointer any
	selfPointer = &selfPointer
	for name, tc := range map[string]struct {
		value any
		code  int
	}{
		"300 levels":     {nested(300), 200},
		"2000 levels":    {nested(2000), 500},
		"cyclic map":     {cyclicMap, 500},
		"cyclic slice":   {cyclicSlice, 500},
		"self reference": {selfPointer, 500},
	} {
		r := NewRouter()
		r.Get("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error {
			var s S
			s.Ok.Body.V = tc.value
			return c.Send(200, s.Ok)
		}}))
		resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
		require.NoError(t, err)
		assert.Equal(t, tc.code, resp.Code(), name)
	}
}

func TestAuditExpectationFailedSpellings(t *testing.T) {
	type Current struct {
		ExpectationFailed struct {
			Body struct {
				Reason string `json:"reason" validate:"required"`
			}
		}
	}
	type Legacy struct {
		ExpectiationFailed struct {
			Body struct {
				Reason string `json:"reason" validate:"required"`
			}
		}
	}
	type Both struct {
		ExpectationFailed struct {
			Body struct {
				Reason string `json:"reason" validate:"required"`
			}
		}
		ExpectiationFailed struct {
			Body struct {
				Code int `json:"code"`
			}
		}
	}
	send := func(schema any, body any) *InjectResponse {
		t.Helper()
		r := NewRouter()
		r.Get("/x", RouteOptions{Schema: schema, Handler: func(c Context) error {
			return c.Send(417, body)
		}})
		resp, err := r.Test(TestOptions{Method: "GET", Path: "/x"})
		require.NoError(t, err)
		return resp
	}

	// Each spelling's block validates a 417 response: an empty reason fails
	// its required rule.
	var current Current
	assert.Equal(t, 500, send(&Current{}, current.ExpectationFailed).Code(), "ExpectationFailed")
	current.ExpectationFailed.Body.Reason = "no"
	assert.Equal(t, 417, send(&Current{}, current.ExpectationFailed).Code(), "ExpectationFailed")

	var legacy Legacy
	assert.Equal(t, 500, send(&Legacy{}, legacy.ExpectiationFailed).Code(), "ExpectiationFailed")
	legacy.ExpectiationFailed.Body.Reason = "no"
	assert.Equal(t, 417, send(&Legacy{}, legacy.ExpectiationFailed).Code(), "ExpectiationFailed")

	// When both are declared, a 417 resolves to ExpectationFailed.
	var both Both
	assert.Equal(t, 500, send(&Both{}, both.ExpectationFailed).Code(), "both")

	for _, schema := range []any{&Current{}, &Legacy{}} {
		r := NewRouter()
		r.Get("/x", RouteOptions{Schema: schema})
		spec := OpenAPISpec(r, DocsOptions{})
		resp, ok := (*spec.Paths)["/x"]["get"].Responses["417"]
		require.True(t, ok, "%T documents 417", schema)
		assert.Equal(t, "Expectation Failed Error", resp.Description)
	}
	assert.Equal(t, "Switching Protocols Response", statuses["SwitchingProtocols"][0].Description)
	assert.Equal(t, "Multiple Choices Response", statuses["MultipleChoices"][0].Description)
}
