package middleware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/michaelolof/gofi"
	"github.com/valyala/fasthttp"
)

// FuzzEscapeRedirectCapture checks that a decoded path capture can never put
// control bytes, a backslash, '?' or '#' into a Location header, nor turn a
// rule's target into a protocol-relative "//host".
func FuzzEscapeRedirectCapture(f *testing.F) {
	f.Add("/a\r\nSet-Cookie: x=1")
	f.Add("/\\evil.com")
	f.Add("//evil.com")
	f.Fuzz(func(t *testing.T, capture string) {
		got := escapeRedirectCapture(capture)
		if strings.ContainsAny(got, "\r\n\x00\\?#") {
			t.Fatalf("escapeRedirectCapture(%q) = %q", capture, got)
		}
		for _, target := range []string{"$1", "/$1", "/new/$1", "https://host/$1"} {
			loc := substituteCapture(target, got)
			if strings.HasPrefix(loc, "//") || strings.Contains(strings.TrimPrefix(loc, "https://"), "//") {
				t.Fatalf("target %q with capture %q gives %q", target, capture, loc)
			}
		}
	})
}

// FuzzCSRFToken checks that no forged token passes the CSRF check, whatever
// its shape, and that parsing it never panics.
func FuzzCSRFToken(f *testing.F) {
	f.Add("v1.9999999999.AAAA.AAAA")
	f.Add("v1.-1..")
	f.Add("v1.1e9.\x00.\xff")
	f.Add(strings.Repeat("v1.", 1000))
	csrf, err := CSRF(CSRFConfig{
		SigningKey: []byte("0123456789abcdef0123456789abcdef"),
		SessionID:  func(c gofi.Context) string { return "alice" },
	})
	if err != nil {
		f.Fatal(err)
	}
	r := gofi.NewRouter()
	r.Use(csrf)
	handler := &gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }}
	f.Fuzz(func(t *testing.T, token string) {
		resp, err := r.Inject(gofi.InjectOptions{
			Method:  "POST",
			Path:    "/",
			Headers: map[string]string{"X-CSRF-Token": token, "Cookie": "csrf_=" + token},
			Handler: handler,
		})
		if err != nil && strings.Contains(err.Error(), "panic") {
			t.Fatalf("token %q panicked: %v", token, err)
		}
		if resp == nil {
			return // fasthttp refused to parse the request at all
		}
		if resp.StatusCode < 400 {
			t.Fatalf("forged token %q accepted with %d", token, resp.StatusCode)
		}
	})
}

// The tests below cover middleware behaviour that needs no fuzzing. They
// live here because this is the package's only test file.

func mustMiddleware(mw gofi.MiddlewareFunc, err error) gofi.MiddlewareFunc {
	if err != nil {
		panic(err)
	}
	return mw
}

func mustTest(t *testing.T, r gofi.Router, opts gofi.TestOptions) *gofi.InjectResponse {
	t.Helper()
	resp, err := r.Test(opts)
	if err != nil {
		t.Fatalf("%s %s: %v", opts.Method, opts.Path, err)
	}
	return resp
}

// wireHeaders records the response header block as fasthttp would write it,
// before the router flushes the Writer() view. It shows whether a header such
// as Content-Type was set explicitly.
func wireHeaders(out *string) gofi.MiddlewareFunc {
	return func(c gofi.Context) error {
		err := c.Next()
		*out = c.Request().Context().Response.Header.String()
		return err
	}
}

// SEC-05: every Cache-Control value decides whether a response is stored,
// whether set natively or through Writer().
func TestCacheReadsEveryCacheControlValue(t *testing.T) {
	cases := map[string]func(c gofi.Context){
		"two native values": func(c gofi.Context) {
			c.Request().Context().Response.Header.Add("Cache-Control", "public")
			c.Request().Context().Response.Header.Add("Cache-Control", "no-store")
		},
		"native and Writer": func(c gofi.Context) {
			c.Request().Context().Response.Header.Set("Cache-Control", "public")
			c.Writer().Header().Add("Cache-Control", "private")
		},
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			calls := 0
			r := gofi.NewRouter()
			r.Use(mustMiddleware(Cache(CacheConfig{})))
			r.Get("/c", gofi.RouteOptions{Handler: func(c gofi.Context) error {
				calls++
				set(c)
				return c.SendString(200, "v")
			}})
			mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/c"})
			mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/c"})
			if calls != 2 {
				t.Fatalf("a no-store/private response was cached: handler ran %d times", calls)
			}
		})
	}
}

