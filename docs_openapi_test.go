package gofi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/michaelolof/gofi/fluid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func specJSON(t *testing.T, r Router, opts DocsOptions) map[string]any {
	t.Helper()
	raw, err := json.Marshal(OpenAPISpec(r, opts))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func dig(t *testing.T, v any, keys ...string) any {
	t.Helper()
	for _, k := range keys {
		m, ok := v.(map[string]any)
		require.True(t, ok, "expected object at %q in %v", k, v)
		v, ok = m[k]
		require.True(t, ok, "missing key %q in %v", k, m)
	}
	return v
}

type securedSchema struct {
	Ok struct {
		Body struct {
			ID string `json:"id"`
		}
	}
}

func securityRouter() Router {
	r := NewRouter()
	noop := func(c Context) error { return nil }
	r.Get("/projects", RouteOptions{Schema: &securedSchema{}, Handler: noop})
	r.Post("/login", RouteOptions{
		Info:    Info{Security: NoSecurity},
		Schema:  &securedSchema{},
		Handler: noop,
	})
	r.Get("/admin/keys", RouteOptions{
		Info:    Info{Security: []SecurityRequirement{{"AdminBearerAuth": nil}}},
		Schema:  &securedSchema{},
		Handler: noop,
	})
	return r
}

func securityOptions() DocsOptions {
	return DocsOptions{
		SecuritySchemes: map[string]any{
			"BearerAuth":      fluid.BearerAuth(),
			"AdminBearerAuth": fluid.BearerAuth(fluid.WithBearerFormat("")),
		},
		Security: []SecurityRequirement{{"BearerAuth": {}}},
	}
}

func TestOpenAPISpec_Security(t *testing.T) {
	spec := specJSON(t, securityRouter(), securityOptions())

	assert.Equal(t, []any{map[string]any{"BearerAuth": []any{}}}, spec["security"])

	schemes := dig(t, spec, "components", "securitySchemes").(map[string]any)
	assert.Equal(t, "bearer", dig(t, schemes, "BearerAuth", "scheme"))
	assert.Contains(t, schemes, "AdminBearerAuth")

	_, inherits := dig(t, spec, "paths", "/projects", "get").(map[string]any)["security"]
	assert.False(t, inherits, "a route without Info.Security inherits the default")

	assert.Equal(t, []any{}, dig(t, spec, "paths", "/login", "post", "security"))
	assert.Equal(t,
		[]any{map[string]any{"AdminBearerAuth": []any{}}},
		dig(t, spec, "paths", "/admin/keys", "get", "security"),
	)
}

func TestServeDocs_RejectsUndeclaredScheme(t *testing.T) {
	opts := securityOptions()
	delete(opts.SecuritySchemes, "AdminBearerAuth")
	opts.Views = []DocsView{{RoutePrefix: "/docs"}}

	err := ServeDocs(securityRouter(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `route GET /admin/keys requires security scheme "AdminBearerAuth"`)
}

func TestServeDocs_ViewSchemesAreMerged(t *testing.T) {
	opts := securityOptions()
	delete(opts.SecuritySchemes, "AdminBearerAuth")
	opts.Views = []DocsView{{
		RoutePrefix: "/docs",
		Components:  DocsComponent{SecuritySchemes: map[string]any{"AdminBearerAuth": fluid.BearerAuth()}},
	}}
	r := securityRouter()
	require.NoError(t, ServeDocs(r, opts))

	resp, err := r.Test(TestOptions{Method: "GET", Path: "/docs/q/openapi"})
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, json.Unmarshal(resp.Body, &spec))
	schemes := dig(t, spec, "components", "securitySchemes").(map[string]any)
	assert.Contains(t, schemes, "BearerAuth")
	assert.Contains(t, schemes, "AdminBearerAuth")
}

func TestOpenAPISpec_BoundsUseTypeKeywords(t *testing.T) {
	type schema struct {
		Request struct {
			Body struct {
				Name  string            `json:"name" validate:"min=2,max=80"`
				Tags  []string          `json:"tags" validate:"min=1,max=5"`
				Attrs map[string]string `json:"attrs" validate:"max=10"`
				Age   int               `json:"age" validate:"gte=18,lte=120"`
			}
		}
	}
	r := NewRouter()
	r.Post("/p", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }})
	props := dig(t, specJSON(t, r, DocsOptions{}), "paths", "/p", "post", "requestBody", "content", "application/json", "schema", "properties").(map[string]any)

	name := props["name"].(map[string]any)
	assert.Equal(t, 2.0, name["minLength"])
	assert.Equal(t, 80.0, name["maxLength"])
	assert.NotContains(t, name, "minimum")

	tags := props["tags"].(map[string]any)
	assert.Equal(t, 1.0, tags["minItems"])
	assert.Equal(t, 5.0, tags["maxItems"])

	attrs := props["attrs"].(map[string]any)
	assert.Equal(t, 10.0, attrs["maxProperties"])

	age := props["age"].(map[string]any)
	assert.Equal(t, 18.0, age["minimum"])
	assert.Equal(t, 120.0, age["maximum"])
	assert.NotContains(t, age, "minLength")
}

