package gofi

import (
	"bufio"
	stdcontext "context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttputil"
)

func TestStream(t *testing.T) {
	mux := NewRouter()

	type streamSchema struct {
		Ok struct {
			Header struct {
				ContentType  string `json:"content-type" validate:"required" default:"text/event-stream"`
				Connection   string `json:"connection" default:"keep-alive"`
				CacheControl string `json:"cache-control" default:"no-cache"`
			}
			Body string `validate:"required"`
		}
	}

	mux.Get("/events", RouteOptions{
		Schema: &streamSchema{},
		Handler: func(c Context) error {
			var s streamSchema
			return c.SendStream(200, s.Ok, func(w *bufio.Writer) error {
				for i := 0; i < 3; i++ {
					if _, err := fmt.Fprintf(w, "data: event %d\n\n", i); err != nil {
						return err
					}
					if err := w.Flush(); err != nil {
						return err
					}
					time.Sleep(10 * time.Millisecond)
				}
				return nil
			})
		},
	})

	port := 38473
	addr := fmt.Sprintf(":%d", port)

	go func() {
		_ = mux.Listen(addr)
	}()

	time.Sleep(100 * time.Millisecond) // Let server start

	resp, err := http.Get(fmt.Sprintf("http://localhost:%d/events", port))
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("Expected Content-Type text/event-stream, got %s", resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("Expected Cache-Control no-cache, got %s", resp.Header.Get("Cache-Control"))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read body: %v", err)
	}

	expected := "data: event 0\n\ndata: event 1\n\ndata: event 2\n\n"
	if string(body) != expected {
		t.Errorf("Expected body '%s', got '%s'", expected, string(body))
	}

	_ = mux.Shutdown()
}

// Audit API-04: a Stream producer whose stream is replaced, here by the
// handler's own response, has its context cancelled, so a producer waiting on
// it returns and the request context goes back to the pool.
func TestAuditReplacedStreamIsCancelled(t *testing.T) {
	r := NewRouter()
	var captured *context
	returned := make(chan error, 1)
	r.Get("/s", RouteOptions{Handler: func(c Context) error {
		captured = c.(*context)
		if err := Stream(c, StreamOptions{}, func(ctx stdcontext.Context, w *bufio.Writer) error {
			select {
			case <-ctx.Done():
				returned <- ctx.Err()
			case <-time.After(5 * time.Second):
				returned <- errors.New("still waiting")
			}
			return nil
		}); err != nil {
			return err
		}
		return c.SendString(200, "replaced")
	}})
	ln := fasthttputil.NewInmemoryListener()
	srv := &fasthttp.Server{Handler: r.Handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	client := &http.Client{Transport: &http.Transport{Dial: func(string, string) (net.Conn, error) { return ln.Dial() }}}
	resp, err := client.Get("http://x/s")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "replaced" {
		t.Fatalf("body %q", body)
	}
	if err := <-returned; !errors.Is(err, stdcontext.Canceled) {
		t.Fatalf("producer: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for captured.refs.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := captured.refs.Load(); n != 0 {
		t.Fatalf("context still held by %d", n)
	}
}
