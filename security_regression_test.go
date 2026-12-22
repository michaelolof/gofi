package gofi_test

// Security regressions for the findings in gofi-docs/security-audit-2.md.
// Each test names the finding it covers. Panic cases run in a subprocess so a
// regression that terminates the process is reported as a test failure.

import (
	"bufio"
	stdcontext "context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/michaelolof/gofi"
	"github.com/michaelolof/gofi/middleware"
)

// startServer serves s on a pre-bound ephemeral listener and shuts it down
// with a bounded context, so a blocked handler cannot hang the test run.
func startServer(t *testing.T, s *gofi.FasthttpServer) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.ListenOnListener(ln) }()
	t.Cleanup(func() {
		ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 2*time.Second)
		defer cancel()
		_ = s.ShutdownWithContext(ctx)
		_ = ln.Close()
	})
	return ln.Addr().String()
}

// rawRequest writes req on a fresh connection and returns the full response.
func rawRequest(t *testing.T, addr, req string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(conn)
	return string(out)
}

// httpGet issues a GET through net/http, which decodes chunked bodies.
func httpGet(t *testing.T, addr, path string) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + addr + path)
	if err != nil {
		t.Errorf("GET %s: %v", path, err)
		return 0, ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func get(path string) string {
	return "GET " + path + " HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"
}

// inSubprocess runs the named test in a child process with child set, and
// fails if the child exits abnormally (for example by an unrecovered panic).
func inSubprocess(t *testing.T, child func(t *testing.T)) {
	t.Helper()
	if os.Getenv("GOFI_SECURITY_CHILD") == t.Name() {
		child(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "GOFI_SECURITY_CHILD="+t.Name())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS") {
		t.Fatalf("child process failed (%v):\n%s", err, out)
	}
}

// F-02, F-23: a malformed escape on a Router.Static route must not reach
// net/http as a nil request, and handler panics must not end the process.
func TestSecurityStaticMalformedEscapeDoesNotCrash(t *testing.T) {
	inSubprocess(t, func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o644); err != nil {
			t.Fatal(err)
		}
		s := gofi.NewFasthttpServer()
		s.Router().Static("/static", dir)
		addr := startServer(t, s)

		if out := rawRequest(t, addr, get("/static/%zz")); !strings.HasPrefix(out, "HTTP/1.1 4") {
			t.Fatalf("malformed escape: want a 4xx, got %q", out)
		}
		if out := rawRequest(t, addr, get("/static/a.txt")); !strings.HasSuffix(out, "hi") {
			t.Fatalf("server did not keep serving after malformed escape: %q", out)
		}
	})
}

func TestSecurityHandlerAndErrorHandlerPanicsAreContained(t *testing.T) {
	inSubprocess(t, func(t *testing.T) {
		s := gofi.NewFasthttpServer()
		r := s.Router()
		r.Get("/panic", gofi.RouteOptions{Handler: func(c gofi.Context) error { panic("secret-db-password") }})
		r.Get("/error", gofi.RouteOptions{Handler: func(c gofi.Context) error { return errors.New("boom") }})
		r.Get("/ok", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
		// The error handler itself panics for /error.
		r.UseErrorHandler(func(err error, c gofi.Context) {
			if err.Error() == "boom" {
				panic("error handler failed")
			}
			_ = c.SendString(500, "handled")
		})
		addr := startServer(t, s)

		out := rawRequest(t, addr, get("/panic"))
		if !strings.HasPrefix(out, "HTTP/1.1 500") || strings.Contains(out, "secret-db-password") {
			t.Fatalf("handler panic: want generic 500, got %q", out)
		}
		if out := rawRequest(t, addr, get("/ok")); !strings.HasSuffix(out, "ok") {
			t.Fatalf("server did not recover after handler panic: %q", out)
		}

		if out := rawRequest(t, addr, get("/error")); !strings.HasPrefix(out, "HTTP/1.1 500") {
			t.Fatalf("error-handler panic: want 500, got %q", out)
		}
		if out := rawRequest(t, addr, get("/ok")); !strings.HasSuffix(out, "ok") {
			t.Fatalf("server did not recover after error-handler panic: %q", out)
		}
	})
}

func TestSecurityStreamProducerPanicIsContained(t *testing.T) {
	inSubprocess(t, func(t *testing.T) {
		s := gofi.NewFasthttpServer()
		r := s.Router()
		r.Get("/stream", gofi.RouteOptions{Handler: func(c gofi.Context) error {
			return c.SetBodyStreamWriter(func(w *bufio.Writer) error { panic("producer failed") })
		}})
		r.Get("/ok", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
		addr := startServer(t, s)

		_ = rawRequest(t, addr, get("/stream"))
		if out := rawRequest(t, addr, get("/ok")); !strings.HasSuffix(out, "ok") {
			t.Fatalf("server did not survive a stream producer panic: %q", out)
		}
	})
}

// F-24: middleware added through one router group must not replace middleware
// held by a retained sibling or child group.
func TestSecurityRetainedGroupsKeepTheirMiddleware(t *testing.T) {
	deny := func(c gofi.Context) error { return gofi.NewHTTPError(http.StatusUnauthorized, "denied") }
	other := func(c gofi.Context) error { return c.Next() }
	secret := gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "SECRET") }}

	t.Run("sibling Use", func(t *testing.T) {
		r := gofi.NewRouter()
		admin := r.Route("/admin", func(r gofi.Router) { r.Use(deny) })
		r.Route("/public", func(r gofi.Router) { r.Use(other) })
		admin.Get("/secret", secret)
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/admin/secret"})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("auth middleware bypassed: %d %q", resp.StatusCode, resp.BodyString())
		}
	})

	t.Run("root Use after child Use", func(t *testing.T) {
		r := gofi.NewRouter()
		api := r.Route("/api", func(r gofi.Router) { r.Use(deny) })
		r.Use(other)
		api.Get("/users", secret)
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/api/users"})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("auth middleware bypassed: %d %q", resp.StatusCode, resp.BodyString())
		}
	})

	t.Run("nested groups and With", func(t *testing.T) {
		r := gofi.NewRouter()
		var outer gofi.Router
		r.Group(func(g gofi.Router) {
			g.Use(deny)
			outer = g.With(other)
			g.Group(func(inner gofi.Router) { inner.Use(other) })
		})
		outer.Get("/x", secret)
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/x"})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("auth middleware bypassed: %d %q", resp.StatusCode, resp.BodyString())
		}
	})
}

// F-25: decoded request data must not split response headers.
func TestSecurityRedirectCaptureCannotInjectHeaders(t *testing.T) {
	s := gofi.NewFasthttpServer()
	s.Router().Use(middleware.Redirect(middleware.RedirectConfig{Rules: map[string]string{"/old/*": "/new/$1"}}))
	s.Router().Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "x") }})
	addr := startServer(t, s)

	out := rawRequest(t, addr, get("/old/a%0d%0aSet-Cookie:%20session=attacker"))
	if strings.Contains(out, "\r\nSet-Cookie:") {
		t.Fatalf("header injected through redirect capture:\n%s", out)
	}
	if !strings.Contains(out, "Location: /new/a%0D%0ASet-Cookie:%20session=attacker") {
		t.Fatalf("expected an escaped Location header:\n%s", out)
	}

	out = rawRequest(t, addr, get("/old/%5Cevil.com"))
	if strings.Contains(out, "Location: /new/\\") {
		t.Fatalf("backslash left unescaped in Location:\n%s", out)
	}
}

func TestSecurityAdapterHeaderControlBytesFailSafely(t *testing.T) {
	r := gofi.NewRouter()
	r.Get("/h", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		c.Writer().Header().Set("X-Name", c.Query("v"))
		return c.SendString(200, "body")
	}})
	resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/h", Query: map[string]string{"v": "a%0d%0aSet-Cookie:%20x=1"}})
	if resp.StatusCode != http.StatusInternalServerError || resp.HasHeader("Set-Cookie") || resp.HasHeader("X-Name") {
		t.Fatalf("want a generic 500 without the header, got %d %v", resp.StatusCode, resp.HeaderMap)
	}
}

type headerSchema struct {
	Ok struct {
		Header struct {
			Name string `json:"x-name"`
		}
	}
}

func TestSecuritySchemaHeaderControlBytesRejected(t *testing.T) {
	r := gofi.NewRouter()
	r.Get("/h", gofi.RouteOptions{Schema: &headerSchema{}, Handler: func(c gofi.Context) error {
		var s headerSchema
		s.Ok.Header.Name = c.Query("v")
		return c.Send(200, s.Ok)
	}})
	resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/h", Query: map[string]string{"v": "a%0d%0aSet-Cookie:%20x=1"}})
	if resp.StatusCode == http.StatusOK || resp.HasHeader("Set-Cookie") {
		t.Fatalf("schema header with CR/LF was written: %d %v", resp.StatusCode, resp.HeaderMap)
	}
}

// F-27: a returned error or a 404/405 outcome must never become a cached 200.
func TestSecurityCacheDoesNotStoreErrors(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(must(middleware.Cache(middleware.CacheConfig{})))
	var calls atomic.Int32
	r.Get("/item", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		if calls.Add(1) == 1 {
			return gofi.NewHTTPError(http.StatusServiceUnavailable, "db unavailable")
		}
		return c.SendString(200, "real content")
	}})

	first, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/item"})
	second, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/item"})
	if first.StatusCode != http.StatusServiceUnavailable || second.StatusCode != 200 || second.BodyString() != "real content" {
		t.Fatalf("error was cached: first=%d second=%d %q", first.StatusCode, second.StatusCode, second.BodyString())
	}

	for i := 0; i < 2; i++ {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/missing"})
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("404 replayed from cache as %d on attempt %d", resp.StatusCode, i+1)
		}
	}
}

// F-28: the static helpers must not serve dotfiles or listings, and the
// middleware must not shadow routes or match on partial segments.
func TestSecurityStaticMiddlewareDefaults(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, ".env"), "DB_PASSWORD=hunter2")
	mustWrite(t, filepath.Join(dir, ".git", "config"), "secret")
	mustWrite(t, filepath.Join(dir, "users", "readme.txt"), "users dir")
	mustWrite(t, filepath.Join(dir, "app.js"), "js")

	r := gofi.NewRouter()
	r.Use(middleware.Static(middleware.StaticConfig{Root: dir}))
	r.Get("/", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "home") }})
	r.Get("/users", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "users-handler") }})

	cases := []struct {
		path   string
		status int
		body   string
	}{
		{"/.env", http.StatusNotFound, ""},
		{"/.git/config", http.StatusNotFound, ""},
		{"/", 200, "home"},
		{"/users", 200, "users-handler"},
		{"/app.js", 200, "js"},
	}
	for _, tc := range cases {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: tc.path})
		if resp.StatusCode != tc.status || (tc.body != "" && resp.BodyString() != tc.body) {
			t.Errorf("GET %s: want %d %q, got %d %q", tc.path, tc.status, tc.body, resp.StatusCode, resp.BodyString())
		}
		if strings.Contains(resp.BodyString(), "hunter2") {
			t.Errorf("GET %s leaked a dotfile", tc.path)
		}
	}
}

func TestSecurityStaticMiddlewarePrefixAndRestore(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "ity"), "wrong file")
	mustWrite(t, filepath.Join(dir, "app.js"), "js")

	r := gofi.NewRouter()
	r.Use(middleware.Static(middleware.StaticConfig{Root: dir, Prefix: "/public"}))
	var seenPath string
	r.Get("/publicity", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "publicity") }})
	r.Get("/public/missing", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		seenPath = c.Path()
		return c.SendString(200, "fallback")
	}})

	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/publicity"}); resp.BodyString() != "publicity" {
		t.Errorf("/public matched /publicity: %q", resp.BodyString())
	}
	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/public/app.js"}); resp.BodyString() != "js" {
		t.Errorf("prefixed file not served: %q", resp.BodyString())
	}
	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/public/missing"}); resp.BodyString() != "fallback" || seenPath != "/public/missing" {
		t.Errorf("fallback did not restore the path: body=%q path=%q", resp.BodyString(), seenPath)
	}
}

// The prefixed path is decoded once by the request and was decoded again by
// SetPath, so a double-encoded dot passed the dotfile check (F-28 bypass).
func TestSecurityStaticMiddlewareDoubleEncodedDotfile(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, ".env"), "DB_PASSWORD=hunter2")
	mustWrite(t, filepath.Join(dir, ".git", "config"), "[core] secret")
	mustWrite(t, filepath.Join(dir, "sub", "a.txt"), "a")
	mustWrite(t, filepath.Join(dir, "100%.txt"), "percent")

	r := gofi.NewRouter()
	r.Use(middleware.Static(middleware.StaticConfig{Root: dir, Prefix: "/public"}))
	for _, p := range []string{"/public/%252eenv", "/public/%252egit/config", "/public/sub/%252e%252e/%252eenv", "/public/%25%32%65env"} {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: p})
		if resp.StatusCode == http.StatusOK || strings.Contains(resp.BodyString(), "hunter2") || strings.Contains(resp.BodyString(), "secret") {
			t.Errorf("GET %s served a dotfile: %d %q", p, resp.StatusCode, resp.BodyString())
		}
	}
	// A file whose name holds '%' is still served.
	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/public/100%25.txt"}); resp.StatusCode != http.StatusOK || resp.BodyString() != "percent" {
		t.Errorf("GET /public/100%%25.txt: %d %q", resp.StatusCode, resp.BodyString())
	}
}