// SEC-05: Vary tokens set through Writer() (as CORS does) and natively (as a
// handler or Compress does) both partition the cache.
func TestCacheVaryJoinsWriterAndNativeValues(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(mustMiddleware(Cache(CacheConfig{})))
	r.Use(func(c gofi.Context) error {
		c.Writer().Header().Add("Vary", "Origin")
		return c.Next()
	})
	r.Get("/v", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		c.Request().Context().Response.Header.Add("Vary", "Accept-Encoding")
		return c.SendString(200, "origin="+c.HeaderVal("Origin"))
	}})
	get := func(origin string) string {
		return mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/v", Headers: map[string]string{
			"Origin": origin, "Accept-Encoding": "gzip",
		}}).BodyString()
	}
	if got := get("https://a.example"); got != "origin=https://a.example" {
		t.Fatalf("first response: %q", got)
	}
	if got := get("https://b.example"); got != "origin=https://b.example" {
		t.Fatalf("response for one origin replayed to another: %q", got)
	}
}

// SEC-05: the default key uses the scheme and host resolved by TrustPolicy.
func TestCacheKeyUsesResolvedSchemeAndHost(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(mustMiddleware(gofi.TrustPolicy(gofi.TrustOptions{TrustedProxies: []string{"0.0.0.0/0"}})))
	r.Use(mustMiddleware(Cache(CacheConfig{})))
	r.Get("/k", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, gofi.Scheme(c)+"://"+gofi.Host(c))
	}})
	get := func(headers map[string]string) string {
		return mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/k", Headers: headers}).BodyString()
	}
	if got := get(map[string]string{"X-Forwarded-Proto": "https"}); got != "https://localhost" {
		t.Fatalf("https request: %q", got)
	}
	if got := get(nil); got != "http://localhost" {
		t.Fatalf("http request got the https entry: %q", got)
	}
	if got := get(map[string]string{"X-Forwarded-Host": "other.example"}); got != "http://other.example" {
		t.Fatalf("forwarded host got another host's entry: %q", got)
	}
}

// SEC-05: a request waiting on another request's fill stops when its own
// context ends.
func TestCacheCoalescedWaitEndsWithContext(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	r := gofi.NewRouter()
	r.Use(mustMiddleware(ContextTimeout(50 * time.Millisecond)))
	r.Use(mustMiddleware(Cache(CacheConfig{CoalesceWait: 5 * time.Second})))
	r.Get("/slow", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-release
		}
		return c.SendString(200, "ok")
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Test(gofi.TestOptions{Method: "GET", Path: "/slow"})
	}()
	<-entered
	start := time.Now()
	resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/slow"})
	elapsed := time.Since(start)
	close(release)
	<-done
	if elapsed > 2*time.Second {
		t.Fatalf("waiter ignored its context deadline and waited %v", elapsed)
	}
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("waiter past its deadline: status %d", resp.StatusCode)
	}
}

// API-08: Compress does not compress a body the error handler replaces.
func TestCompressLeavesErrorsToTheErrorHandler(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(Compress())
	r.Get("/e", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		_ = c.SendString(200, strings.Repeat("partial ", 512))
		return gofi.NewHTTPError(http.StatusTeapot, "teapot")
	}})
	resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/e", Headers: map[string]string{"Accept-Encoding": "gzip"}})
	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if enc := resp.Header("Content-Encoding"); enc != "" {
		t.Fatalf("error response labelled Content-Encoding %q: %q", enc, resp.Body)
	}
	if !strings.Contains(resp.BodyString(), "teapot") {
		t.Fatalf("error body: %q", resp.Body)
	}
}

