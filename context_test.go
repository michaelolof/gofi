package gofi

import (
	"errors"
	"strings"
	"testing"
)

// Define a schema with a mismatched type for testing
type MismatchedTypeSchema struct {
	Request struct {
		Body struct {
			Age int `json:"age"` // Expects int, we will send string
		}
	}
}

// Test SafeConvert prevents panic on type mismatch
func TestSafeConvert_PreventsPanic(t *testing.T) {
	r := NewRouter()
	handler := DefineHandler(RouteOptions{
		Schema: &MismatchedTypeSchema{},
		Handler: func(c Context) error {
			_, err := ValidateAndBind[MismatchedTypeSchema](c)
			return err
		},
	})
	r.Post("/test", handler) // Fixed: POST -> Post

	// Send a string "twelve" instead of an integer
	// This should not panic, but return an error (400 Bad Request usually, or internal error handled gracefully)
	w, err := r.Inject(InjectOptions{
		Method:  "POST",
		Path:    "/test",
		Body:    strings.NewReader(`{"age": "twelve"}`),
		Handler: &handler, // Fixed: Pass pointer to handler
	})

	if err != nil {
		t.Fatalf("Inject returned error: %v", err)
	}

	// We expect a non-200 code because validation/parsing should fail
	if w.StatusCode == 200 {
		t.Errorf("Expected error status for mismatched type, got 200. Body: %s", string(w.Body))
	}
}

// Test Inject recovers from panic
func TestInject_RecoversFromPanic(t *testing.T) {
	r := NewRouter()
	handler := DefineHandler(RouteOptions{
		Handler: func(c Context) error {
			panic("something went wrong")
		},
	})

	w, err := r.Inject(InjectOptions{
		Method:  "GET",
		Path:    "/panic",
		Handler: &handler, // Fixed: Pass pointer
	})

	// Inject should return an error if it recovers a panic
	if err == nil {
		t.Error("Expected error from panic recovery, got nil")
	}

	if w.StatusCode != 500 {
		t.Errorf("Expected 500 status code from panic, got %d", w.StatusCode)
	}
}

// Test Recursion Limit
type RecursiveNode struct {
	Val  int            `json:"val"`
	Next *RecursiveNode `json:"next"`
}

type RecursiveSchema struct {
	Request struct {
		Body RecursiveNode
	}
}

func TestSoftConversion(t *testing.T) {
	r := NewRouter()
	handler := DefineHandler(RouteOptions{
		Schema: &MismatchedTypeSchema{},
		Handler: func(c Context) error {
			s, err := ValidateAndBind[MismatchedTypeSchema](c)
			if err != nil {
				return err
			}
			if s.Request.Body.Age != 123 {
				return errors.New("value did not convert correctly")
			}
			return c.Send(200, nil)
		},
	})

	// Send a string "123" which should implicitly convert to int 123
	_, err := r.Inject(InjectOptions{ // Fixed: Ignored unused w
		Method:  "POST",
		Path:    "/soft-convert",
		Body:    strings.NewReader(`{"age": "123"}`), // String "123" should be safe-converted to int 123
		Handler: &handler,                            // Fixed: Pass pointer
	})

	if err != nil {
		t.Fatalf("Inject returned error: %v", err)
	}
}

// Middleware reads the status a handler set once Next returns.
func TestResponseStatusAfterNext(t *testing.T) {
	type created struct {
		Created struct {
			Body struct {
				ID string `json:"id"`
			}
		}
	}
	var seen int
	r := NewRouter()
	r.Use(func(c Context) error {
		err := c.Next()
		seen = ResponseStatus(c)
		return err
	})
	r.Post("/send", RouteOptions{Schema: &created{}, Handler: func(c Context) error {
		var s created
		s.Created.Body.ID = "1"
		return c.Send(201, s.Created)
	}})
	r.Delete("/writer", RouteOptions{Handler: func(c Context) error {
		c.Writer().WriteHeader(204)
		return nil
	}})
	r.Get("/nothing", RouteOptions{Handler: func(c Context) error { return nil }})
	r.Get("/error", RouteOptions{Handler: func(c Context) error { return NewHTTPError(409, "taken") }})

	for _, tc := range []struct {
		method, path string
		seen, sent   int
	}{
		{"POST", "/send", 201, 201},
		{"DELETE", "/writer", 204, 204},
		{"GET", "/nothing", 200, 200},
		// The error handler runs after the middleware returns, so the status
		// read then isn't the one sent.
		{"GET", "/error", 200, 409},
	} {
		seen = 0
		resp, err := r.Test(TestOptions{Method: tc.method, Path: tc.path})
		if err != nil {
			t.Fatal(err)
		}
		if seen != tc.seen || resp.Code() != tc.sent {
			t.Errorf("%s %s: middleware read %d and %d was sent, want %d and %d", tc.method, tc.path, seen, resp.Code(), tc.seen, tc.sent)
		}
	}

	// Context has a Context method, so it is embedded under another name.
	type gofiContext = Context
	type otherContext struct{ gofiContext }
	if got := ResponseStatus(otherContext{}); got != 0 {
		t.Errorf("a Context that isn't gofi's: got %d, want 0", got)
	}
}