// Rewrite substitutes the decoded capture, and SetPath decoded it again, so
// "%252e%252e" became ".." and the path left the rewrite target.
func TestSecurityRewriteDoesNotDecodeTwice(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(middleware.Rewrite(middleware.RewriteConfig{Rules: map[string]string{"/a/*": "/b/$1"}}))
	var seen string
	r.Get("/a/*rest", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		seen = c.Path()
		return c.SendString(200, "ok")
	}})
	for target, want := range map[string]string{
		"/a/x":                 "/b/x",
		"/a/%252e%252e/secret": "/b/%2e%2e/secret",
		"/a/%2525":             "/b/%25",
	} {
		seen = ""
		if _, err := r.Test(gofi.TestOptions{Method: "GET", Path: target}); err != nil {
			t.Fatal(err)
		}
		if seen != want {
			t.Errorf("GET %s: path after Rewrite is %q, want %q", target, seen, want)
		}
	}
}

// Compress deleted Content-Length, which fasthttp reads as zero for a stream,
// so every streamed response was dropped. Streams are now left uncompressed.
func TestSecurityCompressLeavesStreamsIntact(t *testing.T) {
	s := gofi.NewFasthttpServer()
	s.Router().Use(middleware.Compress())
	s.Router().Get("/stream", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SetBodyStreamWriter(func(w *bufio.Writer) error {
			for i := range 3 {
				fmt.Fprintf(w, "event-%d\n", i)
				if err := w.Flush(); err != nil {
					return err
				}
			}
			return nil
		})
	}})
	s.Router().Get("/text", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, strings.Repeat("compress me ", 100))
	}})
	addr := startServer(t, s)

	for _, ae := range []string{"", "Accept-Encoding: gzip\r\n"} {
		out := rawRequest(t, addr, "GET /stream HTTP/1.1\r\nHost: x\r\n"+ae+"Connection: close\r\n\r\n")
		if !strings.HasPrefix(out, "HTTP/1.1 200 ") || !strings.Contains(out, "event-2") || strings.Contains(out, "Content-Encoding") {
			t.Errorf("stream with %q: %q", strings.TrimSpace(ae), out)
		}
	}
	if out := rawRequest(t, addr, "GET /text HTTP/1.1\r\nHost: x\r\nAccept-Encoding: gzip\r\nConnection: close\r\n\r\n"); !strings.Contains(out, "Content-Encoding: gzip") {
		t.Errorf("a buffered response is still compressed: %q", out)
	}
}

func TestSecurityRouterStaticHidesDotfilesAndListings(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, ".env"), "SECRET=1")
	mustWrite(t, filepath.Join(dir, "app.js"), "js")
	mustWrite(t, filepath.Join(dir, "site", "index.html"), "index")

	r := gofi.NewRouter()
	r.Static("/static", dir)
	cases := []struct {
		path   string
		status int
		body   string
	}{
		{"/static/", http.StatusNotFound, ""},
		{"/static/.env", http.StatusNotFound, ""},
		{"/static/app.js", 200, "js"},
		{"/static/site/", 200, "index"},
	}
	for _, tc := range cases {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: tc.path})
		if resp.StatusCode != tc.status || (tc.body != "" && resp.BodyString() != tc.body) {
			t.Errorf("GET %s: want %d %q, got %d %q", tc.path, tc.status, tc.body, resp.StatusCode, resp.BodyString())
		}
	}
}

// Static inside Route added the Route prefix twice, so nothing was served.
func TestRouterStaticInsideRoute(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "app.js"), "js")
	mustWrite(t, filepath.Join(dir, ".env"), "SECRET=1")

	r := gofi.NewRouter()
	r.Route("/api", func(r gofi.Router) {
		r.Static("/assets", dir)
		r.Route("/v1", func(r gofi.Router) { r.Static("files", dir) })
	})
	for path, want := range map[string]int{
		"/api/assets/app.js":          200,
		"/api/v1/files/app.js":        200,
		"/api/assets/.env":            http.StatusNotFound,
		"/api/api/assets/app.js":      http.StatusNotFound,
		"/api/v1/api/v1/files/app.js": http.StatusNotFound,
	} {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: path})
		if resp.StatusCode != want || (want == 200 && resp.BodyString() != "js") {
			t.Errorf("GET %s: want %d, got %d %q", path, want, resp.StatusCode, resp.BodyString())
		}
	}
}

// F-15: standard middleware receives a usable server-style request.
func TestSecurityWrapMiddlewareReceivesRequest(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(gofi.WrapMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Header.Get("Authorization") != "Bearer token" || req.Host != "localhost" || req.URL.Path != "/" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, req)
		})
	}))
	r.Get("/", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	resp, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/", Headers: map[string]string{"Authorization": "Bearer token"}})
	if err != nil || resp.StatusCode != 200 || resp.BodyString() != "ok" {
		t.Fatalf("want 200 ok, got %d %q err=%v", resp.StatusCode, resp.BodyString(), err)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// F-17: streams are delivered incrementally and the handler returns before the
// producer finishes.
func TestSecurityLargeStreamIsDelivered(t *testing.T) {
	s := gofi.NewFasthttpServer()
	handlerReturned := make(chan struct{})
	s.Router().Get("/big", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		defer close(handlerReturned)
		return c.SetBodyStreamWriter(func(w *bufio.Writer) error {
			<-handlerReturned
			chunk := strings.Repeat("x", 1024)
			for i := 0; i < 1024; i++ {
				if _, err := w.WriteString(chunk); err != nil {
					return err
				}
			}
			return nil
		})
	}})
	addr := startServer(t, s)

	status, body := httpGet(t, addr, "/big")
	if status != 200 || len(body) != 1<<20 || strings.Count(body, "x") != 1<<20 {
		t.Fatalf("want the full 1 MiB stream, got %d with %d bytes", status, len(body))
	}
}

func TestSecuritySSEEventArrivesBeforeProducerFinishes(t *testing.T) {
	s := gofi.NewFasthttpServer()
	finish := make(chan struct{})
	s.Router().Get("/sse", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		c.Request().Context().Response.Header.SetContentType("text/event-stream")
		return c.SetBodyStreamWriter(func(w *bufio.Writer) error {
			fmt.Fprint(w, "data: first\n\n")
			if err := w.Flush(); err != nil {
				return err
			}
			<-finish
			return nil
		})
	}})
	addr := startServer(t, s)
	defer close(finish)

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	io.WriteString(conn, get("/sse"))
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("first event not delivered while the producer was running: %v", err)
		}
		if strings.Contains(line, "data: first") {
			return
		}
	}
}

func TestSecurityStreamErrorsReachOnStreamError(t *testing.T) {
	r := gofi.NewRouter()
	got := make(chan error, 1)
	r.Get("/s", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		if err := gofi.OnStreamError(c, func(err error) { got <- err }); err != nil {
			return err
		}
		return c.SetBodyStreamWriter(func(w *bufio.Writer) error { return errors.New("upstream closed") })
	}})
	if _, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/s"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if err.Error() != "upstream closed" {
			t.Fatalf("unexpected stream error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream error was not delivered")
	}
}

type streamParamSchema struct {
	Request struct {
		Path struct {
			ID string `json:"id"`
		}
	}
}

// IP-05 ownership: a producer keeps its context, parameters and bound result
// after the handler returns, while other requests reuse pooled contexts.
func TestSecurityStreamProducerKeepsItsContext(t *testing.T) {
	s := gofi.NewFasthttpServer()
	r := s.Router()
	release := make(chan struct{})
	r.Get("/s/:id", gofi.RouteOptions{Schema: &streamParamSchema{}, Handler: func(c gofi.Context) error {
		bound, err := gofi.ValidateAndBind[streamParamSchema](c)
		if err != nil {
			return err
		}
		return c.SetBodyStreamWriter(func(w *bufio.Writer) error {
			<-release
			_, err := fmt.Fprintf(w, "param=%s bound=%s", c.Param("id"), bound.Request.Path.ID)
			return err
		})
	}})
	r.Get("/b/:id", gofi.RouteOptions{Schema: &streamParamSchema{}, Handler: func(c gofi.Context) error {
		bound, err := gofi.ValidateAndBind[streamParamSchema](c)
		if err != nil {
			return err
		}
		return c.SendString(200, bound.Request.Path.ID)
	}})
	addr := startServer(t, s)

	result := make(chan string, 1)
	go func() {
		_, body := httpGet(t, addr, "/s/AAAA")
		result <- body
	}()
	time.Sleep(50 * time.Millisecond)
	for i := 0; i < 50; i++ {
		_ = rawRequest(t, addr, get(fmt.Sprintf("/b/Z%03d", i)))
	}
	close(release)
	if out := <-result; out != "param=AAAA bound=AAAA" {
		t.Fatalf("producer saw another request's state: %q", out)
	}
}

func TestSecurityCacheBypassesStreams(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(must(middleware.Cache(middleware.CacheConfig{})), middleware.ETag())
	r.Get("/s", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SetBodyStreamWriter(func(w *bufio.Writer) error {
			_, err := w.WriteString("streamed")
			return err
		})
	}})
	for i := 0; i < 2; i++ {
		resp, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/s"})
		if err != nil || resp.BodyString() != "streamed" {
			t.Fatalf("attempt %d: want streamed body, got %q err=%v", i+1, resp.BodyString(), err)
		}
	}
}

type nameSchema struct {
	Request struct {
		Body struct {
			Name string `json:"name" validate:"required"`
		}
	}
}

// F-08: parsers reject bodies over their limit instead of accepting a prefix.
func TestSecurityParserLimitsRejectOverflow(t *testing.T) {
	r := gofi.NewRouter()
	r.RegisterBodyParser(&gofi.JSONBodyParser{MaxRequestSize: 64}, &gofi.FormBodyParser{MaxRequestSize: 64})
	handler := func(c gofi.Context) error {
		s, err := gofi.ValidateAndBind[nameSchema](c)
		if err != nil {
			return err
		}
		return c.SendString(200, s.Request.Body.Name)
	}
	r.Post("/n", gofi.RouteOptions{Schema: &nameSchema{}, Handler: handler})

	post := func(contentType, body string) *gofi.InjectResponse {
		resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/n",
			Headers: map[string]string{"Content-Type": contentType}, Body: strings.NewReader(body)})
		return resp
	}

	exact := `{"name":"alice"}` + strings.Repeat(" ", 64-len(`{"name":"alice"}`))
	if resp := post("application/json", exact); resp.StatusCode != 200 {
		t.Errorf("JSON at the limit rejected: %d %q", resp.StatusCode, resp.BodyString())
	}
	if resp := post("application/json", exact+"X"); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("JSON one byte over the limit: want 413, got %d %q", resp.StatusCode, resp.BodyString())
	}
	if resp := post("application/x-www-form-urlencoded", "name=alice&pad="+strings.Repeat("a", 64)); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("form over the limit: want 413, got %d %q", resp.StatusCode, resp.BodyString())
	}
}

// Audit API-03: the built-in parsers take Config.BodyLimit as their limit when
// their own MaxRequestSize is zero, so one setting governs every body; a
// parser's own non-zero MaxRequestSize still wins.
func TestAuditParsersInheritBodyLimit(t *testing.T) {
	route := func(r gofi.Router) gofi.Router {
		r.Post("/n", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
			if _, err := gofi.ValidateAndBind[nameSchema](c); err != nil {
				return err
			}
			return c.SendString(200, "ok")
		}})
		return r
	}
	post := func(r gofi.Router, contentType, body string) int {
		resp, err := r.Test(gofi.TestOptions{Method: "POST", Path: "/n",
			Headers: map[string]string{"Content-Type": contentType}, Body: strings.NewReader(body)})
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	json := func(size int) string {
		head := `{"name":"alice"}`
		return head + strings.Repeat(" ", size-len(head))
	}
	form := func(size int) string {
		head := "name=alice&pad="
		return head + strings.Repeat("a", size-len(head))
	}
	multipartBody := func(size int) string {
		head := "--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nalice\r\n--b\r\nContent-Disposition: form-data; name=\"pad\"\r\n\r\n"
		tail := "\r\n--b--\r\n"
		return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
	}
	const mp = "multipart/form-data; boundary=b"

	// The default limit is 4 MiB, above the 1 MiB the JSON parser used to take.
	r := route(gofi.NewRouter())
	if code := post(r, "application/json", json(2<<20)); code != 200 {
		t.Errorf("2 MiB JSON under the default 4 MiB limit: got %d", code)
	}

	configured := gofi.NewRouter()
	configured.Configure(gofi.Config{BodyLimit: 1 << 16})
	route(configured)
	for name, body := range map[string]func(int) string{"application/json": json, "application/x-www-form-urlencoded": form, mp: multipartBody} {
		if code := post(configured, name, body(1<<16)); code != 200 {
			t.Errorf("%s at Config.BodyLimit: got %d", name, code)
		}
		if code := post(configured, name, body(1<<16+1)); code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s one byte over Config.BodyLimit: want 413, got %d", name, code)
		}
	}

	own := gofi.NewRouter()
	own.Configure(gofi.Config{BodyLimit: 1 << 16})
	own.RegisterBodyParser(&gofi.JSONBodyParser{MaxRequestSize: 1 << 17})
	route(own)
	if code := post(own, "application/json", json(1<<17)); code != 200 {
		t.Errorf("JSON within the parser's own MaxRequestSize: got %d", code)
	}
}