// A number example of NaN or ±Inf is dropped, as one that doesn't parse is,
// since JSON can't write it; the document still marshals (council CR-03).
func TestOpenAPISpec_NonFiniteExampleIsDropped(t *testing.T) {
	type schema struct {
		Request struct {
			Body struct {
				Rate  float64 `json:"rate" example:"NaN"`
				Ratio float32 `json:"ratio" example:"-Inf"`
				Spec  float64 `json:"spec" example:"1.5"`
			}
		}
	}
	r := NewRouter()
	r.Post("/p", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }})
	props := dig(t, specJSON(t, r, DocsOptions{}), "paths", "/p", "post", "requestBody", "content", "application/json", "schema", "properties").(map[string]any)
	assert.NotContains(t, props["rate"], "example")
	assert.NotContains(t, props["ratio"], "example")
	assert.Equal(t, 1.5, props["spec"].(map[string]any)["example"])
}

type timeLayoutSchema struct {
	Request struct {
		Body struct {
			At     time.Time `json:"at"`
			Day    time.Time `json:"day" pattern:"2006-01-02"`
			Custom time.Time `json:"custom" pattern:"02/01/2006 15:04"`
			Given  time.Time `json:"given" pattern:"02/01/2006 15:04" example:"25/12/2026 09:30"`
		}
	}
	Ok struct {
		Body struct {
			Custom time.Time `json:"custom" pattern:"02/01/2006 15:04"`
		}
	}
}

func TestOpenAPISpec_TimeLayouts(t *testing.T) {
	r := NewRouter()
	r.Post("/t", RouteOptions{Schema: &timeLayoutSchema{}, Handler: func(c Context) error { return nil }})
	props := dig(t, specJSON(t, r, DocsOptions{}), "paths", "/t", "post", "requestBody", "content", "application/json", "schema", "properties").(map[string]any)

	at := props["at"].(map[string]any)
	assert.Equal(t, "date-time", at["format"])
	assert.NotContains(t, at, "pattern")

	day := props["day"].(map[string]any)
	assert.Equal(t, "date", day["format"])
	assert.NotContains(t, day, "pattern")

	custom := props["custom"].(map[string]any)
	assert.NotContains(t, custom, "format")
	assert.NotContains(t, custom, "pattern")
	assert.Equal(t, "14/03/2026 15:04", custom["example"])

	assert.Equal(t, "25/12/2026 09:30", props["given"].(map[string]any)["example"])
}

func TestTimeLayout_StillParsesAndFormatsAtRuntime(t *testing.T) {
	r := NewRouter()
	r.Post("/t", RouteOptions{
		Schema: &timeLayoutSchema{},
		Handler: func(c Context) error {
			s, err := ValidateAndBind[timeLayoutSchema](c)
			if err != nil {
				return err
			}
			s.Ok.Body.Custom = s.Request.Body.Custom.Add(time.Hour)
			return c.Send(200, s.Ok)
		},
	})

	resp, err := r.Test(TestOptions{
		Method: "POST",
		Path:   "/t",
		Body:   strings.NewReader(`{"at":"2026-03-14T15:04:05Z","day":"2026-03-14","custom":"14/03/2026 15:04","given":"25/12/2026 09:30"}`),
	})
	require.NoError(t, err)
	require.Equal(t, 200, resp.Code(), resp.BodyString())
	assert.JSONEq(t, `{"custom":"14/03/2026 16:04"}`, resp.BodyString())
}

