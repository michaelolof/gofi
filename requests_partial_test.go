package gofi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/michaelolof/gofi/utils"
	"github.com/stretchr/testify/assert"
)

func TestValidateAndBind_PartialBodyAndCookie(t *testing.T) {
	type testSchema struct {
		Request struct {
			Header struct {
				Token string `json:"x-token" validate:"required"`
			}
			Cookie struct {
				Session string `json:"session" validate:"required"`
			}
			Body struct {
				Name string `json:"name" validate:"required"`
			} `validate:"required"`
		}
	}

	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			s, err := ValidateAndBind[testSchema](c, Cookie)
			assert.NoError(t, err)
			if err != nil {
				return nil
			}

			assert.Equal(t, "abc123", s.Request.Cookie.Session)
			assert.Equal(t, "Jane", s.Request.Body.Name)
			assert.Equal(t, "", s.Request.Header.Token)
			return nil
		},
	}

	m := newRouter()
	_, err := m.Inject(InjectOptions{
		Path:   "/partial",
		Method: http.MethodPost,
		Headers: map[string]string{
			"x-token": "xxxxxxx",
		},
		Cookies: []http.Cookie{
			{Name: "session", Value: "abc123"},
		},
		Body:    utils.TryAsReader(map[string]any{"name": "Jane"}),
		Handler: &handler,
	})
	assert.NoError(t, err)
}

func TestValidateAndBind_PartialDoesNotReuseFullCache(t *testing.T) {
	type testSchema struct {
		Request struct {
			Header struct {
				Token string `json:"x-token" validate:"required"`
			}
			Body struct {
				Name string `json:"name" validate:"required"`
			} `validate:"required"`
		}
	}

	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			_, err := ValidateAndBind[testSchema](c, Body)
			assert.NoError(t, err)

			_, err = ValidateAndBind[testSchema](c)
			assert.Error(t, err)
			return nil
		},
	}

	m := newRouter()
	_, err := m.Inject(InjectOptions{
		Path:    "/cache",
		Method:  http.MethodPost,
		Body:    utils.TryAsReader(map[string]any{"name": "Jane"}),
		Handler: &handler,
	})
	assert.NoError(t, err)
}

// Council CR-02: a body that is bound but not validated binds every field
// sent, whatever rules the fields it leaves out carry.
func TestValidateAndBind_PartialBindsWholeBody(t *testing.T) {
	type testSchema struct {
		Request struct {
			Query struct {
				Q string `json:"q"`
			}
			Body struct {
				A     string `json:"a"`
				B     string `json:"b"`
				C     string `json:"c"`
				Count *int   `json:"count" validate:"present"`
				Zero  int    `json:"zero" validate:"required,allow_zero"`
				Name  string `json:"name" validate:"required"`
				D     string `json:"d"`
			}
		}
	}

	multipart := string(buildMultipartBody("b", [][]string{{"a", "1"}, {"b", "2"}, {"c", "3"}, {"d", "4"}}))
	for _, c := range []struct{ ctype, body string }{
		{"application/x-www-form-urlencoded", "a=1&b=2&c=3&d=4"},
		{"multipart/form-data; boundary=b", multipart},
		{"application/json", `{"a":"1","b":"2","c":"3","d":"4"}`},
	} {
		// Map order decides which field a parser reaches first, so a stray
		// check would leave out a different set of fields on different runs.
		for range 20 {
			var got string
			r := NewRouter()
			r.Post("/x", RouteOptions{Schema: &testSchema{}, Handler: func(c Context) error {
				s, err := ValidateAndBind[testSchema](c, Query)
				if err != nil {
					return err
				}
				b := s.Request.Body
				got = b.A + b.B + b.C + b.D
				return c.SendString(http.StatusOK, "ok")
			}})
			resp, err := r.Test(TestOptions{Method: http.MethodPost, Path: "/x?q=1",
				Headers: map[string]string{"Content-Type": c.ctype}, Body: strings.NewReader(c.body)})
			assert.NoError(t, err)
			if !assert.Equal(t, "200 1234", fmt.Sprint(resp.Code(), " ", got), c.ctype) {
				break
			}
		}
	}

	stripped := stripValidationRules(&RuleDef{required: true, present: true, needsBody: true, needsJSONBody: true,
		orderedProps: []*RuleDef{{present: true}}, properties: map[string]*RuleDef{"p": {present: true}}})
	assert.False(t, stripped.required || stripped.present || stripped.bodyRequired(true) || stripped.bodyRequired(false))
	assert.False(t, stripped.orderedProps[0].present || stripped.properties["p"].present)
}

func TestValidate_InvalidSelector(t *testing.T) {
	type testSchema struct {
		Request struct {
			Body map[string]any `validate:"required"`
		}
	}

	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			err := Validate(c, RequestSchema("request.unknown"))
			assert.Error(t, err)
			assert.True(t, strings.Contains(err.Error(), "unsupported request schema selector"))
			return nil
		},
	}

	m := newRouter()
	_, err := m.Inject(InjectOptions{
		Path:    "/invalid-selector",
		Method:  http.MethodPost,
		Body:    strings.NewReader(`{"ok":true}`),
		Handler: &handler,
	})
	assert.NoError(t, err)
}

func TestValidate_DuplicateSelectors(t *testing.T) {
	type testSchema struct {
		Request struct {
			Body struct {
				Count int `json:"count" validate:"required"`
			} `validate:"required"`
		}
	}

	handler := RouteOptions{
		Schema: &testSchema{},
		Handler: func(c Context) error {
			err := Validate(c, Body, Body)
			assert.NoError(t, err)
			return nil
		},
	}

	m := newRouter()
	_, err := m.Inject(InjectOptions{
		Path:    "/dupes",
		Method:  http.MethodPost,
		Body:    utils.TryAsReader(map[string]any{"count": 2}),
		Handler: &handler,
	})
	assert.NoError(t, err)
}