func TestSecurityMultipartLimitApplied(t *testing.T) {
	r := gofi.NewRouter()
	r.RegisterBodyParser(&gofi.MultipartBodyParser{MaxRequestSize: 64})
	r.Post("/n", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
		if _, err := gofi.ValidateAndBind[nameSchema](c); err != nil {
			return err
		}
		return c.SendString(200, "ok")
	}})
	body := "--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\n" + strings.Repeat("a", 128) + "\r\n--b--\r\n"
	resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/n",
		Headers: map[string]string{"Content-Type": "multipart/form-data; boundary=b"}, Body: strings.NewReader(body)})
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("multipart over MaxRequestSize: want 413, got %d %q", resp.StatusCode, resp.BodyString())
	}
}

type numberSchema struct {
	Request struct {
		Body struct {
			Small  int8    `json:"small"`
			Count  uint    `json:"count"`
			Whole  int     `json:"whole"`
			Single float32 `json:"single"`
		}
	}
}

// IP-06: numeric binding never wraps, truncates or flips sign.
func TestSecurityNumericBindingIsExact(t *testing.T) {
	r := gofi.NewRouter()
	r.Post("/n", gofi.RouteOptions{Schema: &numberSchema{}, Handler: func(c gofi.Context) error {
		s, err := gofi.ValidateAndBind[numberSchema](c)
		if err != nil {
			return gofi.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		b := s.Request.Body
		return c.SendString(200, fmt.Sprintf("%d %d %d %v", b.Small, b.Count, b.Whole, b.Single))
	}})
	post := func(body string) *gofi.InjectResponse {
		resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/n",
			Headers: map[string]string{"Content-Type": "application/json"}, Body: strings.NewReader(body)})
		return resp
	}

	if resp := post(`{"small":127,"count":3,"whole":4,"single":1.5}`); resp.StatusCode != 200 || resp.BodyString() != "127 3 4 1.5" {
		t.Fatalf("valid numbers rejected: %d %q", resp.StatusCode, resp.BodyString())
	}
	for _, body := range []string{
		`{"small":300}`,
		`{"count":-1}`,
		`{"whole":1.5}`,
		`{"single":1e300}`,
	} {
		if resp := post(body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: want rejection, got %d %q", body, resp.StatusCode, resp.BodyString())
		}
	}
}

type nestedFormSchema struct {
	Request struct {
		Body struct {
			Inner struct {
				ID   uint16 `json:"id" validate:"max=100"`
				Tags []int  `json:"tags"`
				Rows []struct {
					Key string `json:"key" validate:"required,max=3"`
				} `json:"rows"`
			} `json:"inner"`
		}
	}
}

// IP-20 (found by FuzzBindFormBody): nested form fields are cast and validated
// like top-level ones, so bad input is a 400 naming the full field path.
func TestSecurityNestedFormFieldsAreValidated(t *testing.T) {
	r := gofi.NewRouter()
	r.Post("/n", gofi.RouteOptions{Schema: &nestedFormSchema{}, Handler: func(c gofi.Context) error {
		s, err := gofi.ValidateAndBind[nestedFormSchema](c)
		if err != nil {
			return err
		}
		in := s.Request.Body.Inner
		return c.SendString(200, fmt.Sprint(in.ID, in.Tags, len(in.Rows)))
	}})
	post := func(body string) *gofi.InjectResponse {
		resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/n",
			Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, Body: strings.NewReader(body)})
		return resp
	}

	if resp := post("inner.id=7&inner.tags=1&inner.tags=2&inner.rows.0.key=a"); resp.StatusCode != 200 || resp.BodyString() != "7 [1 2] 1" {
		t.Fatalf("valid nested form rejected: %d %q", resp.StatusCode, resp.BodyString())
	}
	for body, field := range map[string]string{
		"inner.id":                 "inner.id",
		"inner.id=x":               "inner.id",
		"inner.id=101":             "inner.id",
		"inner.tags=1&inner.tags=": "inner.tags.1",
		"inner.rows.0.key=abcd":    "inner.rows.0.key",
		"inner.rows.0.other=1":     "inner.rows.0.key",
	} {
		resp := post(body)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(resp.BodyString(), field) {
			t.Errorf("%q: want 400 naming %s, got %d %q", body, field, resp.StatusCode, resp.BodyString())
		}
	}
}

type encodeDefaultsItem struct {
	Label string  `json:"label" default:"none"`
	Hits  uint    `json:"hits,omitempty"`
	Rate  float64 `json:"rate,omitempty"`
}

type encodeDefaultsSchema struct {
	Ok struct {
		Body []encodeDefaultsItem
	}
}

type badMarshaler struct{}

func (badMarshaler) MarshalJSON() ([]byte, error) { return []byte(`1,"admin":true`), nil }

type badMarshalerSchema struct {
	Ok struct {
		Body struct {
			Value badMarshaler `json:"value"`
		}
	}
}

type schemalessHolder struct {
	Ok struct {
		Body struct {
			Any any `json:"any"`
		}
	}
}

type withUnexported struct {
	Shown  string `json:"shown"`
	hidden string
}

// Response encoding: defaults are encoded, never written into shared data;
// marshaler output must be one JSON value; schemaless structs skip
// unexported fields; omitempty covers zero unsigned and float values.
func TestSecurityResponseEncoding(t *testing.T) {
	shared := []encodeDefaultsItem{{}, {Label: "set", Hits: 2, Rate: 0.5}}
	r := gofi.NewRouter()
	r.Get("/defaults", gofi.RouteOptions{Schema: &encodeDefaultsSchema{}, Handler: func(c gofi.Context) error {
		var s encodeDefaultsSchema
		s.Ok.Body = shared
		return c.Send(200, s.Ok)
	}})
	r.Get("/marshaler", gofi.RouteOptions{Schema: &badMarshalerSchema{}, Handler: func(c gofi.Context) error {
		return c.Send(200, badMarshalerSchema{}.Ok)
	}})
	r.Get("/any", gofi.RouteOptions{Schema: &schemalessHolder{}, Handler: func(c gofi.Context) error {
		var s schemalessHolder
		s.Ok.Body.Any = withUnexported{Shown: "yes", hidden: "no"}
		return c.Send(200, s.Ok)
	}})
	get := func(path string) *gofi.InjectResponse {
		resp, err := r.Test(gofi.TestOptions{Method: "GET", Path: path})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp := get("/defaults"); resp.BodyString() != `[{"label":"none"},{"label":"set","hits":2,"rate":0.5}]` {
				t.Errorf("defaults: got %d %s", resp.StatusCode, resp.BodyString())
			}
		}()
	}
	wg.Wait()
	if shared[0].Label != "" {
		t.Fatalf("encoding wrote the default into shared data: %+v", shared[0])
	}
	if resp := get("/marshaler"); resp.StatusCode != 500 || strings.Contains(resp.BodyString(), "admin") {
		t.Fatalf("invalid MarshalJSON output: got %d %s", resp.StatusCode, resp.BodyString())
	}
	if resp := get("/any"); resp.StatusCode != 200 || resp.BodyString() != `{"any":{"shown":"yes"}}` {
		t.Fatalf("schemaless struct: got %d %s", resp.StatusCode, resp.BodyString())
	}
}

// F-05, F-06, F-07: cache isolation, eligibility, replay and size limits.
func TestSecurityCacheBoundaries(t *testing.T) {
	newRouter := func(cfg middleware.CacheConfig, handler gofi.HandlerFunc) gofi.Router {
		r := gofi.NewRouter()
		r.Use(must(middleware.Cache(cfg)))
		r.Get("/r", gofi.RouteOptions{Handler: handler})
		return r
	}
	echo := func(c gofi.Context) error {
		return c.SendString(200, string(c.Request().Context().Host())+"|"+c.Query("x")+"|"+c.HeaderVal("Origin"))
	}
	req := func(r gofi.Router, query string, headers map[string]string) string {
		path := "/r"
		if query != "" {
			path += "?" + query
		}
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: path, Headers: headers})
		return resp.BodyString()
	}

	t.Run("host is part of the key", func(t *testing.T) {
		s := gofi.NewFasthttpServer()
		s.Router().Use(must(middleware.Cache(middleware.CacheConfig{})))
		s.Router().Get("/r", gofi.RouteOptions{Handler: echo})
		addr := startServer(t, s)
		hostGet := func(host string) string {
			out := rawRequest(t, addr, "GET /r HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n")
			return out[strings.Index(out, "\r\n\r\n")+4:]
		}
		hostGet("tenant-a")
		if got := hostGet("tenant-b"); !strings.HasPrefix(got, "tenant-b|") {
			t.Fatalf("response cached across hosts: %q", got)
		}
	})

	t.Run("repeated parameters keep their order", func(t *testing.T) {
		var calls atomic.Int32
		r := newRouter(middleware.CacheConfig{}, func(c gofi.Context) error {
			calls.Add(1)
			return echo(c)
		})
		req(r, "x=first&x=second", nil)
		if got := req(r, "x=second&x=first", nil); !strings.Contains(got, "|second|") || calls.Load() != 2 {
			t.Fatalf("reordered parameters shared an entry: %q (calls=%d)", got, calls.Load())
		}
	})

	t.Run("Vary partitions entries", func(t *testing.T) {
		r := newRouter(middleware.CacheConfig{}, func(c gofi.Context) error {
			c.Writer().Header().Set("Vary", "Origin")
			return echo(c)
		})
		req(r, "", map[string]string{"Origin": "https://a.example"})
		if got := req(r, "", map[string]string{"Origin": "https://b.example"}); !strings.HasSuffix(got, "https://b.example") {
			t.Fatalf("Vary: Origin ignored: %q", got)
		}
	})

	bypass := map[string]gofi.HandlerFunc{
		"Set-Cookie": func(c gofi.Context) error {
			c.Writer().Header().Add("Set-Cookie", "session=abc")
			return c.SendString(200, "personal")
		},
		"private": func(c gofi.Context) error {
			c.Writer().Header().Set("Cache-Control", "private")
			return c.SendString(200, "personal")
		},
		"no-store": func(c gofi.Context) error {
			c.Request().Context().Response.Header.Set("Cache-Control", "no-store")
			return c.SendString(200, "personal")
		},
		"Vary *": func(c gofi.Context) error {
			c.Writer().Header().Set("Vary", "*")
			return c.SendString(200, "personal")
		},
		"redirect": func(c gofi.Context) error {
			c.Writer().Header().Set("Location", "/elsewhere")
			return c.SendString(http.StatusFound, "")
		},
	}
	for name, handler := range bypass {
		t.Run("bypass "+name, func(t *testing.T) {
			var calls atomic.Int32
			r := newRouter(middleware.CacheConfig{CacheHeader: true}, func(c gofi.Context) error {
				calls.Add(1)
				return handler(c)
			})
			req(r, "", nil)
			resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/r"})
			if calls.Load() != 2 {
				t.Fatalf("response was cached")
			}
			if cc := resp.Header("Cache-Control"); strings.Contains(cc, "public") {
				t.Fatalf("restrictive response marked public: %q", cc)
			}
		})
	}

	t.Run("replays safe headers only", func(t *testing.T) {
		r := newRouter(middleware.CacheConfig{}, func(c gofi.Context) error {
			c.Writer().Header().Set("ETag", `"v1"`)
			c.Writer().Header().Set("X-Request-Specific", "first")
			return c.SendString(200, "body")
		})
		req(r, "", nil)
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/r"})
		if resp.Header("ETag") != `"v1"` || resp.HasHeader("X-Request-Specific") {
			t.Fatalf("unexpected replayed headers: %v", resp.HeaderMap)
		}
	})

	t.Run("oversize responses are never stored", func(t *testing.T) {
		var calls atomic.Int32
		r := newRouter(middleware.CacheConfig{MaxBytes: 64}, func(c gofi.Context) error {
			calls.Add(1)
			return c.SendString(200, strings.Repeat("a", 128))
		})
		req(r, "", nil)
		req(r, "", nil)
		if calls.Load() != 2 {
			t.Fatalf("response larger than MaxBytes was cached")
		}
	})
}

// F-26: results and parameters retained by a handler keep their values after
// later requests, including requests on the same keep-alive connection.
func TestSecurityRetainedBoundResultIsOwned(t *testing.T) {
	r := gofi.NewRouter()
	var kept *nameSchema
	r.Post("/n", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
		s, err := gofi.ValidateAndBind[nameSchema](c)
		if err != nil {
			return err
		}
		if kept == nil {
			kept = s
		}
		return c.SendString(200, s.Request.Body.Name)
	}})
	for _, name := range []string{"alice", "bob", "carol"} {
		r.Test(gofi.TestOptions{Method: "POST", Path: "/n",
			Headers: map[string]string{"Content-Type": "application/json"}, Body: strings.NewReader(`{"name":"` + name + `"}`)})
	}
	if kept.Request.Body.Name != "alice" {
		t.Fatalf("retained result was reused by a later request: %q", kept.Request.Body.Name)
	}
}