func TestOpenAPISpec_FreeFormRequestBodies(t *testing.T) {
	type rawSchema struct {
		Request struct {
			Body json.RawMessage `validate:"required" description:"Original provider JSON."`
		}
	}
	type anySchema struct {
		Request struct {
			Body any
		}
	}
	type noBodySchema struct {
		Request struct {
			Query struct {
				Q string `json:"q"`
			}
		}
	}
	r := NewRouter()
	noop := func(c Context) error { return nil }
	r.Post("/raw", RouteOptions{Schema: &rawSchema{}, Handler: noop})
	r.Post("/any", RouteOptions{Schema: &anySchema{}, Handler: noop})
	r.Get("/none", RouteOptions{Schema: &noBodySchema{}, Handler: noop})
	spec := specJSON(t, r, DocsOptions{})

	raw := dig(t, spec, "paths", "/raw", "post", "requestBody").(map[string]any)
	assert.Equal(t, true, raw["required"])
	assert.Equal(t,
		map[string]any{"description": "Original provider JSON."},
		dig(t, raw, "content", "application/json", "schema"),
	)

	anyBody := dig(t, spec, "paths", "/any", "post", "requestBody").(map[string]any)
	assert.Contains(t, dig(t, anyBody, "content").(map[string]any), "application/json")

	_, hasBody := dig(t, spec, "paths", "/none", "get").(map[string]any)["requestBody"]
	assert.False(t, hasBody, "a schema without Request.Body documents no request body")
}

