package middleware

import (
	"strconv"
	"time"

	"github.com/michaelolof/gofi"
)

// ResponseTimeConfig defines the config for the ResponseTime middleware.
type ResponseTimeConfig struct {
	// Header is the header key for the response time.
	// Optional. Default: "X-Response-Time"
	Header string

	// ValueFormat defines the format of the header value.
	// E.g., "%v" (duration), "%vms" (milliseconds).
	// Optional. Default: "ms" suffix, i.e., just the numerical ms followed by "ms"
	Suffix string
}

// ResponseTimeConfigDefault is the default config
var ResponseTimeConfigDefault = ResponseTimeConfig{
	Header: "X-Response-Time",
	Suffix: "ms",
}

// ResponseTime creates a new middleware handler. It sets the header on the
// response itself after the chain returns, so the header is sent even when
// the handler has already written headers through c.Writer().
func ResponseTime(config ...ResponseTimeConfig) gofi.MiddlewareFunc {
	// Set default config
	cfg := ResponseTimeConfigDefault

	// Override config if provided
	if len(config) > 0 {
		cfg = config[0]

		if cfg.Header == "" {
			cfg.Header = ResponseTimeConfigDefault.Header
		}
	}

	return func(c gofi.Context) error {
		start := time.Now()

		err := c.Next()

		diff := time.Since(start)

		val := strconv.FormatFloat(float64(diff.Microseconds())/1000.0, 'f', 2, 64)

		// Set natively: once the handler has written through c.Writer(), edits
		// to the Writer() header view no longer reach the response.
		c.Request().Context().Response.Header.Set(cfg.Header, val+cfg.Suffix)

		return err
	}
}
