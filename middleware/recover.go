package middleware

import (
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode"

	"github.com/michaelolof/gofi"
)

// RecoverConfig defines the config for the Recover middleware.
type RecoverConfig struct {
	// EnableStackTrace enables handling stack trace.
	// Optional. Default: false
	EnableStackTrace bool

	// Output is the output log destination.
	// Optional. Default: os.Stderr
	Output *log.Logger

	// ErrorHandler is executed when a panic is recovered.
	// If it returns a non-nil error, that error is forwarded to the router error handler.
	// If it returns nil, the panic is considered fully handled inside the middleware.
	// Optional. Default: returns an error describing the recovered panic.
	ErrorHandler func(c gofi.Context, r any) error
}

// RecoverConfigDefault is the default config
var RecoverConfigDefault = RecoverConfig{
	EnableStackTrace: false,
	Output:           log.New(os.Stderr, "", log.LstdFlags),
	// The panic value is logged by the middleware and never sent to clients.
	ErrorHandler: func(c gofi.Context, r any) error {
		return gofi.NewHTTPError(500, "Internal Server Error")
	},
}

// Recover creates a new middleware handler. It logs the recovered panic value
// truncated to 1024 bytes, with control characters escaped (a newline is
// written as \n) so the value cannot forge log lines, and passes the value
// unchanged to ErrorHandler.
func Recover(config ...RecoverConfig) gofi.MiddlewareFunc {
	// Set default config
	cfg := RecoverConfigDefault

	// Override config if provided
	if len(config) > 0 {
		cfg = config[0]

		// Set default values if missing
		if cfg.Output == nil {
			cfg.Output = RecoverConfigDefault.Output
		}
		if cfg.ErrorHandler == nil {
			cfg.ErrorHandler = RecoverConfigDefault.ErrorHandler
		}
	}

	return func(c gofi.Context) (retErr error) {
		defer func() {
			if r := recover(); r != nil {
				// Log the panic
				if cfg.EnableStackTrace {
					cfg.Output.Printf("panic recovered: %s\n%s\n", panicSummary(r), debug.Stack())
				} else {
					cfg.Output.Printf("panic recovered: %s\n", panicSummary(r))
				}

				retErr = cfg.ErrorHandler(c, r)
			}
		}()

		return c.Next()
	}
}

// maxPanicSummary bounds the panic value Recover logs, as the router does for
// panics it recovers itself.
const maxPanicSummary = 1024

// panicSummary formats a panic value for the log: truncated to
// maxPanicSummary bytes and with control characters escaped.
func panicSummary(r any) string {
	summary := fmt.Sprintf("%v", r)
	truncated := len(summary) > maxPanicSummary
	if truncated {
		summary = summary[:maxPanicSummary]
	}
	if strings.IndexFunc(summary, unicode.IsControl) >= 0 {
		var b strings.Builder
		for _, ch := range summary {
			if unicode.IsControl(ch) {
				q := strconv.QuoteRune(ch)
				b.WriteString(q[1 : len(q)-1])
				continue
			}
			b.WriteRune(ch)
		}
		summary = b.String()
	}
	if truncated {
		summary += "...(truncated)"
	}
	return summary
}
