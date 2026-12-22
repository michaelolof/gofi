package gofi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

func TestOpenAPIGeneration(t *testing.T) {
	t.Run("BasicTypes", func(t *testing.T) {
		type testSchema struct {
			Request struct {
				Query struct {
					Name     string  `json:"name" validate:"required" description:"User name"`
					Age      int     `json:"age" validate:"min=18" default:"25"`
					IsActive bool    `json:"is_active" default:"true"`
					Score    float64 `json:"score" example:"4.5"`
					ID       string  `json:"id" validate:"uuid"`
				}
			}
			Ok struct {
				Body struct {
					Status string `json:"status"`
				}
			}
		}

		r := newRouter()
		cs := r.compileSchema(&testSchema{}, Info{
			OperationId: "getUser",
			Summary:     "Get user detail",
			Description: "Returns user information based on query params",
			Tags:        []string{"User"},
		})

		specs := cs.specs

		// Check basic info
		assert.Equal(t, "getUser", specs.OperationId)
		assert.Equal(t, "Get user detail", specs.Summary)
		assert.Equal(t, "Returns user information based on query params", specs.Description)
		assert.Contains(t, specs.Tags, "User")

		// Check parameters
		params := specs.Parameters
		assert.Len(t, params, 5)

		findParam := func(name string) *openapiParameter {
			for _, p := range params {
				if p.Name == name {
					return &p
				}
			}
			return nil
		}

		nameParam := findParam("name")
		require.NotNil(t, nameParam)
		assert.Equal(t, "query", nameParam.In)
		assert.True(t, *nameParam.Required)
		assert.Equal(t, "string", nameParam.Schema.Type)
		assert.Equal(t, "User name", nameParam.Schema.Description)

		ageParam := findParam("age")
		require.NotNil(t, ageParam)
		assert.Equal(t, "integer", ageParam.Schema.Type)
		assert.Equal(t, "int64", ageParam.Schema.Format)
		assert.Equal(t, float64(18), *ageParam.Schema.Minimum)
		assert.Equal(t, 25, ageParam.Schema.Default) // Fixed: removed int64(25) cast

		activeParam := findParam("is_active")
		require.NotNil(t, activeParam)
		assert.Equal(t, "boolean", activeParam.Schema.Type)
		assert.Equal(t, true, activeParam.Schema.Default)

		scoreParam := findParam("score")
		require.NotNil(t, scoreParam)
		assert.Equal(t, "number", scoreParam.Schema.Type)
		assert.Equal(t, 4.5, scoreParam.Schema.Example)

		idParam := findParam("id")
		require.NotNil(t, idParam)
		assert.Equal(t, "uuid", idParam.Schema.Format)
	})

	t.Run("ComplexTypes", func(t *testing.T) {
		type nested struct {
			FieldA string `json:"field_a"`
		}
		type testSchema struct {
			Request struct {
				Body struct {
					Tags     []string          `json:"tags"`
					Metadata map[string]string `json:"metadata"`
					Details  nested            `json:"details"`
					Points   []int             `json:"points"`
				}
			}
		}

		r := newRouter()
		cs := r.compileSchema(&testSchema{}, Info{})
		body := cs.specs.bodySchema

		assert.Equal(t, "object", body.Type)
		assert.Equal(t, "array", body.Properties["tags"].Type)
		assert.Equal(t, "string", body.Properties["tags"].Items.Type)

		assert.Equal(t, "object", body.Properties["metadata"].Type)
		assert.Equal(t, "string", body.Properties["metadata"].AdditionalProperties.Type)

		assert.Equal(t, "object", body.Properties["details"].Type)
		assert.Equal(t, "string", body.Properties["details"].Properties["field_a"].Type)

		assert.Equal(t, "array", body.Properties["points"].Type)
		assert.Equal(t, "integer", body.Properties["points"].Items.Type)
	})

	t.Run("Responses", func(t *testing.T) {
		type testSchema struct {
			Ok struct {
				Header struct { // Fixed: was Headers
					XRequestID string `json:"X-Request-ID"`
				}
				Body struct {
					Message string `json:"message"`
				}
			}
			BadRequest struct {
				Body struct {
					Error string `json:"error"`
				}
			}
		}

		r := newRouter()
		cs := r.compileSchema(&testSchema{}, Info{})

		assert.Contains(t, cs.specs.responsesSchema, "Ok")
		assert.Contains(t, cs.specs.responsesSchema, "BadRequest")

		okHeaders := cs.specs.responsesParameters["Ok"]
		require.Len(t, okHeaders, 1)
		assert.Equal(t, "header", okHeaders[0].In)
		assert.Equal(t, "X-Request-ID", okHeaders[0].Name)

		assert.Equal(t, "string", cs.specs.responsesSchema["Ok"].Properties["message"].Type)
		assert.Equal(t, "string", cs.specs.responsesSchema["BadRequest"].Properties["error"].Type)
	})

	t.Run("FormData", func(t *testing.T) {
		type testSchema struct {
			Request struct {
				Header struct {
					ContentType string `json:"Content-Type" default:"application/x-www-form-urlencoded"`
				}
				Body struct {
					Name string `json:"name"`
					Age  int    `json:"age"`
				}
			}
		}

		r := newRouter()
		cs := r.compileSchema(&testSchema{}, Info{Method: "POST", Url: "/form"})
		cs.specs.normalize("POST", "/form")

		assert.NotNil(t, cs.specs.RequestBody)
		assert.Contains(t, cs.specs.RequestBody.Content, "application/x-www-form-urlencoded")
		schema := cs.specs.RequestBody.Content["application/x-www-form-urlencoded"].Schema
		assert.Equal(t, "object", schema.Type)
		assert.Contains(t, schema.Properties, "name")
		assert.Contains(t, schema.Properties, "age")
	})

	t.Run("CustomSpecs", func(t *testing.T) {
		r := newRouter()
		r.RegisterSpec(UseSpec(vendorSpec{}))

		type testSchema struct {
			Request struct {
				Query struct {
					Custom vendorType `json:"custom" spec:"custom"`
				}
			}
		}

		cs := r.compileSchema(&testSchema{}, Info{})
		param := cs.specs.Parameters[0]
		assert.Equal(t, "string", param.Schema.Type)
		assert.Equal(t, "string", param.Schema.Format)
	})

	t.Run("WebSocketContracts", func(t *testing.T) {
		type joinRoomPayload struct {
			Nickname string `json:"nickname" validate:"required"`
		}

		type sendMessagePayload struct {
			Text string `json:"text" validate:"required"`
		}

		type roomJoinedPayload struct {
			RoomID string `json:"room_id" validate:"required"`
		}

		type validationErrorPayload struct {
			Message string `json:"message" validate:"required"`
		}

		type testSchema struct {
			Request struct {
				Header struct {
					Authorization string `json:"Authorization" validate:"required"`
				}
			}
			SwitchingProtocols struct {
				Header struct {
					Upgrade string `json:"Upgrade" default:"websocket"`
				}
			}
			WebSocket WebSocketSchema
		}

		schema := &testSchema{
			WebSocket: WebSocketSchema{
				Inbound: WebSocketMessageFamily{
					Variants: []WebSocketMessage{
						{Type: "join_room", Schema: joinRoomPayload{}},
						{Type: "send_message", Schema: sendMessagePayload{}},
					},
				},
				Outbound: WebSocketMessageFamily{
					Variants: []WebSocketMessage{
						{Type: "room_joined", Schema: roomJoinedPayload{}},
					},
				},
				Error: WebSocketMessageFamily{
					Variants: []WebSocketMessage{
						{Type: "validation_error", Schema: validationErrorPayload{}},
					},
				},
			},
		}

		r := newRouter()
		cs := r.compileSchema(schema, Info{Method: "GET", Url: "/ws"})
		cs.specs.normalize("GET", "/ws")

		response, ok := cs.specs.Responses["101"]
		require.True(t, ok)
		assert.Contains(t, response.Headers, "Upgrade")
		assert.Contains(t, response.Content, "application/json")

		protocol := response.Content["application/json"].Schema
		assert.Equal(t, "object", protocol.Type)
		assert.Equal(t, []string{"inbound", "outbound", "error"}, protocol.Required)

		inbound := protocol.Properties["inbound"]
		require.NotNil(t, inbound.Discriminator)
		assert.Equal(t, "type", inbound.Discriminator.PropertyName)
		require.Len(t, inbound.OneOf, 2)
		assert.Equal(t, []any{"join_room"}, inbound.OneOf[0].Properties["type"].Enum)
		assert.Equal(t, "object", inbound.OneOf[0].Properties["payload"].Type)
		assert.Contains(t, inbound.OneOf[0].Properties["payload"].Required, "nickname")

		outbound := protocol.Properties["outbound"]
		require.Len(t, outbound.OneOf, 1)
		assert.Equal(t, []any{"room_joined"}, outbound.OneOf[0].Properties["type"].Enum)

		errorSchema := protocol.Properties["error"]
		require.Len(t, errorSchema.OneOf, 1)
		assert.Equal(t, []any{"validation_error"}, errorSchema.OneOf[0].Properties["type"].Enum)
	})
}

