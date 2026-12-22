package middleware

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"strings"

	"github.com/michaelolof/gofi"
)

// ETagConfig defines the config for the ETag middleware.
type ETagConfig struct {
	// Weak indicates that a weak validator should be used.
	// Weak ETags are easy to generate but are far less useful for comparisons.
	// Strong validators are ideal for comparisons but very difficult to generate.
	// Optional. Default: false
	Weak bool
}

// ETagConfigDefault is the default config
var ETagConfigDefault = ETagConfig{
	Weak: false,
}

// ETag creates a new middleware handler. It tags buffered 200 responses to
// GET and HEAD requests and answers 304 when an If-None-Match header matches
// the tag, using the weak comparison of RFC 9110 section 13.1.2: W/ prefixes
// are ignored on both sides, every If-None-Match header and every tag in its
// list is checked, and "*" matches any tagged response. When the chain returns
// an error, the response is left alone for the router's error handler.
func ETag(config ...ETagConfig) gofi.MiddlewareFunc {
	// Set default config
	cfg := ETagConfigDefault

	if len(config) > 0 {
		cfg = config[0]
	}

	return func(c gofi.Context) error {
		// Only check GET and HEAD methods
		method := c.Method()
		if method != "GET" && method != "HEAD" {
			return c.Next()
		}

		// Proceed to handler. An error has not been rendered yet: the router's
		// error handler replaces the response, so neither tag it nor turn it
		// into a 304.
		if err := c.Next(); err != nil {
			return err
		}

		// Get response body and compute ETag
		fctx := c.Request().Context()
		statusCode := fctx.Response.StatusCode()

		// Mostly check 200 OK since we don't need to tag errors typically.
		// Streamed bodies cannot be hashed without buffering the whole stream.
		if statusCode != 200 || fctx.Response.IsBodyStream() {
			return nil
		}

		body := fctx.Response.Body()
		// If body is empty, no ETag is generated
		if len(body) == 0 {
			return nil
		}

		// Calculate ETag
		// A fast hashing method like CRC32 is often used for strong ETags in web frameworks
		etag := fmt.Sprintf("\"%x-%x\"", len(body), crc32.ChecksumIEEE(body))
		if cfg.Weak {
			etag = "W/" + etag
		}

		// Set ETag header natively: the handler may already have committed
		// the Writer() header view, after which view edits have no effect.
		fctx.Response.Header.Set("ETag", etag)

		if ifNoneMatchMatches(fctx.Request.Header.PeekAll("If-None-Match"), etag) {
			// Serve 304 Not Modified
			fctx.Response.ResetBody()
			fctx.Response.SetStatusCode(304)
		}
		return nil
	}
}

// ifNoneMatchMatches reports whether any If-None-Match field value matches
// etag under the weak comparison of RFC 9110 section 8.8.3.2. A field value
// is either "*" or a comma-separated list of entity tags; a malformed list
// stops matching at the first malformed element.
func ifNoneMatchMatches(values [][]byte, etag string) bool {
	opaque := strings.TrimPrefix(etag, "W/")
	for _, v := range values {
		if string(bytes.Trim(v, " \t")) == "*" {
			return true
		}
		if entityTagListContains(v, opaque) {
			return true
		}
	}
	return false
}

// entityTagListContains scans a comma-separated list of entity tags, each
// optionally prefixed with W/, for one whose quoted opaque tag equals opaque.
func entityTagListContains(list []byte, opaque string) bool {
	i := 0
	for i < len(list) {
		switch list[i] {
		case ' ', '\t', ',':
			i++
			continue
		}
		if bytes.HasPrefix(list[i:], []byte("W/")) {
			i += 2
		}
		if i >= len(list) || list[i] != '"' {
			return false
		}
		end := bytes.IndexByte(list[i+1:], '"')
		if end < 0 {
			return false
		}
		tag := list[i : i+end+2]
		if string(tag) == opaque {
			return true
		}
		i += end + 2
		// The tag must be followed by optional whitespace and a comma.
		for i < len(list) && (list[i] == ' ' || list[i] == '\t') {
			i++
		}
		if i < len(list) && list[i] != ',' {
			return false
		}
	}
	return false
}