// API-08: ETag does not turn a handler error into 304.
func TestETagReturnsHandlerErrors(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(ETag())
	r.Get("/e", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		_ = c.SendString(200, "hello")
		return gofi.NewHTTPError(http.StatusTeapot, "teapot")
	}})
	resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/e", Headers: map[string]string{"If-None-Match": "*"}})
	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("handler error swallowed: status %d", resp.StatusCode)
	}
}

// API-08: If-None-Match uses the weak comparison of RFC 9110.
func TestETagIfNoneMatchWeakComparison(t *testing.T) {
	body := "hello"
	opaque := fmt.Sprintf("\"%x-%x\"", len(body), crc32.ChecksumIEEE([]byte(body)))
	newRouter := func(weak bool) gofi.Router {
		r := gofi.NewRouter()
		r.Use(ETag(ETagConfig{Weak: weak}))
		r.Get("/t", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, body) }})
		return r
	}
	cases := []struct {
		name    string
		weak    bool
		headers map[string]string
		want    int
	}{
		{"strong tag sent for a weak ETag", true, map[string]string{"If-None-Match": opaque}, 304},
		{"weak tag sent for a strong ETag", false, map[string]string{"If-None-Match": "W/" + opaque}, 304},
		{"match later in a list", false, map[string]string{"If-None-Match": `"other", ` + opaque}, 304},
		{"match in a second header line", false, map[string]string{"If-None-Match": `"other"`, "if-none-match": opaque}, 304},
		{"tag that only contains the ETag", false, map[string]string{"If-None-Match": `"x` + opaque[1:]}, 200},
		{"no match", false, map[string]string{"If-None-Match": `"other"`}, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := mustTest(t, newRouter(tc.weak), gofi.TestOptions{Method: "GET", Path: "/t", Headers: tc.headers})
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestETagListMatching(t *testing.T) {
	etag := `"5-abc"`
	cases := map[string]bool{
		`"5-abc"`:          true,
		`W/"5-abc"`:        true,
		` * `:              true,
		"\t*":              true,
		`"a,b", "5-abc"`:   true,
		`"a", W/"5-abc" `:  true,
		`"5-abcd"`:         false,
		`"x5-abc"`:         false,
		`5-abc`:            false,
		`"5-abc`:           false,
		`W/`:               false,
		`"a", *`:           false,
		``:                 false,
		`"a"junk, "5-abc"`: false,
	}
	for header, want := range cases {
		if got := ifNoneMatchMatches([][]byte{[]byte(header)}, etag); got != want {
			t.Errorf("If-None-Match %q against %s: got %v, want %v", header, etag, got, want)
		}
		if got := ifNoneMatchMatches([][]byte{[]byte(header)}, "W/"+etag); got != want {
			t.Errorf("If-None-Match %q against W/%s: got %v, want %v", header, etag, got, want)
		}
	}
}

// SEC-08: a full in-memory store sweeps expired keys at most once per
// min(window/4, 1s), so new keys cannot force a full scan on every request.
func TestRateLimitFullStoreSweepsOnCooldown(t *testing.T) {
	now := time.Unix(1000, 0)
	m := &memoryRateStore{windows: map[string]*rateWindow{}, maxKeys: 2, now: func() time.Time { return now }}
	window := 40 * time.Millisecond
	inc := func(key string) error {
		_, _, err := m.Increment(context.Background(), key, window)
		return err
	}
	if inc("a") != nil || inc("b") != nil {
		t.Fatal("store rejected keys below MaxKeys")
	}
	now = now.Add(39 * time.Millisecond)
	if err := inc("c"); !errors.Is(err, ErrRateStoreFull) {
		t.Fatalf("full store with live keys: %v", err)
	}
	now = now.Add(2 * time.Millisecond) // a and b have expired; the last sweep was 2ms ago
	if err := inc("d"); !errors.Is(err, ErrRateStoreFull) {
		t.Fatalf("store swept again within the cooldown: %v", err)
	}
	now = now.Add(9 * time.Millisecond) // 11ms since the last sweep, past window/4
	if err := inc("e"); err != nil {
		t.Fatalf("store did not sweep expired keys after the cooldown: %v", err)
	}
}

type fixedRateStore struct{ resetIn time.Duration }

func (s fixedRateStore) Increment(context.Context, string, time.Duration) (int, time.Duration, error) {
	return 10, s.resetIn, nil
}

// SEC-08: Retry-After is at least one second whatever the store reports.
func TestRateLimitRetryAfterIsPositive(t *testing.T) {
	for _, resetIn := range []time.Duration{0, -3 * time.Second, 10 * time.Millisecond} {
		r := gofi.NewRouter()
		r.Use(mustMiddleware(RateLimit(RateLimitConfig{Requests: 1, Window: time.Minute, Store: fixedRateStore{resetIn: resetIn}})))
		r.Get("/r", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
		resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/r"})
		if resp.StatusCode != http.StatusTooManyRequests || resp.Header("Retry-After") != "1" {
			t.Errorf("resetIn %v: status %d, Retry-After %q", resetIn, resp.StatusCode, resp.Header("Retry-After"))
		}
	}
}

func newCSRFRouter(t *testing.T, keyLookup string) (gofi.Router, string) {
	t.Helper()
	csrf, err := CSRF(CSRFConfig{
		SigningKey: []byte(strings.Repeat("k", 32)),
		SessionID:  func(c gofi.Context) string { return "alice" },
		KeyLookup:  keyLookup,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := gofi.NewRouter()
	r.Use(csrf)
	r.Get("/form", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "form") }})
	r.Post("/act", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "done") }})
	token := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/form"}).CookieValue("csrf_")
	if token == "" {
		t.Fatal("no CSRF cookie issued")
	}
	return r, token
}