func TestOpenAPIServing(t *testing.T) {
	type user struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}

	type getUsersSchema struct {
		Ok struct {
			Body []user
		}
	}

	r := NewRouter()
	r.Get("/users", RouteOptions{
		Schema: &getUsersSchema{},
		Handler: func(c Context) error {
			return c.Send(200, []user{{ID: "1", Name: "John"}})
		},
	})

	err := ServeDocs(r, DocsOptions{
		Views: []DocsView{
			{
				RoutePrefix: "/docs",
			},
		},
	})
	require.NoError(t, err)

	t.Run("OpenAPIJSON", func(t *testing.T) {
		m := r.(*serveMux)
		var fctx fasthttp.RequestCtx
		var rawReq bytes.Buffer
		rawReq.WriteString("GET /docs/q/openapi HTTP/1.1\r\nHost: localhost\r\n\r\n")
		fctx.Request.Read(bufio.NewReader(bytes.NewReader(rawReq.Bytes())))
		m.handleFastHTTP(&fctx)

		assert.Equal(t, 200, fctx.Response.StatusCode())
		assert.Equal(t, "application/json", string(fctx.Response.Header.Peek("Content-Type")))

		var doc Docs
		err := json.Unmarshal(fctx.Response.Body(), &doc)
		require.NoError(t, err)

		assert.Equal(t, "3.0.3", doc.OpenApi)
		assert.Contains(t, *doc.Paths, "/users")
		assert.Contains(t, (*doc.Paths)["/users"], "get")
	})

	t.Run("OpenAPIJSON Cache Verification", func(t *testing.T) {
		m := r.(*serveMux)

		// First request (computes cache)
		var fctx1 fasthttp.RequestCtx
		var rawReq1 bytes.Buffer
		rawReq1.WriteString("GET /docs/q/openapi HTTP/1.1\r\nHost: localhost\r\n\r\n")
		fctx1.Request.Read(bufio.NewReader(bytes.NewReader(rawReq1.Bytes())))
		m.handleFastHTTP(&fctx1)
		require.Equal(t, 200, fctx1.Response.StatusCode())
		firstBody := fctx1.Response.Body()

		// Second request (serves from cache)
		var fctx2 fasthttp.RequestCtx
		var rawReq2 bytes.Buffer
		rawReq2.WriteString("GET /docs/q/openapi HTTP/1.1\r\nHost: localhost\r\n\r\n")
		fctx2.Request.Read(bufio.NewReader(bytes.NewReader(rawReq2.Bytes())))
		m.handleFastHTTP(&fctx2)
		require.Equal(t, 200, fctx2.Response.StatusCode())
		secondBody := fctx2.Response.Body()

		// Should be exact byte match
		assert.Equal(t, firstBody, secondBody)
	})

	t.Run("OpenAPISpec Export Function", func(t *testing.T) {
		opts := DocsOptions{
			Info: DocsInfoOptions{
				Title:   "Export API",
				Version: "2.0",
			},
		}

		doc := OpenAPISpec(r, opts)
		assert.Equal(t, "3.0.3", doc.OpenApi)
		assert.Equal(t, "Export API", doc.Info.Title)
		assert.Equal(t, "2.0", doc.Info.Version)
		require.NotNil(t, doc.Paths)
		assert.Contains(t, *doc.Paths, "/users")
	})

	templates := []struct {
		name     string
		template DocsUiTemplate
		contains string
	}{
		{"Swagger", SwaggerTemplate(), "SwaggerUI"},
		{"Scalar", ScalarTemplate(nil), "@scalar"}, // Fixed: was "Scalar"
		{"Redocly", RedoclyTemplate(), "Redoc"},
		{"RapidDoc", RapidDoc(), "rapi-doc"},
		{"Stoplight", StopLight(), "elements-api"},
	}

	for _, tt := range templates {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRouter()
			err := ServeDocs(r, DocsOptions{
				Views: []DocsView{
					{
						RoutePrefix: "/docs",
						Template:    tt.template,
					},
				},
			})
			require.NoError(t, err)

			m := r.(*serveMux)
			var fctx fasthttp.RequestCtx
			var rawReq bytes.Buffer
			rawReq.WriteString("GET /docs HTTP/1.1\r\nHost: localhost\r\n\r\n")
			fctx.Request.Read(bufio.NewReader(bytes.NewReader(rawReq.Bytes())))
			m.handleFastHTTP(&fctx)

			assert.Equal(t, 200, fctx.Response.StatusCode())
			assert.Equal(t, "text/html", string(fctx.Response.Header.Peek("Content-Type")))
			assert.True(t, strings.Contains(string(fctx.Response.Body()), tt.contains),
				fmt.Sprintf("Expected body to contain %q", tt.contains))
		})
	}
}