func TestSecurityRetainedValuesSurviveKeepAlive(t *testing.T) {
	s := gofi.NewFasthttpServer()
	type kept struct {
		bound  string
		copied string
		snap   string
	}
	var values []kept
	s.Router().Get("/u/:id", gofi.RouteOptions{Schema: &streamParamSchema{}, Handler: func(c gofi.Context) error {
		b, err := gofi.ValidateAndBind[streamParamSchema](c)
		if err != nil {
			return err
		}
		snap, err := gofi.SnapshotRequest(c, gofi.SnapshotOptions{})
		if err != nil {
			return err
		}
		values = append(values, kept{bound: b.Request.Path.ID, copied: c.Copy().Param("id"), snap: snap.Params.Get("id")})
		return c.SendString(200, "ok")
	}})
	addr := startServer(t, s)

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	br := bufio.NewReader(conn)
	for _, id := range []string{"AAAA", "BBBB"} {
		fmt.Fprintf(conn, "GET /u/%s HTTP/1.1\r\nHost: x\r\n\r\n", id)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if got := values[0]; got.bound != "AAAA" || got.copied != "AAAA" || got.snap != "AAAA" {
		t.Fatalf("values from the first request changed on keep-alive: %+v", got)
	}
}

// F-30: a copied context reports the real peer and is usable as a Go context.
func TestSecurityCopiedContextIsUsable(t *testing.T) {
	s := gofi.NewFasthttpServer()
	result := make(chan string, 1)
	s.Router().Get("/c", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		cc := c.Copy()
		go func() {
			select {
			case <-cc.Request().Context().Done():
			default:
			}
			result <- cc.Request().RemoteAddr
		}()
		return c.SendString(200, "ok")
	}})
	addr := startServer(t, s)
	rawRequest(t, addr, get("/c"))
	select {
	case ip := <-result:
		if ip != "127.0.0.1" {
			t.Fatalf("copied context lost the peer address: %q", ip)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("copied context goroutine did not finish")
	}
}

// F-16: one header model across native and Writer() access.
func TestSecurityHeaderModel(t *testing.T) {
	run := func(t *testing.T, handler gofi.HandlerFunc, mws ...gofi.MiddlewareFunc) *gofi.InjectResponse {
		t.Helper()
		r := gofi.NewRouter()
		r.Use(mws...)
		r.Get("/h", gofi.RouteOptions{Handler: handler})
		resp, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/h"})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	t.Run("view sees native headers and replaces without duplicating", func(t *testing.T) {
		resp := run(t, func(c gofi.Context) error {
			c.Request().Context().Response.Header.Set("X-Frame-Options", "DENY")
			if got := c.Writer().Header().Get("X-Frame-Options"); got != "DENY" {
				return fmt.Errorf("view did not see native header: %q", got)
			}
			c.Writer().Header().Set("X-Frame-Options", "SAMEORIGIN")
			return c.SendString(200, "ok")
		})
		if v := resp.HeaderMap.Values("X-Frame-Options"); len(v) != 1 || v[0] != "SAMEORIGIN" {
			t.Fatalf("want one SAMEORIGIN value, got %v (body %q)", v, resp.BodyString())
		}
	})

	t.Run("delete through the view removes the native header", func(t *testing.T) {
		resp := run(t, func(c gofi.Context) error {
			c.Request().Context().Response.Header.Set("X-Debug", "1")
			c.Writer().Header().Del("X-Debug")
			return c.SendString(200, "ok")
		})
		if resp.HasHeader("X-Debug") {
			t.Fatalf("deleted header still sent: %v", resp.HeaderMap)
		}
	})

	t.Run("unchanged view keys do not overwrite later native writes", func(t *testing.T) {
		resp := run(t, func(c gofi.Context) error {
			c.Request().Context().Response.Header.Set("X-Version", "1")
			_ = c.Writer().Header()
			c.Request().Context().Response.Header.Set("X-Version", "2")
			return c.SendString(200, "ok")
		})
		if v := resp.HeaderMap.Values("X-Version"); len(v) != 1 || v[0] != "2" {
			t.Fatalf("stale view value overwrote native header: %v", v)
		}
	})

	t.Run("multiple cookies are preserved", func(t *testing.T) {
		resp := run(t, func(c gofi.Context) error {
			c.Request().Context().Response.Header.Add("Set-Cookie", "native=1")
			c.Writer().Header().Add("Set-Cookie", "a=1")
			c.Writer().Header().Add("Set-Cookie", "b=2")
			return c.SendString(200, "ok")
		})
		if n := len(resp.Cookies()); n != 3 {
			t.Fatalf("want 3 cookies, got %d: %v", n, resp.HeaderMap.Values("Set-Cookie"))
		}
	})

	t.Run("ETag survives a committed view", func(t *testing.T) {
		resp := run(t, func(c gofi.Context) error {
			c.Writer().WriteHeader(200)
			_, err := c.Writer().Write([]byte("body"))
			return err
		}, middleware.ETag())
		if resp.Header("ETag") == "" {
			t.Fatalf("ETag lost after the handler wrote through Writer(): %v", resp.HeaderMap)
		}
	})
}

// Audit SEC-07: a response header name must be an RFC 9110 token and a value
// must hold no control byte other than tab, whether it is set through
// Writer(), a schema header or a wrapped net/http middleware.
func TestAuditHeaderNamesAndValues(t *testing.T) {
	type schema struct {
		Ok struct {
			Header struct {
				Note string `json:"X-Note"`
			}
		}
	}
	r := gofi.NewRouter()
	set := func(name, value string) gofi.HandlerFunc {
		return func(c gofi.Context) error {
			c.Writer().Header().Set(name, value)
			return c.SendString(200, "ok")
		}
	}
	r.Get("/name-colon", gofi.RouteOptions{Handler: set("X-Foo: bar", "v")})
	r.Get("/name-space", gofi.RouteOptions{Handler: set("X Foo", "v")})
	r.Get("/name-ctl", gofi.RouteOptions{Handler: set("X-\x01", "v")})
	r.Get("/value-ctl", gofi.RouteOptions{Handler: set("X-Foo", "a\x01b")})
	r.Get("/value-del", gofi.RouteOptions{Handler: set("X-Foo", "a\x7fb")})
	r.Get("/value-tab", gofi.RouteOptions{Handler: set("X-Foo", "a\tb")})
	r.Get("/schema", gofi.RouteOptions{Schema: &schema{}, Handler: func(c gofi.Context) error {
		var s schema
		s.Ok.Header.Note = "a\x1bb"
		return c.Send(200, s.Ok)
	}})
	for path, want := range map[string]int{
		"/name-colon": 500, "/name-space": 500, "/name-ctl": 500,
		"/value-ctl": 500, "/value-del": 500, "/value-tab": 200, "/schema": 500,
	} {
		resp, err := r.Test(gofi.TestOptions{Method: "GET", Path: path})
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Errorf("%s: want %d, got %d %v", path, want, resp.StatusCode, resp.HeaderMap)
		}
		if want == 500 && resp.HasHeader("X-Foo") {
			t.Errorf("%s: rejected header was sent: %v", path, resp.HeaderMap)
		}
	}

	wrapped := gofi.NewRouter()
	wrapped.Use(gofi.WrapMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req.Header["X-Bad Name"] = []string{"v"}
			req.Header.Set("X-Ctl", "a\x01b")
			req.Header.Set("X-Good", "ok")
			next.ServeHTTP(w, req)
		})
	}))
	wrapped.Get("/", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, c.HeaderVal("X-Bad Name")+"|"+c.HeaderVal("X-Ctl")+"|"+c.HeaderVal("X-Good"))
	}})
	resp, _ := wrapped.Test(gofi.TestOptions{Method: "GET", Path: "/"})
	if resp.BodyString() != "||ok" {
		t.Errorf("request headers from a wrapped middleware: got %q", resp.BodyString())
	}
}

// Audit API-09: a header Gofi writes while sending replaces one set earlier
// through Writer(), and one set through Writer() after the handler replaces
// what the handler sent, as later writes do in net/http.
func TestAuditHeaderWritesKeepTheirOrder(t *testing.T) {
	type schema struct {
		Ok struct {
			Header struct {
				CacheControl string `json:"Cache-Control"`
			}
		}
	}
	run := func(mw gofi.MiddlewareFunc, h gofi.HandlerFunc) *gofi.InjectResponse {
		r := gofi.NewRouter()
		r.Use(mw)
		r.Get("/", gofi.RouteOptions{Schema: &schema{}, Handler: h})
		resp, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/"})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	send := func(c gofi.Context) error {
		var s schema
		s.Ok.Header.CacheControl = "public, max-age=60"
		return c.Send(200, s.Ok)
	}

	resp := run(func(c gofi.Context) error {
		c.Writer().Header().Set("Cache-Control", "no-store")
		return c.Next()
	}, send)
	if v := resp.HeaderMap.Values("Cache-Control"); len(v) != 1 || v[0] != "public, max-age=60" {
		t.Errorf("default set before the handler: got %v", v)
	}

	resp = run(func(c gofi.Context) error {
		h := c.Writer().Header()
		h.Set("X-Before", "1")
		err := c.Next()
		c.Writer().Header().Set("Cache-Control", "private")
		h.Set("X-After", "1")
		return err
	}, send)
	if v := resp.HeaderMap.Values("Cache-Control"); len(v) != 1 || v[0] != "private" {
		t.Errorf("header set after the handler: got %v", v)
	}
	if resp.Header("X-Before") != "1" || resp.Header("X-After") != "1" {
		t.Errorf("headers set through a kept Header() map: %v", resp.HeaderMap)
	}

	// The default error handler's JSON content type replaces one set before.
	resp = run(func(c gofi.Context) error {
		c.Writer().Header().Set("Content-Type", "text/html")
		return c.Next()
	}, func(c gofi.Context) error { return gofi.NewHTTPError(409, "taken") })
	if resp.Header("Content-Type") != "application/json" {
		t.Errorf("error response content type: got %q", resp.Header("Content-Type"))
	}
}

// Audit API-09: FormValue gives body values precedence over the query, as its
// documentation and net/http's do, for urlencoded and multipart bodies.
func TestAuditFormValuePrefersBody(t *testing.T) {
	r := gofi.NewRouter()
	r.Post("/", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, c.Request().FormValue("role"))
	}})
	resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/", Query: map[string]string{"role": "admin"},
		Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, Body: strings.NewReader("role=user")})
	if resp.BodyString() != "user" {
		t.Errorf("urlencoded: got %q", resp.BodyString())
	}
	body := "--b\r\nContent-Disposition: form-data; name=\"role\"\r\n\r\nuser\r\n--b--\r\n"
	resp, _ = r.Test(gofi.TestOptions{Method: "POST", Path: "/", Query: map[string]string{"role": "admin"},
		Headers: map[string]string{"Content-Type": "multipart/form-data; boundary=b"}, Body: strings.NewReader(body)})
	if resp.BodyString() != "user" {
		t.Errorf("multipart: got %q", resp.BodyString())
	}
}

// Audit SEC-09: the default error handler sends the validation message, not
// the text an application wrapped around it; the messages gofi joins for
// several fields all reach the client.
func TestAuditPublicValidationMessage(t *testing.T) {
	type headers struct {
		Request struct {
			Header struct {
				A string `json:"x-a" validate:"required"`
				B string `json:"x-b" validate:"required"`
			}
		}
	}
	r := gofi.NewRouter()
	r.Post("/wrapped", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
		_, err := gofi.ValidateAndBind[nameSchema](c)
		return fmt.Errorf("tenant 42 at db-primary.internal: %w", err)
	}})
	r.Get("/joined", gofi.RouteOptions{Schema: &headers{}, Handler: func(c gofi.Context) error {
		_, err := gofi.ValidateAndBind[headers](c)
		return err
	}})
	r.Get("/formatted", gofi.RouteOptions{Schema: &headers{}, Handler: func(c gofi.Context) error {
		_, err := gofi.ValidateAndBind[headers](c)
		var a, b error = err, err
		if j, ok := err.(interface{ Unwrap() []error }); ok && len(j.Unwrap()) == 2 {
			a, b = j.Unwrap()[0], j.Unwrap()[1]
		}
		return fmt.Errorf("tenant 42: %w; %w", a, b)
	}})
	resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/wrapped",
		Headers: map[string]string{"Content-Type": "application/json"}, Body: strings.NewReader(`{}`)})
	if resp.StatusCode != 400 || strings.Contains(resp.BodyString(), "tenant 42") || !strings.Contains(resp.BodyString(), "name") {
		t.Errorf("wrapped validation error: got %d %q", resp.StatusCode, resp.BodyString())
	}
	resp, _ = r.Test(gofi.TestOptions{Method: "GET", Path: "/joined"})
	if resp.StatusCode != 400 || !strings.Contains(resp.BodyString(), "x-a") || !strings.Contains(resp.BodyString(), "x-b") {
		t.Errorf("joined validation errors: got %d %q", resp.StatusCode, resp.BodyString())
	}
	resp, _ = r.Test(gofi.TestOptions{Method: "GET", Path: "/formatted"})
	if resp.StatusCode != 400 || strings.Contains(resp.BodyString(), "tenant 42") || !strings.Contains(resp.BodyString(), "x-b") {
		t.Errorf("validation errors formatted together: got %d %q", resp.StatusCode, resp.BodyString())
	}
}