// API-10: the form: lookup reads multipart bodies too.
func TestCSRFFormLookupReadsMultipart(t *testing.T) {
	r, token := newCSRFRouter(t, "form:_csrf")
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("_csrf", token)
	_ = mw.WriteField("name", "x")
	_ = mw.Close()
	resp := mustTest(t, r, gofi.TestOptions{Method: "POST", Path: "/act", Body: &body,
		Headers: map[string]string{"Content-Type": mw.FormDataContentType()},
		Cookies: []http.Cookie{{Name: "csrf_", Value: token}}})
	if resp.StatusCode != 200 {
		t.Fatalf("multipart form token rejected: %d", resp.StatusCode)
	}
	form := strings.NewReader("_csrf=" + token)
	resp = mustTest(t, r, gofi.TestOptions{Method: "POST", Path: "/act", Body: form,
		Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		Cookies: []http.Cookie{{Name: "csrf_", Value: token}}})
	if resp.StatusCode != 200 {
		t.Fatalf("urlencoded form token rejected: %d", resp.StatusCode)
	}
}

// API-10: the request's own origin matches whatever its case or default port.
func TestCSRFOriginComparisonIsNormalized(t *testing.T) {
	r, token := newCSRFRouter(t, "")
	post := func(origin string) int {
		return mustTest(t, r, gofi.TestOptions{Method: "POST", Path: "/act",
			Headers: map[string]string{"X-CSRF-Token": token, "Origin": origin},
			Cookies: []http.Cookie{{Name: "csrf_", Value: token}}}).StatusCode
	}
	for _, origin := range []string{"http://localhost", "http://localhost:80", "HTTP://LocalHost", "http://LOCALHOST:80"} {
		if code := post(origin); code != 200 {
			t.Errorf("own origin %q rejected: %d", origin, code)
		}
	}
	for _, origin := range []string{"https://localhost", "http://localhost:8080", "http://localhost.evil", "null"} {
		if code := post(origin); code != http.StatusForbidden {
			t.Errorf("foreign origin %q accepted: %d", origin, code)
		}
	}
}