func TestDocsFiltering(t *testing.T) {
	r := NewRouter()

	type dummySchema struct {
		Ok struct{}
	}

	r.Get("/public/users", RouteOptions{Schema: &dummySchema{}})
	r.Get("/public/posts", RouteOptions{Schema: &dummySchema{}})
	r.Post("/admin/users", RouteOptions{Schema: &dummySchema{}})
	r.Delete("/admin/posts", RouteOptions{Schema: &dummySchema{}})

	opts := DocsOptions{
		Views: []DocsView{
			{
				RoutePrefix: "/docs/admin",
				URLMatch: func(p string) bool {
					return strings.HasPrefix(p, "/admin")
				},
			},
			{
				RoutePrefix: "/docs/public",
			},
		},
	}

	masterSpec := OpenAPISpec(r, opts)
	require.NotNil(t, masterSpec.Paths)
	require.Len(t, *masterSpec.Paths, 4)

	t.Run("Filter", func(t *testing.T) {
		filtered := masterSpec.Filter(func(p string) bool {
			return strings.HasSuffix(p, "/users")
		})

		assert.Len(t, *filtered.Paths, 2)
		assert.Contains(t, *filtered.Paths, "/public/users")
		assert.Contains(t, *filtered.Paths, "/admin/users")

		// Ensure original is unmodified
		assert.Len(t, *masterSpec.Paths, 4)
	})

	t.Run("FilterByURL", func(t *testing.T) {
		filtered := masterSpec.FilterByURL("/public")

		assert.Len(t, *filtered.Paths, 2)
		assert.Contains(t, *filtered.Paths, "/public/users")
		assert.Contains(t, *filtered.Paths, "/public/posts")

		// Ensure original is unmodified
		assert.Len(t, *masterSpec.Paths, 4)
	})

	t.Run("FilterByRoutePrefix (with URLMatch)", func(t *testing.T) {
		filtered := masterSpec.FilterByRoutePrefix("/docs/admin")

		assert.Len(t, *filtered.Paths, 2)
		assert.Contains(t, *filtered.Paths, "/admin/users")
		assert.Contains(t, *filtered.Paths, "/admin/posts")
	})

	t.Run("FilterByRoutePrefix (without URLMatch fallback)", func(t *testing.T) {
		filtered := masterSpec.FilterByRoutePrefix("/docs/public")

		// Since views without URLMatch serve everything in ServeDocs,
		// the filter should return the full set.
		assert.Len(t, *filtered.Paths, 4)
	})

	t.Run("FilterByRoutePrefix (not found)", func(t *testing.T) {
		filtered := masterSpec.FilterByRoutePrefix("/docs/unknown")

		// Should return the original unmodified docs
		assert.Len(t, *filtered.Paths, 4)
	})
}