// F-10: public errors are safe, valid JSON with the right content type.
func TestSecurityPublicErrors(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(middleware.Recover(middleware.RecoverConfig{Output: discardLogger()}))
	routes := map[string]gofi.HandlerFunc{
		"/internal":  func(c gofi.Context) error { return errors.New("pq: password=hunter2 failed") },
		"/http5xx":   func(c gofi.Context) error { return gofi.NewHTTPError(503, "redis at 10.0.0.5 down") },
		"/client":    func(c gofi.Context) error { return gofi.NewHTTPError(409, "order already paid") },
		"/control":   func(c gofi.Context) error { return gofi.NewHTTPError(400, "bad \"x\"\x01\x1b[31m\xff") },
		"/badstatus": func(c gofi.Context) error { return gofi.NewHTTPError(200, "not an error code") },
		"/panic":     func(c gofi.Context) error { panic("hunter2") },
	}
	for path, h := range routes {
		r.Get(path, gofi.RouteOptions{Handler: h})
	}
	r.Post("/validate", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
		_, err := gofi.ValidateAndBind[nameSchema](c)
		return err
	}})

	cases := []struct {
		path, method string
		status       int
		message      string
	}{
		{"/internal", "GET", 500, "Internal Server Error"},
		{"/http5xx", "GET", 503, "Service Unavailable"},
		{"/client", "GET", 409, "order already paid"},
		{"/control", "GET", 400, "bad \"x\"\x01\x1b[31m�"},
		{"/badstatus", "GET", 500, "Internal Server Error"},
		{"/panic", "GET", 500, "Internal Server Error"},
		{"/validate", "POST", 400, ""},
	}
	for _, tc := range cases {
		opts := gofi.TestOptions{Method: tc.method, Path: tc.path}
		if tc.method == "POST" {
			opts.Headers = map[string]string{"Content-Type": "application/json"}
			opts.Body = strings.NewReader(`{}`)
		}
		resp, _ := r.Test(opts)
		body := resp.BodyJSON()
		if resp.StatusCode != tc.status || body == nil || resp.Header("Content-Type") != "application/json" {
			t.Errorf("%s: want %d JSON, got %d %q (%q)", tc.path, tc.status, resp.StatusCode, resp.Header("Content-Type"), resp.BodyString())
			continue
		}
		if tc.message != "" && body["message"] != tc.message {
			t.Errorf("%s: message %q, want %q", tc.path, body["message"], tc.message)
		}
		if strings.Contains(resp.BodyString(), "hunter2") || strings.Contains(resp.BodyString(), "10.0.0.5") {
			t.Errorf("%s leaked an internal detail: %q", tc.path, resp.BodyString())
		}
	}
}

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }

// F-03, F-30: deadlines reach cooperative handlers; Timeout keeps headers and
// bounds detached work.
func TestSecurityContextTimeout(t *testing.T) {
	ct, err := middleware.ContextTimeout(20 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	r := gofi.NewRouter()
	r.Use(ct)
	r.Get("/slow", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		if _, ok := c.Context().Deadline(); !ok {
			return errors.New("no deadline on c.Context()")
		}
		select {
		case <-c.Context().Done():
			return c.Context().Err()
		case <-time.After(2 * time.Second):
			return c.SendString(200, "too slow")
		}
	}})
	start := time.Now()
	resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/slow"})
	if resp.StatusCode != http.StatusServiceUnavailable || time.Since(start) > time.Second {
		t.Fatalf("want 503 at the deadline, got %d after %v (%q)", resp.StatusCode, time.Since(start), resp.BodyString())
	}
	if _, err := middleware.ContextTimeout(0); err == nil {
		t.Fatal("zero duration accepted")
	}
}

func TestSecurityTimeoutKeepsHeaders(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(func(c gofi.Context) error {
		c.Request().Context().Response.Header.Set("X-Upstream-Native", "1")
		c.Writer().Header().Set("X-Upstream-View", "1")
		return c.Next()
	})
	r.Use(must(middleware.Timeout(middleware.TimeoutConfig{Timeout: time.Second, MaxInFlight: 16})))
	r.Get("/t", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		c.Writer().Header().Set("X-Downstream-View", "1")
		return c.SendString(200, c.Request().RemoteAddr)
	}})
	resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/t"})
	for _, h := range []string{"X-Upstream-Native", "X-Upstream-View", "X-Downstream-View"} {
		if resp.Header(h) != "1" {
			t.Errorf("%s lost under Timeout: %v", h, resp.HeaderMap)
		}
	}
}

// F-01: body limits configured after construction reach the transport, and
// server options are validated.
func TestSecurityServerBodyLimitTiming(t *testing.T) {
	s := gofi.NewFasthttpServer()
	s.Router().Configure(gofi.Config{BodyLimit: 16})
	s.Router().Post("/p", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	addr := startServer(t, s)
	body := strings.Repeat("a", 4096)
	out := rawRequest(t, addr, fmt.Sprintf("POST /p HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
	if !strings.HasPrefix(out, "HTTP/1.1 413") {
		t.Fatalf("Configure(BodyLimit) after construction ignored: %q", firstLine(out))
	}
}

func TestSecurityServerOptions(t *testing.T) {
	if err := gofi.ValidateServerOptions(gofi.ServerOptions{ReadTimeout: -1}); err == nil {
		t.Fatal("negative ReadTimeout accepted")
	}
	if !panics(func() { gofi.NewFasthttpServer(gofi.ServerOptions{ReadTimeout: -1}) }) {
		t.Fatal("NewFasthttpServer accepted a negative ReadTimeout")
	}
	opts := gofi.DefaultServerOptions()
	opts.MaxRequestBodySize = 32
	s := gofi.NewFasthttpServer(opts)
	// A body limit above the ServerOptions ceiling stops the server starting.
	s.Router().Configure(gofi.Config{BodyLimit: 1 << 20})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := s.ListenOnListener(ln); err == nil || !strings.Contains(err.Error(), "BodyLimit") {
		t.Fatalf("a body limit above the ceiling started the server: %v", err)
	}

	// A lower one still applies.
	opts.MaxRequestBodySize = 64
	s = gofi.NewFasthttpServer(opts)
	s.Router().Configure(gofi.Config{BodyLimit: 32})
	s.Router().Post("/p", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	addr := startServer(t, s)
	body := strings.Repeat("a", 48)
	out := rawRequest(t, addr, fmt.Sprintf("POST /p HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
	if !strings.HasPrefix(out, "HTTP/1.1 413") {
		t.Fatalf("Configure didn't lower the body limit: %q", firstLine(out))
	}
}

func panics(fn func()) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	fn()
	return false
}

// must unwraps a middleware constructor that takes a validated config.
func must(mw gofi.MiddlewareFunc, err error) gofi.MiddlewareFunc {
	if err != nil {
		panic(err)
	}
	return mw
}

func firstLine(s string) string {
	if i := strings.Index(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// F-09, F-19: client identity starts at the socket peer; logs carry the final
// status and bounded fields.
func TestSecurityTrustPolicy(t *testing.T) {
	newServer := func(policy gofi.MiddlewareFunc) string {
		s := gofi.NewFasthttpServer()
		if policy != nil {
			s.Router().Use(policy)
		}
		s.Router().Get("/ip", gofi.RouteOptions{Handler: func(c gofi.Context) error {
			return c.SendString(200, gofi.ClientIP(c)+" "+gofi.Scheme(c))
		}})
		return startServer(t, s)
	}
	ask := func(addr string, headers string) string {
		out := rawRequest(t, addr, "GET /ip HTTP/1.1\r\nHost: x\r\nConnection: close\r\n"+headers+"\r\n")
		return out[strings.Index(out, "\r\n\r\n")+4:]
	}

	untrusted := newServer(nil)
	if got := ask(untrusted, "X-Forwarded-For: 6.6.6.6\r\nX-Forwarded-Proto: https\r\n"); got != "127.0.0.1 http" {
		t.Errorf("forwarding headers trusted without a policy: %q", got)
	}

	policy, err := gofi.TrustPolicy(gofi.TrustOptions{TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"}})
	if err != nil {
		t.Fatal(err)
	}
	trusted := newServer(policy)
	cases := map[string]string{
		"X-Forwarded-For: 203.0.113.7, 10.0.0.2\r\nX-Forwarded-Proto: https\r\n": "203.0.113.7 https",
		"X-Forwarded-For: 6.6.6.6, 203.0.113.7\r\n":                              "203.0.113.7 http",
		"X-Forwarded-For: 203.0.113.7, not-an-ip\r\n":                            "127.0.0.1 http",
		"": "127.0.0.1 http",
	}
	for headers, want := range cases {
		if got := ask(trusted, headers); got != want {
			t.Errorf("headers %q: got %q, want %q", headers, got, want)
		}
	}

	if _, err := gofi.TrustPolicy(gofi.TrustOptions{TrustedProxies: []string{"not-a-cidr"}}); err == nil {
		t.Error("invalid proxy accepted")
	}
}

func TestSecurityLoggerAndRequestID(t *testing.T) {
	var buf strings.Builder
	r := gofi.NewRouter()
	r.Use(middleware.Logger(middleware.LoggerConfig{Format: "${status} ${ip} ${path}\n", Output: log.New(&buf, "", 0)}))
	r.Use(middleware.RequestID())
	r.Get("/fail", gofi.RouteOptions{Handler: func(c gofi.Context) error { return gofi.NewHTTPError(503, "down") }})
	r.Get("/id", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})

	r.Test(gofi.TestOptions{Method: "GET", Path: "/fail", Headers: map[string]string{"X-Forwarded-For": "6.6.6.6"}})
	if line := buf.String(); !strings.HasPrefix(line, "503 ") || strings.Contains(line, "6.6.6.6") {
		t.Errorf("logger reported %q; want the final 503 and no forwarded IP", line)
	}

	resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/id", Headers: map[string]string{"X-Request-Id": "abc<script>"}})
	if id := resp.Header("X-Request-Id"); id == "abc<script>" || len(id) != 32 {
		t.Errorf("unsafe request ID accepted: %q", id)
	}
	resp, _ = r.Test(gofi.TestOptions{Method: "GET", Path: "/id", Headers: map[string]string{"X-Request-Id": "trace-123"}})
	if id := resp.Header("X-Request-Id"); id != "trace-123" {
		t.Errorf("safe request ID replaced: %q", id)
	}
}

// F-11: CORS varies on Origin, distinguishes preflights, validates config.
func TestSecurityCORS(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(must(middleware.CORS(middleware.CORSConfig{AllowOrigins: "https://app.example"})))
	r.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	r.Options("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "options handler") }})

	for _, origin := range []string{"https://app.example", "https://evil.example"} {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/x", Headers: map[string]string{"Origin": origin}})
		if !strings.Contains(resp.Header("Vary"), "Origin") {
			t.Errorf("origin %s: missing Vary: Origin (%v)", origin, resp.HeaderMap)
		}
	}
	resp, _ := r.Test(gofi.TestOptions{Method: "OPTIONS", Path: "/x", Headers: map[string]string{"Origin": "https://app.example"}})
	if resp.BodyString() != "options handler" {
		t.Errorf("ordinary OPTIONS treated as a preflight: %d %q", resp.StatusCode, resp.BodyString())
	}

	if _, err := middleware.CORS(middleware.CORSConfig{AllowOrigins: "*", AllowCredentials: true}); err == nil {
		t.Error("wildcard origin with credentials accepted")
	}
	if _, err := middleware.CORS(middleware.CORSConfig{AllowOrigins: "app.example"}); err == nil {
		t.Error("origin without scheme accepted")
	}
	// Origins are compared exactly, so a pattern would never match.
	for _, pattern := range []string{"https://*.example.com", "https://app.example, https://*"} {
		if _, err := middleware.CORS(middleware.CORSConfig{AllowOrigins: pattern}); err == nil {
			t.Errorf("origin pattern %q accepted", pattern)
		}
	}
	strict, err := middleware.CORS(middleware.CORSConfig{AllowOrigins: "https://app.example", AllowMethods: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	r2 := gofi.NewRouter()
	r2.Use(strict)
	r2.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	resp, _ = r2.Test(gofi.TestOptions{Method: "OPTIONS", Path: "/x", Headers: map[string]string{
		"Origin": "https://app.example", "Access-Control-Request-Method": "DELETE", "Access-Control-Request-Headers": "X-Secret"}})
	if resp.HasHeader("Access-Control-Allow-Methods") || resp.HasHeader("Access-Control-Allow-Headers") {
		t.Errorf("validated CORS allowed an unlisted method or reflected headers: %v", resp.HeaderMap)
	}
}

// F-12: CSRF tokens are bound to a session, expire, and check Origin.
func TestSecuritySessionBoundCSRF(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	if _, err := middleware.CSRF(middleware.CSRFConfig{SigningKey: []byte("short"), SessionID: func(gofi.Context) string { return "" }}); err == nil {
		t.Fatal("short signing key accepted")
	}
	if _, err := middleware.CSRF(middleware.CSRFConfig{SigningKey: key}); err == nil {
		t.Fatal("missing SessionID accepted")
	}
	csrf, err := middleware.CSRF(middleware.CSRFConfig{
		SigningKey: key,
		SessionID:  func(c gofi.Context) string { return c.HeaderVal("X-Session") },
	})
	if err != nil {
		t.Fatal(err)
	}
	r := gofi.NewRouter()
	r.Use(csrf)
	r.Get("/form", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "form") }})
	r.Post("/act", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "done") }})

	tokenFor := func(session string) string {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/form", Headers: map[string]string{"X-Session": session}})
		return resp.CookieValue("csrf_")
	}
	post := func(session, token string, extra map[string]string) int {
		headers := map[string]string{"X-Session": session, "X-CSRF-Token": token}
		for k, v := range extra {
			headers[k] = v
		}
		resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/act", Headers: headers,
			Cookies: []http.Cookie{{Name: "csrf_", Value: token}}})
		return resp.StatusCode
	}

	alice := tokenFor("alice")
	if code := post("alice", alice, nil); code != 200 {
		t.Fatalf("valid token rejected: %d", code)
	}
	if code := post("mallory", alice, nil); code != http.StatusForbidden {
		t.Errorf("token from another session accepted: %d", code)
	}
	if code := post("alice", alice, map[string]string{"Origin": "https://evil.example"}); code != http.StatusForbidden {
		t.Errorf("cross-origin unsafe request accepted: %d", code)
	}
	if code := post("alice", "v1.1.abc.def", nil); code != http.StatusForbidden {
		t.Errorf("forged token accepted: %d", code)
	}
}

// F-13, F-28: Router.Static is confined to its root and streams files.
func TestSecurityRouterStaticConfinementAndStreaming(t *testing.T) {
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "secret.txt"), "outside secret")
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "app.js"), "0123456789")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "escape.txt")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}

	s := gofi.NewFasthttpServer()
	s.Router().Static("/static", dir)
	addr := startServer(t, s)

	if status, body := httpGet(t, addr, "/static/escape.txt"); status == 200 || strings.Contains(body, "outside secret") {
		t.Fatalf("symlink escaped the static root: %d %q", status, body)
	}
	out := rawRequest(t, addr, "HEAD /static/app.js HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 200") || !strings.Contains(out, "Content-Length: 10") {
		t.Fatalf("HEAD not served: %q", out)
	}
	out = rawRequest(t, addr, "GET /static/app.js HTTP/1.1\r\nHost: x\r\nRange: bytes=2-4\r\nConnection: close\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 206") || !strings.HasSuffix(out, "234") {
		t.Fatalf("range request not honoured: %q", out)
	}
}