// API-10: a cookie name that net/http cannot write is rejected up front.
func TestCSRFRejectsInvalidCookieName(t *testing.T) {
	for _, name := range []string{"a=b", "a b", "a;b", "a\"b", "a(b"} {
		_, err := CSRF(CSRFConfig{
			SigningKey: []byte(strings.Repeat("k", 32)),
			SessionID:  func(c gofi.Context) string { return "" },
			CookieName: name,
		})
		if err == nil {
			t.Errorf("CookieName %q accepted", name)
		}
	}
}

// API-09: the response-time header survives a handler that commits the
// Writer() headers.
func TestResponseTimeAfterWriterCommit(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(ResponseTime())
	r.Get("/w", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		c.Writer().Header().Set("Content-Type", "text/plain")
		c.Writer().WriteHeader(200)
		_, err := c.Writer().Write([]byte("x"))
		return err
	}})
	resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/w"})
	if !strings.HasSuffix(resp.Header("X-Response-Time"), "ms") {
		t.Fatalf("X-Response-Time dropped: %v", resp.HeaderMap)
	}
}

// API-10: allowed origins with userinfo are rejected, and preflights carry no
// Content-Type.
func TestCORSOriginsAndPreflight(t *testing.T) {
	if _, err := CORS(CORSConfig{AllowOrigins: "https://user@app.example"}); err == nil {
		t.Error("origin with userinfo accepted")
	}
	if _, err := CORS(CORSConfig{AllowOrigins: "https://user:pw@app.example"}); err == nil {
		t.Error("origin with user and password accepted")
	}
	var wire string
	r := gofi.NewRouter()
	r.Use(wireHeaders(&wire))
	r.Use(mustMiddleware(CORS(CORSConfig{AllowOrigins: "https://app.example"})))
	r.Options("/p", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "not reached") }})
	resp := mustTest(t, r, gofi.TestOptions{Method: "OPTIONS", Path: "/p", Headers: map[string]string{
		"Origin": "https://app.example", "Access-Control-Request-Method": "GET",
	}})
	if resp.StatusCode != 204 {
		t.Fatalf("preflight status %d", resp.StatusCode)
	}
	if strings.Contains(strings.ToLower(wire), "content-type") {
		t.Fatalf("preflight has a Content-Type:\n%s", wire)
	}
}

// API-10: rewritten paths never keep a run of slashes.
func TestRewriteCollapsesSlashRuns(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(Rewrite(RewriteConfig{Rules: map[string]string{"/a/*": "/b///$1"}}))
	r.Get("/a/*rest", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		return c.SendString(200, c.Path()+" "+string(c.Request().Context().Request.URI().PathOriginal()))
	}})
	resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/a/x"})
	if strings.Contains(resp.BodyString(), "//") {
		t.Fatalf("rewritten path keeps a slash run: %q", resp.Body)
	}
}

// API-10: Skip without a Handler fails when it is built, not per request.
func TestSkipRequiresHandler(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Skip accepted a nil Handler")
		}
	}()
	Skip(SkipConfig{SkipFilter: func(gofi.Context) bool { return false }})
}

// SEC-12: a request Static does not serve reaches the next handler with the
// response headers it had before Static ran: no file-server Content-Type, and
// headers and cookies from earlier middleware intact.
func TestStaticFallThroughRestoresResponseHeaders(t *testing.T) {
	var wire string
	dir := t.TempDir()
	if err := os.Mkdir(dir+"/sub", 0o755); err != nil {
		t.Fatal(err)
	}
	r := gofi.NewRouter()
	r.Use(wireHeaders(&wire))
	r.Use(func(c gofi.Context) error {
		h := &c.Request().Context().Response.Header
		h.Set("X-Up", "1")
		h.SetCookie(cookieFor("up", "1"))
		return c.Next()
	})
	r.Use(Static(StaticConfig{Root: dir}))
	empty := func(c gofi.Context) error { return c.SendBytes(204, nil) }
	r.Get("/missing", gofi.RouteOptions{Handler: empty})
	r.Get("/sub", gofi.RouteOptions{Handler: empty})
	for _, path := range []string{"/missing", "/sub"} {
		resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: path})
		if resp.StatusCode != 204 {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		lower := strings.ToLower(wire)
		if strings.Contains(lower, "content-type") || strings.Contains(lower, "location") {
			t.Fatalf("%s: fall-through response kept file-server headers:\n%s", path, wire)
		}
		if resp.Header("X-Up") != "1" || resp.CookieValue("up") != "1" {
			t.Fatalf("%s: headers set before Static were lost: %v", path, resp.HeaderMap)
		}
	}
}