func TestOpenAPISpec_ExampleAndDefaultOnSpecFields(t *testing.T) {
	type schema struct {
		Request struct {
			Query struct {
				Q specID `json:"q" spec:"spec-id" example:"0123456789abcdef0123456789abcdef"`
			}
			Body struct {
				Array  specID     `json:"array" spec:"spec-id" example:"0123456789abcdef0123456789abcdef" default:"0123456789abcdef0123456789abcdef"`
				Slice  specTags   `json:"slice" spec:"spec-tags" example:"a,b" default:"a,b"`
				Map    specLabels `json:"map" spec:"spec-labels" example:"k=v"`
				Ptr    *specName  `json:"ptr" spec:"spec-name" example:"deposit" default:"deposit"`
				Struct vendorType `json:"struct" spec:"custom" example:"hello"`
				Text   specCents  `json:"text" spec:"spec-cents" example:"12.34"`
				Count  specCents  `json:"count" spec:"spec-count" example:"5"`
				Name   specName   `json:"name" spec:"spec-name" example:"alice"`
				Plain  string     `json:"plain" example:"bob"`
			}
		}
	}
	r := NewRouter()
	r.RegisterSpec(specKindSpecs()...)
	r.Post("/s", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }})

	spec := specJSON(t, r, DocsOptions{})
	props := dig(t, spec, "paths", "/s", "post", "requestBody", "content", "application/json", "schema", "properties").(map[string]any)

	example := func(field string) any {
		t.Helper()
		return props[field].(map[string]any)["example"]
	}
	assert.Equal(t, "0123456789abcdef0123456789abcdef", example("array"))
	assert.Equal(t, "a,b", example("slice"))
	assert.Equal(t, "k=v", example("map"))
	assert.Equal(t, "deposit", example("ptr"))
	assert.Equal(t, "hello", example("struct"))
	assert.Equal(t, "12.34", example("text"), "the spec's Type says string, so the example is text")
	assert.EqualValues(t, 5, example("count"), "the spec's Type says integer, so the example is a number")
	assert.Equal(t, "alice", example("name"))
	assert.Equal(t, "bob", example("plain"))

	def := func(field string) any {
		t.Helper()
		return props[field].(map[string]any)["default"]
	}
	assert.Equal(t, "0123456789abcdef0123456789abcdef", def("array"))
	assert.Equal(t, "a,b", def("slice"))
	assert.Equal(t, "deposit", def("ptr"))

	raw, err := json.Marshal(dig(t, spec, "paths", "/s", "post", "parameters"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"example":"0123456789abcdef0123456789abcdef"`, "params keep their example too")
}

// A spec's JSON form decides what the document shows.
func TestOpenAPISpec_SpecJSONForms(t *testing.T) {
	type deadline struct{ at time.Time }
	type schema struct {
		Request struct {
			Query struct {
				ID    specID     `json:"id" spec:"spec-id"`
				Count *specCents `json:"count" spec:"spec-count" validate:"min=1,max=9" default:"3"`
			}
			Body struct {
				Money   specMoney            `json:"money" spec:"spec-money" validate:"required" description:"The price." example:"{\"amount\":5,\"currency\":\"NGN\"}"`
				Ptr     *specMoney           `json:"ptr" spec:"spec-money" deprecated:"true"`
				Must    *specMoney           `json:"must" spec:"spec-money" validate:"required"`
				Point   specPoint            `json:"point" spec:"spec-point" example:"[1,2]"`
				Bounded specTags             `json:"bounded" spec:"spec-tags" validate:"min=1,max=3"`
				IDs     []specID             `json:"ids" spec:"spec-id" validate:"min=1,max=3" example:"[\"a\"]"`
				PIDs    []*specID            `json:"pids" spec:"spec-id"`
				Map     map[string]specMoney `json:"map" spec:"spec-money"`
				Nested  [][]specName         `json:"nested" spec:"spec-name"`
				PName   *specName            `json:"pname" spec:"spec-ptr"`
				Level   specCents            `json:"level" spec:"spec-count" validate:"oneof=1 2" default:"1" example:"2"`
				Any     specID               `json:"any" spec:"spec-unchecked-id"`
				At      deadline             `json:"at" spec:"deadline"`
				Day     deadline             `json:"day" spec:"deadline" pattern:"2006-01-02"`
				Clock   deadline             `json:"clock" spec:"deadline" pattern:"15:04"`
			}
		}
	}
	r := NewRouter()
	r.RegisterSpec(specKindSpecs()...)
	r.RegisterSpec(DefineCustomSpec(SpecDefinition[deadline, time.Time]{SpecID: "deadline",
		Encode: func(d deadline) (time.Time, error) { return d.at, nil },
		Decode: func(at time.Time) (deadline, error) { return deadline{at}, nil }}))
	r.Post("/s", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }})
	spec := specJSON(t, r, DocsOptions{})
	post := dig(t, spec, "paths", "/s", "post").(map[string]any)

	const money = `{"type":"object","required":["amount","currency"],"properties":{
		"amount":{"type":"integer","format":"int64","minimum":1,"description":"Minor units.","example":1500},
		"currency":{"type":"string","enum":["NGN","USD"]}}`
	props := dig(t, post, "requestBody", "content", "application/json", "schema", "properties").(map[string]any)
	for name, want := range map[string]string{
		"money":   money + `,"description":"The price.","example":{"amount":5,"currency":"NGN"}}`,
		"ptr":     money + `,"nullable":true,"deprecated":true}`,
		"must":    money + `}`,
		"point":   `{"type":"array","items":{"type":"number","format":"double"},"example":[1,2]}`,
		"bounded": `{"type":"string","minLength":1,"maxLength":3}`,
		"ids":     `{"type":"array","minItems":1,"maxItems":3,"items":{"type":"string","format":"hex"},"example":["a"]}`,
		"pids":    `{"type":"array","items":{"type":"string","format":"hex","nullable":true}}`,
		"map":     `{"type":"object","additionalProperties":` + money + `}}`,
		"nested":  `{"type":"array","items":{"type":"array","items":{"type":"string"}}}`,
		"pname":   `{"type":"string","nullable":true}`,
		"level":   `{"type":"integer","format":"int64","enum":[1,2],"default":1,"example":2}`,
		"any":     `{}`,
		"at":      `{"type":"string","format":"date-time"}`,
		"day":     `{"type":"string","format":"date"}`,
		"clock":   `{"type":"string","example":"15:04"}`,
	} {
		raw, err := json.Marshal(props[name])
		require.NoError(t, err)
		assert.JSONEq(t, want, string(raw), name)
	}

	raw, err := json.Marshal(post["parameters"])
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"in":"query","name":"id","schema":{"type":"string","format":"hex"}},
		{"in":"query","name":"count","schema":{"type":"integer","format":"int64","minimum":1,"maximum":9,"default":3}}]`, string(raw))

	t.Run("a default set on the schema value", func(t *testing.T) {
		type preset struct {
			Request struct {
				Body struct {
					V specName `json:"v" spec:"spec-name"`
				}
			}
		}
		s := &preset{}
		s.Request.Body.V = "preset"
		r := NewRouter()
		r.RegisterSpec(specKindSpecs()...)
		var got specName
		r.Post("/p", RouteOptions{Schema: s, Handler: func(c Context) error {
			b, err := ValidateAndBind[preset](c)
			if err == nil {
				got = b.Request.Body.V
			}
			return err
		}})
		_, err := r.Test(TestOptions{Method: "POST", Path: "/p", Headers: specJSONHeaders, Body: strings.NewReader(`{}`)})
		require.NoError(t, err)
		assert.Equal(t, specName("preset"), got)
	})
}

