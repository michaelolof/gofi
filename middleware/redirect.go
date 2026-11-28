package middleware

import (
	"net/url"
	"strings"

	"github.com/michaelolof/gofi"
)

// RedirectConfig defines the config for the Redirect middleware.
type RedirectConfig struct {
	// Rules defines a map of URL path conditions to their redirected variants.
	// A pattern ending in "/*" matches that path and everything below it, and
	// "$1" in the target is replaced by the rest of the path. Targets are
	// paths or absolute URLs and are used as written.
	// e.g., map[string]string{"/old": "/new", "/old/*": "/new/$1",
	// "/blog/*": "https://blog.example.com/$1"}
	// Optional. Default: nil
	Rules map[string]string

	// StatusCode sets the HTTP redirect status code.
	// Optional. Default: 302 Found
	StatusCode int
}

// RedirectConfigDefault is the default config
var RedirectConfigDefault = RedirectConfig{
	Rules:      nil,
	StatusCode: 302,
}

// Redirect creates a new middleware handler
func Redirect(config ...RedirectConfig) gofi.MiddlewareFunc {
	// Set default config
	cfg := RedirectConfigDefault

	if len(config) > 0 {
		cfg = config[0]

		if cfg.StatusCode == 0 {
			cfg.StatusCode = RedirectConfigDefault.StatusCode
		}
	}

	// Fast path if no rules
	if len(cfg.Rules) == 0 {
		return func(c gofi.Context) error {
			return c.Next()
		}
	}

	// Pre-process wildcard rules internally to split exact vs wildcard matching
	exactRules, wildcardRules := compilePrefixRules(cfg.Rules)

	return func(c gofi.Context) error {
		path := c.Path()

		// 1. Check exact matches first
		if redirectPath, ok := exactRules[path]; ok {
			c.Writer().Header().Set("Location", redirectPath)
			return c.SendString(cfg.StatusCode, "")
		}

		// 2. Check wildcard matches
		// E.g., rule "/old/*" -> "/new/$1"
		// If path is "/old/docs", prefix matched is "/old", capture is "/docs"
		// Rules match on segment boundaries, longest prefix first.
		if rule, ok := matchPrefixRule(wildcardRules, path); ok {
			prefix, replacement := rule.prefix, rule.replacement
			{
				// The wildcard capture starts right after the prefix
				capture := path[len(prefix):]

				// Apply capture to replacement template. The capture comes from the
				// decoded request path, so re-escape it: CR/LF would otherwise split
				// the response, and '\', '?' or '#' would change the target's meaning.
				target := substituteCapture(replacement, escapeRedirectCapture(capture))

				c.Writer().Header().Set("Location", target)
				return c.SendString(cfg.StatusCode, "")
			}
		}

		return c.Next()
	}
}

// escapeRedirectCapture percent-encodes a decoded path capture for use in a
// Location header, keeping '/' separators. Repeated slashes are collapsed so
// a capture can never start a protocol-relative "//host" target.
func escapeRedirectCapture(capture string) string {
	for strings.Contains(capture, "//") {
		capture = strings.ReplaceAll(capture, "//", "/")
	}
	return (&url.URL{Path: capture}).EscapedPath()
}

// substituteCapture replaces each "$1" in the rule's target with capture.
// Where the target already has a '/' before "$1", the capture's leading '/'
// is dropped, so "/new/$1" with "/docs" gives "/new/docs". The rest of the
// target is used as written, so "https://host/$1" keeps its "//".
func substituteCapture(replacement, capture string) string {
	var b strings.Builder
	for {
		i := strings.Index(replacement, "$1")
		if i < 0 {
			b.WriteString(replacement)
			return b.String()
		}
		b.WriteString(replacement[:i])
		if strings.HasSuffix(b.String(), "/") {
			b.WriteString(strings.TrimPrefix(capture, "/"))
		} else {
			b.WriteString(capture)
		}
		replacement = replacement[i+2:]
	}
}