func TestGF24_OpenAPINullableAndDouble(t *testing.T) {
	type S struct {
		Request struct {
			Query struct {
				Q *int `json:"q"`
			}
			Body struct {
				P  *string `json:"p"`
				R  *string `json:"r" validate:"required"`
				E  *string `json:"e" validate:"present"`
				F  float64 `json:"f"`
				F3 float32 `json:"f3"`
				L  []*int  `json:"l"`
			}
		}
		Ok struct {
			Header struct {
				H *string `json:"x-h"`
			}
			Body *struct {
				P *string `json:"p"`
				R *string `json:"r" validate:"required"`
			}
		}
	}
	type B struct {
		Request struct {
			Body *struct {
				V string `json:"v"`
			}
		}
	}
	r := NewRouter()
	r.Post("/x", DefineHandler(RouteOptions{Info: frInfo, Schema: &S{}, Handler: func(c Context) error { return nil }}))
	r.Post("/b", DefineHandler(RouteOptions{Info: frInfo, Schema: &B{}, Handler: func(c Context) error { return nil }}))
	require.NoError(t, ServeDocs(r, DocsOptions{Info: DocsInfoOptions{Title: "t", Version: "1"}, Views: []DocsView{{RoutePrefix: "/docs"}}}))
	resp, err := r.Test(TestOptions{Method: "GET", Path: "/docs/q/openapi"})
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(resp.Body, &doc))
	dig := func(keys ...string) map[string]any {
		cur := doc
		for _, k := range keys {
			next, ok := cur[k].(map[string]any)
			require.True(t, ok, "missing %q in %v", k, keys)
			cur = next
		}
		return cur
	}
	post := dig("paths", "/x", "post")
	body := dig("paths", "/x", "post", "requestBody", "content", "application/json", "schema", "properties")
	nullable := func(schema any) bool { return schema.(map[string]any)["nullable"] == true }

	assert.True(t, nullable(body["p"]), "an optional pointer can be null")
	assert.False(t, nullable(body["r"]), "required rejects null")
	assert.False(t, nullable(body["e"]), "present rejects null")
	assert.Equal(t, "double", body["f"].(map[string]any)["format"])
	assert.Equal(t, "float", body["f3"].(map[string]any)["format"])
	assert.True(t, nullable(body["l"].(map[string]any)["items"]), "an array item can be null")

	// A param or header can be left out, but it can't be null.
	assert.False(t, nullable(post["parameters"].([]any)[0].(map[string]any)["schema"]))
	assert.False(t, nullable(dig("paths", "/x", "post", "responses", "200", "headers", "x-h", "schema")))

	// A nil pointer response body is null, and a request body of null is rejected.
	out := dig("paths", "/x", "post", "responses", "200", "content", "application/json", "schema")
	assert.Equal(t, true, out["nullable"])
	props := out["properties"].(map[string]any)
	assert.True(t, nullable(props["p"]))
	assert.False(t, nullable(props["r"]))
	assert.NotContains(t, dig("paths", "/b", "post", "requestBody", "content", "application/json", "schema"), "nullable")
}