// F-24, F-31: registration ends when serving starts; handlers cannot write
// shared router state.
func TestSecuritySealingAndSharedState(t *testing.T) {
	r := gofi.NewRouter()
	child := r.Route("/api", nil)
	r.GlobalStore().Set("config", "v1")
	r.Get("/x", gofi.RouteOptions{Meta: "meta", Handler: func(c gofi.Context) error {
		if _, ok := c.GlobalStore().(gofi.GofiStore); ok {
			return errors.New("global store is writable from a handler")
		}
		if v, _ := c.GlobalStore().Get("config"); v != "v1" {
			return fmt.Errorf("global store read failed: %v", v)
		}
		all := r.Meta().All()
		all["/x"]["get"] = "changed"
		if v, _ := r.Meta().Route("/x", "GET"); v != "meta" {
			return fmt.Errorf("route metadata changed through All(): %v", v)
		}
		return c.SendString(200, "ok")
	}})
	_ = r.Handler()

	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/x"}); resp.StatusCode != 200 {
		t.Fatalf("shared state check failed: %q", resp.BodyString())
	}
	mustPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s after Handler() did not panic", name)
			}
		}()
		fn()
	}
	mustPanic("Get", func() { r.Get("/late", gofi.RouteOptions{Handler: func(c gofi.Context) error { return nil }}) })
	mustPanic("child Get", func() { child.Get("/late", gofi.RouteOptions{Handler: func(c gofi.Context) error { return nil }}) })
	mustPanic("Use", func() { r.Use(func(c gofi.Context) error { return c.Next() }) })
}

func TestSecurityInjectDoesNotReplaceLiveRules(t *testing.T) {
	r := gofi.NewRouter()
	r.Post("/n", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
		if _, err := gofi.ValidateAndBind[nameSchema](c); err != nil {
			return err
		}
		return c.SendString(200, "ok")
	}})
	loose := gofi.RouteOptions{Schema: &struct{}{}, Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }}
	if _, err := r.Inject(gofi.InjectOptions{Method: "POST", Path: "/n", Handler: &loose}); err != nil {
		t.Fatal(err)
	}
	resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/n",
		Headers: map[string]string{"Content-Type": "application/json"}, Body: strings.NewReader(`{}`)})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("Inject replaced the live route's validation: %d %q", resp.StatusCode, resp.BodyString())
	}
}

// F-14: global middleware covers trailing-slash redirects.
func TestSecurityRedirectRunsGlobalMiddleware(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(func(c gofi.Context) error {
		c.Writer().Header().Set("X-Global", "1")
		if c.HeaderVal("Authorization") == "" {
			return gofi.NewHTTPError(http.StatusUnauthorized, "login required")
		}
		return c.Next()
	})
	r.Get("/users/", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "users") }})

	resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/users"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("redirect bypassed global middleware: %d %v", resp.StatusCode, resp.HeaderMap)
	}
	resp, _ = r.Test(gofi.TestOptions{Method: "GET", Path: "/users", Headers: map[string]string{"Authorization": "Bearer x"}})
	if resp.StatusCode != http.StatusMovedPermanently || resp.Header("X-Global") != "1" {
		t.Fatalf("authorized redirect: want 301 with global headers, got %d %v", resp.StatusCode, resp.HeaderMap)
	}
}

// F-13: wildcard rules match on segment boundaries, longest prefix first.
func TestSecurityRedirectRulesAreDeterministic(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(middleware.Redirect(middleware.RedirectConfig{Rules: map[string]string{
		"/docs/*":     "/manual/$1",
		"/docs/api/*": "/reference/$1",
	}}))
	r.Get("/docsearch", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "search") }})

	for i := 0; i < 20; i++ {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/docs/api/users"})
		if loc := resp.Header("Location"); loc != "/reference/users" {
			t.Fatalf("overlapping rules resolved to %q", loc)
		}
	}
	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/docsearch"}); resp.BodyString() != "search" {
		t.Fatalf("/docs/* matched /docsearch: %d %v", resp.StatusCode, resp.HeaderMap)
	}
}

// Redirect collapsed every "//" in the target, so "https://" became
// "https:/". Only the join between the target and the capture is collapsed.
func TestRedirectKeepsTheTargetAsWritten(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(middleware.Redirect(middleware.RedirectConfig{Rules: map[string]string{
		"/old/*": "https://new.example.com/$1",
		"/v1/*":  "/v2/$1",
		"/x/*":   "/y$1",
		"/go/*":  "$1",
	}}))
	for path, want := range map[string]string{
		"/old/docs/a":   "https://new.example.com/docs/a",
		"/old":          "https://new.example.com/",
		"/v1/users/1":   "/v2/users/1",
		"/v1":           "/v2/",
		"/x/z":          "/y/z",
		"/go//evil.com": "/evil.com",
	} {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: path})
		if loc := resp.Header("Location"); loc != want {
			t.Errorf("GET %s: Location %q, want %q", path, loc, want)
		}
	}
}

type principalKey struct{}

// F-15: decisions made by standard middleware reach the gofi handler.
func TestSecurityWrapMiddlewarePropagatesContext(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(gofi.WrapMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req.Header.Set("X-User", "alice")
			req.Header.Del("Authorization")
			next.ServeHTTP(w, req.WithContext(stdcontext.WithValue(req.Context(), principalKey{}, "alice")))
		})
	}))
	r.Get("/", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		principal, _ := c.Context().Value(principalKey{}).(string)
		return c.SendString(200, principal+"|"+c.HeaderVal("X-User")+"|"+c.HeaderVal("Authorization")+"|"+c.Request().Proto)
	}})
	resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/", Headers: map[string]string{"Authorization": "Bearer t"}})
	if resp.BodyString() != "alice|alice||HTTP/1.1" {
		t.Fatalf("bridge did not propagate context/headers: %q", resp.BodyString())
	}
}

// IP-15: admission control rejects predictably and bounds its bookkeeping.
func TestSecurityAdmissionControl(t *testing.T) {
	limit, err := middleware.ConcurrencyLimit(1)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	entered := make(chan struct{})
	r := gofi.NewRouter()
	r.Use(limit)
	r.Get("/slow", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		close(entered)
		<-release
		return c.SendString(200, "ok")
	}})
	done := make(chan int)
	go func() {
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/slow"})
		done <- resp.StatusCode
	}()
	<-entered
	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/slow"}); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("second concurrent request admitted: %d", resp.StatusCode)
	}
	close(release)
	if code := <-done; code != 200 {
		t.Errorf("first request failed: %d", code)
	}

	rl, err := middleware.RateLimit(middleware.RateLimitConfig{Requests: 2, Window: time.Minute, MaxKeys: 2,
		Key: func(c gofi.Context) string { return c.HeaderVal("X-Client") }})
	if err != nil {
		t.Fatal(err)
	}
	r2 := gofi.NewRouter()
	r2.Use(rl)
	r2.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	call := func(client string) *gofi.InjectResponse {
		resp, _ := r2.Test(gofi.TestOptions{Method: "GET", Path: "/x", Headers: map[string]string{"X-Client": client}})
		return resp
	}
	call("a")
	call("a")
	if resp := call("a"); resp.StatusCode != http.StatusTooManyRequests || resp.Header("Retry-After") == "" {
		t.Errorf("third request in window: want 429 with Retry-After, got %d %v", resp.StatusCode, resp.HeaderMap)
	}
	call("b")
	if resp := call("c"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("key table grew past MaxKeys: %d", resp.StatusCode)
	}
	if _, err := middleware.RateLimit(middleware.RateLimitConfig{}); err == nil {
		t.Error("zero rate limit accepted")
	}
}

// F-22: documentation UIs load pinned assets with SRI and escape the spec path.
func TestSecurityDocsTemplates(t *testing.T) {
	hostile := `/q/openapi'"></redoc><script>alert(1)</script>`
	templates := map[string]gofi.DocsUiTemplate{
		"swagger":   gofi.SwaggerTemplate(),
		"scalar":    gofi.ScalarTemplate(nil),
		"redoc":     gofi.RedoclyTemplate(),
		"rapidoc":   gofi.RapidDoc(),
		"stoplight": gofi.StopLight(),
	}
	for name, tpl := range templates {
		page := string(tpl.HTML(hostile))
		if strings.Contains(page, "<script>alert(1)") {
			t.Errorf("%s: spec path broke out of its context", name)
		}
		if strings.Contains(page, "/latest/") || !strings.Contains(page, `integrity="sha384-`) {
			t.Errorf("%s: assets are not version-pinned with SRI", name)
		}
	}
}

// IP-06: structural limits and content-type policy.
func TestSecurityRequestStructureLimits(t *testing.T) {
	r := gofi.NewRouter()
	r.Post("/n", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
		if _, err := gofi.ValidateAndBind[nameSchema](c); err != nil {
			return err
		}
		return c.SendString(200, "ok")
	}})
	post := func(contentType, body string, headers map[string]string) int {
		h := map[string]string{"Content-Type": contentType}
		for k, v := range headers {
			h[k] = v
		}
		resp, _ := r.Test(gofi.TestOptions{Method: "POST", Path: "/n", Headers: h, Body: strings.NewReader(body)})
		return resp.StatusCode
	}

	deep := `{"name":"a","x":` + strings.Repeat("[", 70) + strings.Repeat("]", 70) + `}`
	wide := `{"name":"a","x":[` + strings.TrimSuffix(strings.Repeat("1,", 10001), ",") + `]}`
	many := "name=a" + strings.Repeat("&k=v", 1000)
	cases := []struct {
		name, ct, body string
		headers        map[string]string
		want           int
	}{
		{"deep JSON", "application/json", deep, nil, http.StatusBadRequest},
		{"long array", "application/json", wide, nil, http.StatusBadRequest},
		{"many form values", "application/x-www-form-urlencoded", many, nil, http.StatusBadRequest},
		{"unsupported media type", "application/xml", "<a/>", nil, http.StatusUnsupportedMediaType},
		{"compressed body", "application/json", `{"name":"a"}`, map[string]string{"Content-Encoding": "gzip"}, http.StatusUnsupportedMediaType},
		{"within limits", "application/json", `{"name":"a","x":[1,2,3]}`, nil, 200},
	}
	for _, tc := range cases {
		if got := post(tc.ct, tc.body, tc.headers); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

// IP-08, IP-11: router options and request-target policy.
func TestSecurityRouterOptionsAndTargetPolicy(t *testing.T) {
	ok := gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, c.Param("id")) }}
	r := gofi.NewRouter()
	r.Get("/files/:id", ok)
	for _, path := range []string{"/files/a%2Fb", "/files/a%5Cb", "/files/a%00b", "/files/a%252Fb"} {
		if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: path}); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d %q", path, resp.StatusCode, resp.BodyString())
		}
	}
	if resp, _ := r.Test(gofi.TestOptions{Method: "TRACE", Path: "/files/x"}); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("TRACE without a route: want 405, got %d", resp.StatusCode)
	}

	if !panics(func() { gofi.NewRouter(gofi.RouterOptions{Limits: gofi.RequestLimits{MaxJSONDepth: -1}}) }) {
		t.Fatal("negative limit accepted")
	}
	r2 := gofi.NewRouter(gofi.RouterOptions{AllowEncodedSeparators: true, Limits: gofi.RequestLimits{MaxJSONArrayLength: 2}})
	r2.Get("/files/:id", ok)
	r2.Trace("/files/:id", ok)
	r2.Post("/n", gofi.RouteOptions{Schema: &nameSchema{}, Handler: func(c gofi.Context) error {
		_, err := gofi.ValidateAndBind[nameSchema](c)
		return err
	}})
	// Allowed through the policy; the router then matches the decoded path
	// "/files/a/b", which is why the policy rejects it by default.
	if resp, _ := r2.Test(gofi.TestOptions{Method: "GET", Path: "/files/a%2Fb"}); resp.StatusCode == http.StatusBadRequest {
		t.Errorf("AllowEncodedSeparators ignored: %d", resp.StatusCode)
	}
	if resp, _ := r2.Test(gofi.TestOptions{Method: "TRACE", Path: "/files/x"}); resp.StatusCode != 200 {
		t.Errorf("registered TRACE route rejected: %d", resp.StatusCode)
	}
	resp, _ := r2.Test(gofi.TestOptions{Method: "POST", Path: "/n", Headers: map[string]string{"Content-Type": "application/json"},
		Body: strings.NewReader(`{"name":"a","x":[1,2,3]}`)})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("configured array limit ignored: %d", resp.StatusCode)
	}
}