func cookieFor(name, value string) *fasthttp.Cookie {
	c := fasthttp.AcquireCookie()
	c.SetKey(name)
	c.SetValue(value)
	return c
}

// SEC-12: the favicon is sent as bytes with an image Content-Type set on the
// response itself, so middleware that reads the response after the chain
// (here Cache, which replays the stored Content-Type) sees it too.
func TestFaviconContentType(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(mustMiddleware(Cache(CacheConfig{})))
	r.Use(Favicon())
	r.Get("/x", gofi.RouteOptions{Handler: func(c gofi.Context) error { return nil }})
	for _, attempt := range []string{"miss", "hit"} {
		resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/favicon.ico"})
		if resp.StatusCode != 200 || resp.Header("Content-Type") != "image/x-icon" || !bytes.Equal(resp.Body, defaultFavicon) {
			t.Fatalf("%s: status %d, Content-Type %q, %d bytes", attempt, resp.StatusCode, resp.Header("Content-Type"), len(resp.Body))
		}
	}
}

// SEC-12: HSTS is sent only over https, and "-" leaves out a default header.
func TestHelmetHSTSAndOptOut(t *testing.T) {
	r := gofi.NewRouter()
	r.Use(mustMiddleware(gofi.TrustPolicy(gofi.TrustOptions{TrustedProxies: []string{"0.0.0.0/0"}})))
	r.Use(Helmet(HelmetConfig{HSTSMaxAge: 3600, CrossOriginEmbedderPolicy: "-"}))
	r.Get("/h", gofi.RouteOptions{Handler: func(c gofi.Context) error { return c.SendString(200, "ok") }})
	plain := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/h"})
	if plain.HasHeader("Strict-Transport-Security") {
		t.Errorf("HSTS sent over http: %q", plain.Header("Strict-Transport-Security"))
	}
	if plain.HasHeader("Cross-Origin-Embedder-Policy") {
		t.Errorf(`"-" did not leave out COEP: %q`, plain.Header("Cross-Origin-Embedder-Policy"))
	}
	if plain.Header("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("other defaults lost: %v", plain.HeaderMap)
	}
	secure := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/h", Headers: map[string]string{"X-Forwarded-Proto": "https"}})
	if secure.Header("Strict-Transport-Security") != "max-age=3600; includeSubDomains" {
		t.Errorf("HSTS over https: %q", secure.Header("Strict-Transport-Security"))
	}
}

// SEC-12: the logged panic value is bounded and cannot forge log lines.
func TestRecoverLogsBoundedPanicValue(t *testing.T) {
	var buf bytes.Buffer
	r := gofi.NewRouter()
	r.Use(Recover(RecoverConfig{Output: log.New(&buf, "", 0)}))
	r.Get("/p", gofi.RouteOptions{Handler: func(c gofi.Context) error {
		panic("boom\nFAKE log entry\x1b[31m" + strings.Repeat("a", 4096))
	}})
	resp := mustTest(t, r, gofi.TestOptions{Method: "GET", Path: "/p"})
	if resp.StatusCode != 500 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	logged := strings.TrimSuffix(buf.String(), "\n")
	if strings.ContainsAny(logged, "\n\x1b") {
		t.Fatalf("panic value logged with control characters: %q", logged)
	}
	if len(logged) > 1200 {
		t.Fatalf("panic value logged untruncated: %d bytes", len(logged))
	}
	if !strings.Contains(logged, `boom\nFAKE log entry`) {
		t.Fatalf("panic value not recognisable: %q", logged[:60])
	}
}