// Routes lists every route, documented or not, so a test can walk all of them.
func TestRoutesListsEveryRoute(t *testing.T) {
	type schema struct {
		Ok struct {
			Body struct {
				ID string `json:"id"`
			}
		}
	}
	noop := func(c Context) error { return nil }
	r := NewRouter()
	r.Get("/documented", RouteOptions{Schema: &schema{}, Handler: noop})
	r.Post("/hidden", RouteOptions{Schema: &schema{}, Info: Info{Hidden: true}, Handler: noop})
	r.Delete("/plain", RouteOptions{Handler: noop})
	r.Route("/v1", func(r Router) {
		r.Get("/users/:id", RouteOptions{Handler: noop})
		r.Group(func(r Router) {
			r.Method("PATCH", "/users/:id", RouteOptions{Schema: &schema{}, Handler: noop})
		})
	})
	r.Static("/assets", t.TempDir())

	assert.Equal(t, []RouteInfo{
		{Method: "GET", Pattern: "/documented"},
		{Method: "POST", Pattern: "/hidden", Hidden: true},
		{Method: "DELETE", Pattern: "/plain"},
		{Method: "GET", Pattern: "/v1/users/:id"},
		{Method: "PATCH", Pattern: "/v1/users/:id"},
		{Method: "GET", Pattern: "/assets/*filepath"},
		{Method: "HEAD", Pattern: "/assets/*filepath"},
	}, Routes(r))

	type otherRouter struct{ Router }
	assert.Nil(t, Routes(otherRouter{}), "a Router that isn't gofi's has no route list")
}

// An example on a list, map or object was dropped because it doesn't parse as
// a primitive. It is now read as JSON text.
func TestOpenAPISpec_ExamplesOnListsMapsAndObjects(t *testing.T) {
	type item struct {
		N int `json:"n"`
	}
	type schema struct {
		Request struct {
			Body struct {
				Tags   []string          `json:"tags" validate:"required" example:"[\"a\",\"b\"]"`
				Labels map[string]string `json:"labels" validate:"required" example:"{\"k\":\"v\"}"`
				Ptr    *[]string         `json:"ptr" example:"[\"c\"]"`
				Pair   [2]int            `json:"pair" example:"[1,2]"`
				Item   item              `json:"item" example:"{\"n\":1}"`
				Bytes  []byte            `json:"bytes" example:"aGk="`
				Raw    json.RawMessage   `json:"raw" example:"{\"r\":1}"`
			}
		}
	}
	r := NewRouter()
	r.Post("/s", RouteOptions{Schema: &schema{}, Handler: func(c Context) error { return nil }})
	props := dig(t, specJSON(t, r, DocsOptions{}), "paths", "/s", "post", "requestBody", "content", "application/json", "schema", "properties").(map[string]any)
	example := func(field string) any {
		t.Helper()
		return props[field].(map[string]any)["example"]
	}
	assert.Equal(t, []any{"a", "b"}, example("tags"))
	assert.Equal(t, map[string]any{"k": "v"}, example("labels"))
	assert.Equal(t, []any{"c"}, example("ptr"))
	assert.Equal(t, []any{1.0, 2.0}, example("pair"))
	assert.Equal(t, map[string]any{"n": 1.0}, example("item"))
	assert.Nil(t, example("bytes"), "a []byte is a base64 string, and is left as it was")
	assert.Nil(t, example("raw"), "a json.RawMessage is left as it was")

	type list struct {
		Tags []string `json:"tags" example:"a,b"`
	}
	type listGivenObject struct {
		Tags []string `json:"tags" example:"{}"`
	}
	type mapGivenList struct {
		Labels map[string]string `json:"labels" example:"[\"k\"]"`
	}
	type objectGivenNull struct {
		Item item `json:"item" example:"null"`
	}
	for want, register := range map[string]func(){
		`gofi: invalid example "a,b" on field tags; it must be a JSON array`: func() { frRegister[struct{ Request struct{ Body list } }](NewRouter()) },
		`gofi: invalid example "{}" on field tags; it must be a JSON array`: func() {
			frRegister[struct {
				Request struct{ Body listGivenObject }
			}](NewRouter())
		},
		`gofi: invalid example "[\"k\"]" on field labels; it must be a JSON object`: func() { frRegister[struct{ Request struct{ Body mapGivenList } }](NewRouter()) },
		`gofi: invalid example "null" on field item; it must be a JSON object`: func() {
			frRegister[struct {
				Request struct{ Body objectGivenNull }
			}](NewRouter())
		},
	} {
		assert.Equal(t, want, frPanics(register))
	}
}