// IP-09: the request context ends with the request; Timeout is validated
// and bounds detached work.
func TestSecurityRequestContextLifetime(t *testing.T) {
	r := gofi.NewRouter()
	got := make(chan stdcontext.Context, 1)
	r.Get("/c", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		if c.Context().Err() != nil {
			return errors.New("request context cancelled during the request")
		}
		got <- c.Context()
		return c.SendString(200, "ok")
	}})
	if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/c"}); resp.StatusCode != 200 {
		t.Fatalf("request failed: %q", resp.BodyString())
	}
	select {
	case <-(<-got).Done():
	case <-time.After(time.Second):
		t.Fatal("request context not cancelled after the request finished")
	}
}

func TestSecurityTimeoutConfig(t *testing.T) {
	if _, err := middleware.Timeout(middleware.TimeoutConfig{Timeout: time.Second}); err == nil {
		t.Fatal("missing MaxInFlight accepted")
	}
	to, err := middleware.Timeout(middleware.TimeoutConfig{Timeout: 20 * time.Millisecond, MaxInFlight: 1})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	r := gofi.NewRouter()
	r.Use(to)
	r.Get("/stuck", gofi.RouteOptions{Handler: func(c gofi.Context) error { <-release; return nil }})
	first, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/stuck"})
	second, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/stuck"})
	if first.StatusCode != http.StatusServiceUnavailable || second.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("want 503 for the timeout and for the full in-flight limit, got %d and %d", first.StatusCode, second.StatusCode)
	}
}

// IP-05: bounded streams.
func TestSecurityStreamOptions(t *testing.T) {
	s := gofi.NewFasthttpServer()
	errs := make(chan error, 2)
	s.Router().Get("/bytes", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return gofi.Stream(c, gofi.StreamOptions{MaxBytes: 10, OnError: func(err error) { errs <- err }},
			func(ctx stdcontext.Context, w *bufio.Writer) error {
				for {
					if _, err := w.WriteString("0123456789"); err != nil {
						return err
					}
					if err := w.Flush(); err != nil {
						return err
					}
				}
			})
	}})
	s.Router().Get("/duration", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return gofi.Stream(c, gofi.StreamOptions{MaxDuration: 50 * time.Millisecond, OnError: func(err error) { errs <- err }},
			func(ctx stdcontext.Context, w *bufio.Writer) error {
				<-ctx.Done()
				return ctx.Err()
			})
	}})
	addr := startServer(t, s)

	if _, body := httpGet(t, addr, "/bytes"); len(body) != 10 {
		t.Errorf("MaxBytes: want 10 bytes, got %d", len(body))
	}
	if err := <-errs; !errors.Is(err, gofi.ErrStreamLimit) {
		t.Errorf("MaxBytes: want ErrStreamLimit, got %v", err)
	}
	start := time.Now()
	httpGet(t, addr, "/duration")
	if err := <-errs; !errors.Is(err, stdcontext.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Errorf("MaxDuration: want deadline exceeded promptly, got %v after %v", err, time.Since(start))
	}
	if err := gofi.Stream(nil, gofi.StreamOptions{MaxBytes: -1}, nil); err == nil {
		t.Error("negative MaxBytes accepted")
	}
}

// IP-07: stampede control and bounded fills.
func TestSecurityCacheCoalescesAndBoundsFills(t *testing.T) {
	if _, err := middleware.Cache(middleware.CacheConfig{MaxWaiters: -1}); err == nil {
		t.Fatal("negative option accepted")
	}
	cache, err := middleware.Cache(middleware.CacheConfig{CoalesceWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	r := gofi.NewRouter()
	r.Use(cache)
	r.Get("/slow", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond)
		return c.SendString(200, "value")
	}})
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/slow"}); resp.BodyString() != "value" {
				t.Errorf("unexpected body %q", resp.BodyString())
			}
		}()
	}
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("10 concurrent misses ran the handler %d times, want 1", n)
	}
}

// IP-10: RFC 7239 Forwarded and validated hosts.
func TestSecurityForwardedAndHosts(t *testing.T) {
	policy, err := gofi.TrustPolicy(gofi.TrustOptions{
		TrustedProxies: []string{"127.0.0.1"},
		UseForwarded:   true,
		AllowedHosts:   []string{"api.example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := gofi.NewFasthttpServer()
	s.Router().Use(policy)
	s.Router().Get("/w", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, gofi.ClientIP(c)+" "+gofi.Scheme(c)+" "+gofi.Host(c))
	}})
	addr := startServer(t, s)
	ask := func(host, headers string) string {
		out := rawRequest(t, addr, "GET /w HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n"+headers+"\r\n")
		return firstLine(out) + " | " + out[strings.Index(out, "\r\n\r\n")+4:]
	}

	cases := []struct{ host, headers, want string }{
		{"internal:8080", `Forwarded: for="[2001:db8::1]:4711";proto=https;host=api.example.com` + "\r\n", "HTTP/1.1 200 OK | 2001:db8::1 https api.example.com"},
		{"api.example.com", "Forwarded: for=6.6.6.6, for=198.51.100.9\r\n", "HTTP/1.1 200 OK | 198.51.100.9 http api.example.com"},
		{"api.example.com", "X-Forwarded-For: 6.6.6.6\r\n", "HTTP/1.1 200 OK | 127.0.0.1 http api.example.com"},
		{"evil.example", "", "HTTP/1.1 421 Misdirected Request"},
		{"api.example.com", "Forwarded: host=\"bad host\"\r\n", "HTTP/1.1 421 Misdirected Request"},
	}
	for _, tc := range cases {
		if got := ask(tc.host, tc.headers); !strings.HasPrefix(got, tc.want) {
			t.Errorf("Host %q, %q: got %q, want prefix %q", tc.host, tc.headers, got, tc.want)
		}
	}
}

// Audit SEC-06: hosts need a valid port (1 to 65535, written without leading
// zeros, after a colon) and no control characters; Forwarded values may quote
// commas and semicolons; and the scheme and host come from the nearest
// trusted element that supplies them, such as the edge proxy's.
func TestAuditTrustPolicyHostsAndForwarded(t *testing.T) {
	policy, err := gofi.TrustPolicy(gofi.TrustOptions{
		TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"},
		UseForwarded:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := gofi.NewFasthttpServer()
	s.Router().Use(policy)
	s.Router().Get("/w", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, gofi.ClientIP(c)+" "+gofi.Scheme(c)+" "+strconv.Quote(gofi.Host(c)))
	}})
	addr := startServer(t, s)
	ask := func(host, headers string) string {
		out := rawRequest(t, addr, "GET /w HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n"+headers+"\r\n")
		if line := firstLine(out); line != "HTTP/1.1 200 OK" {
			return line
		}
		return out[strings.Index(out, "\r\n\r\n")+4:]
	}
	const misdirected = "HTTP/1.1 421 Misdirected Request"
	cases := []struct{ host, headers, want string }{
		{"app.example:8080", "", `127.0.0.1 http "app.example:8080"`},
		{"[::1]:8080", "", `127.0.0.1 http "[::1]:8080"`},
		// fasthttp refuses this Host header itself; a proxy's host= reaches Gofi.
		{"app.example", "Forwarded: for=203.0.113.9;host=\"[::1]80\"\r\n", misdirected},
		{"app.example", "Forwarded: for=203.0.113.9;host=\"[::1]:8080\"\r\n", `203.0.113.9 http "[::1]:8080"`},
		{"app.example:0", "", misdirected},
		{"app.example:080", "", misdirected},
		{"app.example:65536", "", misdirected},
		{"app.example:99999", "", misdirected},
		{"app.example", "Forwarded: for=203.0.113.9;host=\"api.example.com\t\"\r\n", misdirected},
		{"app.example", "Forwarded: for=203.0.113.9;host=\" api.example.com \"\r\n", `203.0.113.9 http "api.example.com"`},
		// Quoted commas and semicolons stay inside their value.
		{"app.example", "Forwarded: for=\"203.0.113.9\";proto=https;ext=\"a,b;host=evil.example\", for=10.0.0.2\r\n", `203.0.113.9 https "app.example"`},
		{"app.example", "Forwarded: for=203.0.113.9;host=\"a\\\"b.example\"\r\n", misdirected},
		// The edge proxy's element supplies them when inner proxies don't.
		{"app.example", "Forwarded: for=203.0.113.9;proto=https;host=api.example.com, for=10.0.0.2\r\n", `203.0.113.9 https "api.example.com"`},
		// The nearest trusted element that supplies them wins.
		{"app.example", "Forwarded: for=203.0.113.9;proto=https;host=api.example.com, for=10.0.0.2;proto=http;host=internal.example\r\n", `203.0.113.9 http "internal.example"`},
		// Elements written by an untrusted hop are not read.
		{"app.example", "Forwarded: for=10.0.0.3;proto=https;host=evil.example, for=203.0.113.9, for=10.0.0.2\r\n", `203.0.113.9 http "app.example"`},
		{"app.example", "X-Forwarded-For: 203.0.113.9\r\nX-Forwarded-Proto: https\r\nX-Forwarded-Host: api.example.com\r\n", `127.0.0.1 http "app.example"`},
	}
	for _, tc := range cases {
		if got := ask(tc.host, tc.headers); got != tc.want {
			t.Errorf("Host %q, %q:\n got %s\nwant %s", tc.host, tc.headers, got, tc.want)
		}
	}
}

type auditStreamKey struct{}

// Audit API-04: a Stream producer runs after the handler returns, so its
// context keeps the request context's values but not its deadline: under
// ContextTimeout, and under Router.Test, it is still live when it runs.
func TestAuditStreamContextOutlivesHandler(t *testing.T) {
	timeout, err := middleware.ContextTimeout(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	s := gofi.NewFasthttpServer()
	s.Router().Use(timeout, func(c gofi.Context) error {
		if err := gofi.SetRequestContext(c, stdcontext.WithValue(c.Context(), auditStreamKey{}, "principal")); err != nil {
			return err
		}
		return c.Next()
	})
	s.Router().Get("/s", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return gofi.Stream(c, gofi.StreamOptions{}, func(ctx stdcontext.Context, w *bufio.Writer) error {
			time.Sleep(20 * time.Millisecond) // the handler and ContextTimeout have returned
			_, err := fmt.Fprintf(w, "err=%v value=%v", ctx.Err(), ctx.Value(auditStreamKey{}))
			return err
		})
	}})
	addr := startServer(t, s)
	out := rawRequest(t, addr, "GET /s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if !strings.Contains(out, "err=<nil> value=principal") {
		t.Errorf("served stream: %q", out)
	}
	resp, err := s.Router().Test(gofi.TestOptions{Method: "GET", Path: "/s"})
	if err != nil || resp.BodyString() != "err=<nil> value=principal" {
		t.Errorf("Test stream: %q, %v", resp.BodyString(), err)
	}
}

// Audit SEC-07, API-05: under Timeout the handler sees the request context's
// values and a deadline that ends when the request times out, and a header
// with an invalid name or value fails the response as it does without Timeout.
func TestAuditTimeoutContextAndRejectedHeaders(t *testing.T) {
	router := func(timeout time.Duration) gofi.Router {
		r := gofi.NewRouter()
		r.Use(func(c gofi.Context) error {
			if err := gofi.SetRequestContext(c, stdcontext.WithValue(c.Context(), auditStreamKey{}, "principal")); err != nil {
				return err
			}
			return c.Next()
		})
		r.Use(must(middleware.Timeout(middleware.TimeoutConfig{Timeout: timeout, MaxInFlight: 4})))
		return r
	}
	r := router(5 * time.Second)
	r.Get("/values", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		_, hasDeadline := c.Context().Deadline()
		return c.SendString(200, fmt.Sprint("value=", c.Context().Value(auditStreamKey{}), " deadline=", hasDeadline))
	}})
	r.Get("/bad-header", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		c.Writer().Header().Set("X-Bad", "a\r\nb")
		return c.SendString(200, "ok")
	}})
	slow := router(50 * time.Millisecond)
	cancelled := make(chan error, 1)
	slow.Get("/slow", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		select {
		case <-c.Context().Done():
			cancelled <- c.Context().Err()
		case <-time.After(5 * time.Second):
			cancelled <- errors.New("never cancelled")
		}
		return nil
	}})

	resp, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/values"})
	if err != nil || resp.BodyString() != "value=principal deadline=true" {
		t.Errorf("values: %q, %v", resp.BodyString(), err)
	}
	resp, err = slow.Test(gofi.TestOptions{Method: "GET", Path: "/slow"})
	if err != nil || resp.StatusCode != 503 {
		t.Errorf("slow: %d, %v", resp.StatusCode, err)
	}
	// The timer and the deadline fall together: the context ends by either.
	if err := <-cancelled; !errors.Is(err, stdcontext.DeadlineExceeded) && !errors.Is(err, stdcontext.Canceled) {
		t.Errorf("handler context after the timeout: %v", err)
	}
	resp, err = r.Test(gofi.TestOptions{Method: "GET", Path: "/bad-header"})
	if err != nil || resp.StatusCode != 500 || resp.BodyString() == "ok" {
		t.Errorf("bad header: %d %q, %v", resp.StatusCode, resp.BodyString(), err)
	}
}