// A file field keeps its example tag, like any other string field.
func TestOpenAPIMultipartFileKeepsItsExample(t *testing.T) {
	type testSchema struct {
		Request struct {
			Header struct {
				ContentType string `json:"content-type" default:"multipart/form-data"`
			}
			Body struct {
				File *multipart.FileHeader `json:"file" validate:"required" example:"passport.jpg"`
			}
		}
	}

	r := NewRouter()
	r.Post("/documents", DefineHandler(RouteOptions{
		Schema:  &testSchema{},
		Handler: func(c Context) error { return nil },
	}))

	raw, err := json.Marshal(OpenAPISpec(r, DocsOptions{}))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"format":"binary"`)
	assert.Contains(t, string(raw), `"example":"passport.jpg"`)
}

// Audit API-11: an operation's externalDocs is one object, as OpenAPI 3.0
// defines it; more than one entry can't be documented and panics at
// registration.
func TestAuditOperationExternalDocs(t *testing.T) {
	type S struct {
		Ok struct {
			Body struct {
				N int `json:"n"`
			}
		}
	}
	docs := ExternalDocs{Url: "https://example.com/docs", Description: "More"}
	compiled := NewRouter().(*serveMux).compileSchema(&S{}, Info{ExternalDocs: []ExternalDocs{docs}})
	out, err := json.Marshal(compiled.specs)
	require.NoError(t, err)
	assert.Contains(t, string(out), `"externalDocs":{"url":"https://example.com/docs","description":"More"}`)

	msg := func() (msg string) {
		defer func() { msg = fmt.Sprint(recover()) }()
		NewRouter().Get("/x", RouteOptions{Schema: &S{}, Info: Info{ExternalDocs: []ExternalDocs{docs, docs}}, Handler: func(c Context) error { return nil }})
		return ""
	}()
	assert.Equal(t, "gofi: Info.ExternalDocs has 2 entries; an OpenAPI operation documents one", msg)
}

// Audit API-11: a docs view serves its spec at DocsPath, links it with the
// router's prefix, never hands out its cached bytes, writes Scalar's config as
// a JavaScript string, and FilterByRoutePrefix matches what ServeDocs serves.
func TestAuditServeDocs(t *testing.T) {
	type S struct {
		Ok struct {
			Body struct {
				N int `json:"n"`
			}
		}
	}
	get := func(r Router, p string) *InjectResponse {
		t.Helper()
		resp, err := r.Test(TestOptions{Method: "GET", Path: p})
		require.NoError(t, err)
		return resp
	}

	r := NewRouter()
	r.Get("/admin/users/:id", RouteOptions{Schema: &S{}})
	r.Get("/admin/users", RouteOptions{Schema: &S{}})
	r.Route("/api", func(sub Router) {
		require.NoError(t, ServeDocs(sub, DocsOptions{Views: []DocsView{
			{RoutePrefix: "/docs"},
			{RoutePrefix: "/custom", DocsPath: "/spec.json"},
			{RoutePrefix: "/scalar", Template: ScalarTemplate(&ScalarConfig{CustomCSS: "a{width:100%}</script><b>"})},
		}}))
	})

	assert.Contains(t, get(r, "/api/docs").BodyString(), `"/api/docs/q/openapi"`)
	assert.Equal(t, 200, get(r, "/api/docs/q/openapi").StatusCode)
	assert.Contains(t, get(r, "/api/custom").BodyString(), `"/api/custom/spec.json"`)
	assert.Equal(t, 200, get(r, "/api/custom/spec.json").StatusCode)

	scalar := get(r, "/api/scalar").BodyString()
	assert.NotContains(t, scalar, "%!")
	assert.NotContains(t, scalar, "</script><b>")
	assert.Contains(t, scalar, `width:100%`)

	first := get(r, "/api/docs/q/openapi")
	first.Body[0] = 'X'
	assert.Equal(t, byte('{'), get(r, "/api/docs/q/openapi").Body[0], "the cached spec was handed out")

	opts := DocsOptions{Views: []DocsView{{RoutePrefix: "/d", URLMatch: func(p string) bool { return strings.HasSuffix(p, "/:id") }}}}
	filtered := OpenAPISpec(r, opts).FilterByRoutePrefix("/d")
	assert.Len(t, *filtered.Paths, 1)
	assert.Contains(t, *filtered.Paths, "/admin/users/{id}")
}