// IP-19: one final event per request, with the final status.
func TestSecurityRequestEvents(t *testing.T) {
	r := gofi.NewRouter()
	var events []gofi.RequestEvent
	if err := gofi.OnRequestComplete(r, func(ev gofi.RequestEvent) { events = append(events, ev) }); err != nil {
		t.Fatal(err)
	}
	r.Get("/users/:id", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	r.Get("/fail", gofi.RouteOptions{Handler: func(c gofi.Context) error { return gofi.NewHTTPError(503, "down") }})
	r.Get("/boom", gofi.RouteOptions{Handler: func(c gofi.Context) error { panic("boom") }})

	r.Test(gofi.TestOptions{Method: "GET", Path: "/users/7"})
	r.Test(gofi.TestOptions{Method: "GET", Path: "/fail"})
	r.Test(gofi.TestOptions{Method: "GET", Path: "/boom"})
	r.Test(gofi.TestOptions{Method: "GET", Path: "/missing"})

	if len(events) != 4 {
		t.Fatalf("want 4 events, got %d: %+v", len(events), events)
	}
	if e := events[0]; e.Status != 200 || e.Pattern != "/users/:id" || e.Path != "/users/7" {
		t.Errorf("matched route event: %+v", e)
	}
	if e := events[1]; e.Status != 503 || e.Err == nil {
		t.Errorf("returned error event: %+v", e)
	}
	if e := events[2]; e.Status != 500 || !e.Panicked {
		t.Errorf("panic event: %+v", e)
	}
	if e := events[3]; e.Status != 404 || e.Pattern != "" {
		t.Errorf("not-found event: %+v", e)
	}

	block := make(chan struct{})
	q, err := gofi.StartEventQueue(1, func(gofi.RequestEvent) { <-block })
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		q.Publish(gofi.RequestEvent{})
	}
	if q.Dropped() == 0 {
		t.Error("full queue did not drop events")
	}
	close(block)
	q.Close()
}

type failingRateStore struct{}

func (failingRateStore) Increment(stdcontext.Context, string, time.Duration) (int, time.Duration, error) {
	return 0, 0, errors.New("store unavailable")
}

// IP-15: tenant quotas and pluggable stores.
func TestSecurityRateLimitTenantsAndStores(t *testing.T) {
	rl, err := middleware.RateLimit(middleware.RateLimitConfig{
		Requests: 1, Window: time.Minute,
		Key: func(c gofi.Context) string { return c.HeaderVal("X-Tenant") },
		RequestsFor: func(c gofi.Context) int {
			if c.HeaderVal("X-Tenant") == "premium" {
				return 3
			}
			return 0
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := gofi.NewRouter()
	r.Use(rl)
	r.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	count := func(tenant string) int {
		ok := 0
		for i := 0; i < 4; i++ {
			resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/x", Headers: map[string]string{"X-Tenant": tenant}})
			if resp.StatusCode == 200 {
				ok++
			}
		}
		return ok
	}
	if free, premium := count("free"), count("premium"); free != 1 || premium != 3 {
		t.Errorf("tenant quotas: free=%d premium=%d, want 1 and 3", free, premium)
	}

	for _, failOpen := range []bool{false, true} {
		rl, _ := middleware.RateLimit(middleware.RateLimitConfig{Requests: 1, Window: time.Minute, Store: failingRateStore{}, FailOpen: failOpen})
		r := gofi.NewRouter()
		r.Use(rl)
		r.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
		resp, _ := r.Test(gofi.TestOptions{Method: "GET", Path: "/x"})
		want := http.StatusServiceUnavailable
		if failOpen {
			want = 200
		}
		if resp.StatusCode != want {
			t.Errorf("store failure with FailOpen=%v: got %d, want %d", failOpen, resp.StatusCode, want)
		}
	}
}

// Inject and Test parse large requests and report malformed ones, instead of
// silently running the chain on an empty GET request.
func TestSecurityInjectReportsUnparsableRequests(t *testing.T) {
	r := gofi.NewRouter()
	handler := &gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, c.Method()+" "+fmt.Sprint(len(c.Request().Header.Get("X-Big"))))
	}}
	big := strings.Repeat("a", 16<<10)
	resp, err := r.Inject(gofi.InjectOptions{Method: "POST", Path: "/", Headers: map[string]string{"X-Big": big}, Handler: handler})
	if err != nil || string(resp.Body) != fmt.Sprintf("POST %d", len(big)) {
		t.Fatalf("large header: %v %q", err, resp.Body)
	}
	if _, err := r.Inject(gofi.InjectOptions{Method: "POST", Path: "/", Headers: map[string]string{"X-A": "1\nbroken"}, Handler: handler}); err == nil {
		t.Fatal("malformed request ran the chain without an error")
	}
	r.Post("/t", *handler)
	if _, err := r.Test(gofi.TestOptions{Method: "POST", Path: "/t", Headers: map[string]string{"X-Big": big}}); err != nil {
		t.Fatalf("Test with a large header: %v", err)
	}
}

func frStart(t *testing.T, listen func(string) error) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	go func() { _ = listen(addr) }()
	for i := 0; i < 100; i++ {
		if c, err := net.DialTimeout("tcp", addr, 50*time.Millisecond); err == nil {
			c.Close()
			return addr
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("server didn't start")
	return ""
}

// frStalled sends half a request and reports whether the server hung up in time.
func frStalled(t *testing.T, addr string, within time.Duration) bool {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write([]byte("GET /p HTTP/1.1\r\nHost: a\r\n"))
	_ = c.SetReadDeadline(time.Now().Add(within))
	_, err = c.Read(make([]byte, 64))
	var ne net.Error
	return !errors.As(err, &ne) || !ne.Timeout()
}

func TestGF16_RouterAndServerAreOne(t *testing.T) {
	opts := gofi.ServerOptions{ReadTimeout: 200 * time.Millisecond, IdleTimeout: 200 * time.Millisecond}
	s := gofi.NewFasthttpServer(opts)
	addr := frStart(t, s.Router().Listen)
	if !frStalled(t, addr, 2*time.Second) {
		t.Fatal("router.Listen dropped the ServerOptions")
	}
	_ = s.Shutdown()

	s2 := gofi.NewFasthttpServer(opts)
	addr = frStart(t, s2.Listen)
	ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 2*time.Second)
	defer cancel()
	if err := s2.Router().ShutdownWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("router.ShutdownWithContext left the server accepting connections")
	}
}

func TestGF15_LimitsThroughConfigure(t *testing.T) {
	start := func(t *testing.T, cfg gofi.Config) (gofi.Router, string) {
		t.Helper()
		r := gofi.NewRouter()
		r.Configure(cfg)
		r.Get("/p", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
		addr := frStart(t, r.Listen)
		t.Cleanup(func() {
			ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 2*time.Second)
			defer cancel()
			_ = r.ShutdownWithContext(ctx)
		})
		return r, addr
	}

	t.Run("ReadTimeout ends a stalled request", func(t *testing.T) {
		_, addr := start(t, gofi.Config{ReadTimeout: 200 * time.Millisecond})
		if !frStalled(t, addr, 2*time.Second) {
			t.Fatal("a stalled client stayed connected")
		}
	})

	// closedWithin reports whether the server hangs up on c in time.
	closedWithin := func(c net.Conn, d time.Duration) bool {
		_ = c.SetReadDeadline(time.Now().Add(d))
		var ne net.Error
		_, err := io.Copy(io.Discard, c)
		return !errors.As(err, &ne) || !ne.Timeout()
	}

	t.Run("ReadTimeout closes a connection that sends nothing", func(t *testing.T) {
		_, addr := start(t, gofi.Config{ReadTimeout: 200 * time.Millisecond})
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if !closedWithin(c, 2*time.Second) {
			t.Fatal("a silent client stayed connected")
		}
	})

	t.Run("IdleTimeout closes a connection between requests", func(t *testing.T) {
		_, addr := start(t, gofi.Config{IdleTimeout: 200 * time.Millisecond})
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Write([]byte("GET /p HTTP/1.1\r\nHost: a\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
		if !closedWithin(c, 2*time.Second) {
			t.Fatal("an idle client stayed connected")
		}
	})

	t.Run("IdleTimeout alone doesn't close a connection that sends nothing", func(t *testing.T) {
		_, addr := start(t, gofi.Config{IdleTimeout: 100 * time.Millisecond})
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if closedWithin(c, 400*time.Millisecond) {
			t.Fatal("fasthttp now applies IdleTimeout before the first request; update the docs")
		}
	})

	t.Run("MaxConnections answers 503 above the limit", func(t *testing.T) {
		_, addr := start(t, gofi.Config{MaxConnections: 1, ReadTimeout: 5 * time.Second})

		// Take the only slot with a stalled request. start's probe connection can
		// still hold it for a moment, and then this client gets the 503, so retry
		// until the server is waiting on this client.
		var held net.Conn
		for deadline := time.Now().Add(3 * time.Second); held == nil; {
			if time.Now().After(deadline) {
				t.Fatal("couldn't take the only connection slot")
			}
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write([]byte("GET /p HTTP/1.1\r\nHost: a\r\n")); err != nil {
				c.Close()
				continue
			}
			_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			var ne net.Error
			if _, err := c.Read(make([]byte, 1)); errors.As(err, &ne) && ne.Timeout() {
				held = c
				continue
			}
			c.Close()
		}
		defer held.Close()

		out := rawRequest(t, addr, "GET /p HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		if !strings.HasPrefix(out, "HTTP/1.1 503") {
			t.Fatalf("want a 503, got %q", firstLine(out))
		}
	})

	t.Run("Shutdown returns with a stalled client", func(t *testing.T) {
		for name, shutdown := range map[string]func(gofi.Router) error{
			"Shutdown": func(r gofi.Router) error { return r.Shutdown() },
			"ShutdownWithContext": func(r gofi.Router) error {
				ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 3*time.Second)
				defer cancel()
				return r.ShutdownWithContext(ctx)
			},
		} {
			r, addr := start(t, gofi.Config{ReadTimeout: 200 * time.Millisecond, IdleTimeout: 200 * time.Millisecond})
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, _ = c.Write([]byte("GET /p HTTP/1.1\r\nHost: a\r\n"))
			time.Sleep(50 * time.Millisecond)
			done := make(chan error, 1)
			go func() { done <- shutdown(r) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("%s waited on a stalled client", name)
			}
		}
	})

	t.Run("no limits leaves a stalled client connected", func(t *testing.T) {
		_, addr := start(t, gofi.Config{})
		if frStalled(t, addr, 300*time.Millisecond) {
			t.Fatal("zero values set a limit")
		}
	})

	t.Run("a Config limit overrides ServerOptions", func(t *testing.T) {
		s := gofi.NewFasthttpServer(gofi.ServerOptions{ReadTimeout: time.Hour})
		s.Router().Configure(gofi.Config{ReadTimeout: 200 * time.Millisecond})
		addr := startServer(t, s)
		if !frStalled(t, addr, 2*time.Second) {
			t.Fatal("the ServerOptions timeout won")
		}
	})

	t.Run("negative values panic", func(t *testing.T) {
		for _, cfg := range []gofi.Config{
			{BodyLimit: -1}, {ReadTimeout: -1}, {WriteTimeout: -1}, {IdleTimeout: -1}, {MaxConnections: -1}, {MaxConnsPerIP: -1},
		} {
			func() {
				defer func() {
					if recover() == nil {
						t.Fatalf("%+v didn't panic", cfg)
					}
				}()
				gofi.NewRouter().Configure(cfg)
			}()
		}
	})
}

type frCtxKey struct{}

func TestGF23_ErrorHandlerKeepsContextValues(t *testing.T) {
	r := gofi.NewRouter()
	ct, err := middleware.ContextTimeout(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var seen any
	var hasDeadline bool
	var ctxErr error
	r.UseErrorHandler(func(err error, c gofi.Context) {
		seen = c.Context().Value(frCtxKey{})
		_, hasDeadline = c.Context().Deadline()
		ctxErr = c.Context().Err()
		_ = c.SendString(500, "x")
	})
	r.Use(ct)
	r.Use(func(c gofi.Context) error {
		if err := gofi.SetRequestContext(c, stdcontext.WithValue(c.Context(), frCtxKey{}, "tenant-1")); err != nil {
			return err
		}
		return c.Next()
	})
	r.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return errors.New("boom") }})
	if _, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	if seen != "tenant-1" || hasDeadline || ctxErr != nil {
		t.Fatalf("value %v, deadline %v, err %v", seen, hasDeadline, ctxErr)
	}
}

// The context is only unwound one level: an outer deadline still applies.
func TestGF23_OuterDeadlineSurvivesUnwinding(t *testing.T) {
	outer, err := middleware.ContextTimeout(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	inner, err := middleware.ContextTimeout(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var after time.Time
	var ctxErr error
	var seen any
	r := gofi.NewRouter()
	r.Use(outer)
	r.Use(func(c gofi.Context) error {
		err := c.Next()
		after, _ = c.Context().Deadline()
		ctxErr = c.Context().Err()
		seen = c.Context().Value(frCtxKey{})
		return err
	})
	r.Use(inner)
	r.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		if err := gofi.SetRequestContext(c, stdcontext.WithValue(c.Context(), frCtxKey{}, "tenant-1")); err != nil {
			return err
		}
		return c.SendString(200, "ok")
	}})
	if _, err := r.Test(gofi.TestOptions{Method: "GET", Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	if time.Until(after) < 30*time.Minute {
		t.Fatalf("the outer deadline was lost: %v", after)
	}
	if ctxErr != nil || seen != "tenant-1" {
		t.Fatalf("err %v, value %v", ctxErr, seen)
	}
}
