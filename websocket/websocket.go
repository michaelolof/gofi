package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/michaelolof/gofi"
	"github.com/valyala/fasthttp"
)

type Conn = websocket.Conn
type Config = websocket.FastHTTPUpgrader

// HandshakeMode controls which handshake validation policy applies before upgrade.
type HandshakeMode string

const (
	HandshakeAuto      HandshakeMode = "auto"
	HandshakeOff       HandshakeMode = "off"
	HandshakeSelective HandshakeMode = "selective"
)

// HandshakePolicy makes websocket handshake validation explicit at route definition time.
type HandshakePolicy struct {
	Mode      HandshakeMode
	Selectors []gofi.RequestSchema
}

// RuntimeOptions configures operational websocket behavior for DefineWebSocket.
// Negative limits or timeouts panic when the route is defined.
type RuntimeOptions struct {
	Upgrader *Config
	// MaxMessageBytes limits the size of an inbound message. Zero means no
	// limit, so set it on every route that accepts untrusted clients.
	MaxMessageBytes int
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	Hooks           Hooks
	Registry        *SessionRegistry
	// CheckOrigin decides whether to accept the handshake's Origin, with the
	// request's gofi.Context; SameOrigin is the usual choice behind a
	// TrustPolicy. A refused origin gets 403. When nil, Upgrader.CheckOrigin
	// applies, and without one the upgrader's default compares the Origin
	// host with the raw Host header. Setting both panics.
	CheckOrigin func(c gofi.Context) bool
}

// Session wraps a websocket connection with the request context snapshot.
// This keeps route params, headers, and stores accessible during ws lifecycle.
//
// Session write helpers (WriteMessage, WriteJSON, WriteError) are safe to call
// from multiple goroutines; they are serialized internally. Reads must happen
// on one goroutine at a time. Close, CloseWithReason and draining are safe to
// call while another goroutine reads or writes. Direct use of Conn() bypasses
// this protection: the underlying connection supports one concurrent writer
// and one concurrent reader, and panics on concurrent writes.
type Session struct {
	writeMu sync.Mutex
	// lifeMu orders Close, CloseWithReason and draining with the end of the
	// session. Once ended, fasthttp owns the hijacked connection again and
	// may reuse it, so the Session no longer touches it.
	lifeMu         sync.Mutex
	ended          bool
	closed         atomic.Bool
	conn           *Conn
	ctx            gofi.Context
	inboundSchema  any
	outboundSchema any
	readTimeout    time.Duration
	writeTimeout   time.Duration
	registry       *SessionRegistry
}

// Options configures websocket handler behavior. Negative limits or timeouts
// panic when the handler is built.
type Options struct {
	Upgrader *Config
	// MaxMessageBytes limits the size of an inbound message. Zero means no
	// limit, so set it on every route that accepts untrusted clients.
	MaxMessageBytes int
	// Per-operation read/write deadlines when > 0.
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	// If true, runs full route schema validation before upgrade.
	ValidateHandshake bool
	// If set, validates only these request parts before upgrade.
	HandshakeSelectors []gofi.RequestSchema
	// Optional message schemas used by ReadJSON/WriteJSON helpers.
	InboundSchema  any
	OutboundSchema any
	// Hooks for metrics/logging/observability.
	Hooks Hooks
	// Optional registry to track and drain active sessions.
	Registry *SessionRegistry
	// CheckOrigin decides whether to accept the handshake's Origin. See
	// RuntimeOptions.CheckOrigin.
	CheckOrigin func(c gofi.Context) bool
}

// WebSocketOptions defines websocket route options and composes the transport/runtime Options.
// This is the public, websocket-specific route-definition API.
type WebSocketOptions struct {
	Info      gofi.Info
	Schema    any
	Meta      any
	Handshake HandshakePolicy
	Runtime   RuntimeOptions
	Handler   func(ws *Session) error
}

// Hooks provides optional observability callbacks for websocket lifecycle.
type Hooks struct {
	OnUpgradeAttempt func(ctx gofi.Context)
	OnUpgradeSuccess func(ctx gofi.Context)
	OnUpgradeError   func(ctx gofi.Context, err error)

	OnSessionStart func(ctx gofi.Context)
	OnSessionEnd   func(ctx gofi.Context, duration time.Duration)
	OnSessionError func(ctx gofi.Context, err error)
}

// SessionRegistry tracks active websocket sessions and supports graceful draining.
type SessionRegistry struct {
	mu       sync.Mutex
	sessions map[*Session]struct{}
	draining atomic.Bool
	// max bounds concurrent sessions; zero means unlimited.
	max int
}

var (
	TextMessage   = websocket.TextMessage
	BinaryMessage = websocket.BinaryMessage
	CloseMessage  = websocket.CloseMessage
	PingMessage   = websocket.PingMessage
	PongMessage   = websocket.PongMessage
)

var defaultUpgrader = websocket.FastHTTPUpgrader{}

// DefineWebSocket constructs a gofi.RouteOptions using websocket-specific options.
// The provided handler receives both gofi.Context and Session for ergonomic access.
// It panics on an unknown Handshake.Mode and on invalid Runtime options.
func DefineWebSocket(opts WebSocketOptions) gofi.RouteOptions {
	switch opts.Handshake.Mode {
	case "", HandshakeAuto, HandshakeOff, HandshakeSelective:
	default:
		panic(fmt.Sprintf("gofi/websocket: unknown HandshakePolicy.Mode %q; use HandshakeAuto, HandshakeOff or HandshakeSelective", opts.Handshake.Mode))
	}
	handlerOpts := Options{
		Upgrader:        opts.Runtime.Upgrader,
		MaxMessageBytes: opts.Runtime.MaxMessageBytes,
		ReadTimeout:     opts.Runtime.ReadTimeout,
		WriteTimeout:    opts.Runtime.WriteTimeout,
		Hooks:           opts.Runtime.Hooks,
		Registry:        opts.Runtime.Registry,
		CheckOrigin:     opts.Runtime.CheckOrigin,
	}
	applyHandshakePolicy(&handlerOpts, opts.Handshake, opts.Schema != nil)

	return gofi.DefineHandler(gofi.RouteOptions{
		Info:   opts.Info,
		Schema: opts.Schema,
		Meta:   opts.Meta,
		Handler: NewWithSessionAndOptions(func(s *Session) error {
			if opts.Handler == nil {
				return nil
			}
			return opts.Handler(s)
		}, handlerOpts),
	})
}

func applyHandshakePolicy(runtime *Options, policy HandshakePolicy, hasSchema bool) {
	runtime.ValidateHandshake = false
	runtime.HandshakeSelectors = nil
	if !hasSchema {
		return
	}

	switch policy.Mode {
	case HandshakeOff:
		return
	case HandshakeSelective:
		if len(policy.Selectors) == 0 {
			runtime.ValidateHandshake = true
			return
		}
		runtime.HandshakeSelectors = append([]gofi.RequestSchema(nil), policy.Selectors...)
		return
	default: // "" or HandshakeAuto; DefineWebSocket rejects other modes
		runtime.ValidateHandshake = true
		return
	}
}

// checkOptions panics on options that are mistakes at registration time.
func checkOptions(opts Options) {
	if opts.MaxMessageBytes < 0 {
		panic("gofi/websocket: negative MaxMessageBytes")
	}
	if opts.ReadTimeout < 0 {
		panic("gofi/websocket: negative ReadTimeout")
	}
	if opts.WriteTimeout < 0 {
		panic("gofi/websocket: negative WriteTimeout")
	}
	if opts.CheckOrigin != nil && opts.Upgrader != nil && opts.Upgrader.CheckOrigin != nil {
		panic("gofi/websocket: both CheckOrigin and Upgrader.CheckOrigin are set; set one")
	}
}

// SameOrigin reports whether a handshake's Origin names the scheme and host
// the request was made to, as gofi.Scheme and gofi.Host resolve them: behind
// a TrustPolicy, the ones the trusted proxy reported. Hosts compare without
// case, and a default port (443 for https, 80 for http) is ignored. A request
// without an Origin header, as sent by non-browser clients, is accepted. Use
// it as RuntimeOptions.CheckOrigin or Options.CheckOrigin.
func SameOrigin(c gofi.Context) bool {
	origin := c.HeaderVal("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	scheme := gofi.Scheme(c)
	if !strings.EqualFold(u.Scheme, scheme) {
		return false
	}
	return strings.EqualFold(withoutDefaultPort(u.Host, scheme), withoutDefaultPort(gofi.Host(c), scheme))
}

func withoutDefaultPort(host, scheme string) string {
	port := ":80"
	if scheme == "https" {
		port = ":443"
	}
	return strings.TrimSuffix(host, port)
}

// NewSessionRegistry creates an active-session registry for graceful shutdown/draining.
func NewSessionRegistry(opts ...RegistryOptions) *SessionRegistry {
	r := &SessionRegistry{sessions: make(map[*Session]struct{})}
	if len(opts) > 0 {
		if opts[0].MaxSessions < 0 {
			panic("gofi/websocket: negative RegistryOptions.MaxSessions")
		}
		r.max = opts[0].MaxSessions
	}
	return r
}

// RegistryOptions configures a SessionRegistry.
type RegistryOptions struct {
	// MaxSessions bounds concurrent sessions. Upgrades beyond it are refused
	// with 503 before the handshake. Zero means unlimited.
	MaxSessions int
}

// full reports whether the registry is at its session limit.
func (r *SessionRegistry) full() bool {
	if r == nil || r.max == 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions) >= r.max
}

// Active returns the current number of tracked active websocket sessions.
func (r *SessionRegistry) Active() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions)
}

// IsDraining reports whether the registry is currently draining.
func (r *SessionRegistry) IsDraining() bool {
	if r == nil {
		return false
	}
	return r.draining.Load()
}

// DrainContext marks the registry as draining, closes active sessions, and
// waits until every session handler has returned or ctx is done. New upgrades
// are refused once draining starts.
func (r *SessionRegistry) DrainContext(ctx context.Context) error {
	if r == nil {
		return nil
	}

	r.mu.Lock()
	r.draining.Store(true)
	current := make([]*Session, 0, len(r.sessions))
	for s := range r.sessions {
		current = append(current, s)
	}
	r.mu.Unlock()

	for _, s := range current {
		s.shutdown()
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for r.Active() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

// track registers s unless the registry is draining. The draining check and
// the insert happen under one lock so a session cannot slip past a drain.
func (r *SessionRegistry) track(s *Session) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.draining.Load() || (r.max > 0 && len(r.sessions) >= r.max) {
		return false
	}
	r.sessions[s] = struct{}{}
	return true
}

func (r *SessionRegistry) untrack(s *Session) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.sessions, s)
	r.mu.Unlock()
}

// Context returns the request context snapshot associated with the ws session.
// Its Context() is the session's Go context: it ends when the session ends or
// the server shuts down, not with the upgrade request, and it carries the
// values middleware set on the upgrade request's context with
// gofi.SetRequestContext, such as an authenticated principal.
func (s *Session) Context() gofi.Context {
	return s.ctx
}

// Done is closed when the session ends or the server shuts down. Long-running
// session loops and work started for the session should stop when it closes.
func (s *Session) Done() <-chan struct{} {
	return s.ctx.Context().Done()
}

// Conn returns the underlying websocket connection for low-level operations.
func (s *Session) Conn() *Conn {
	return s.conn
}

// ReadMessage reads a message frame from the websocket connection.
func (s *Session) ReadMessage() (int, []byte, error) {
	if s.closed.Load() {
		return 0, nil, net.ErrClosed
	}
	if s.readTimeout > 0 {
		_ = s.conn.SetReadDeadline(time.Now().Add(s.readTimeout))
	}
	return s.conn.ReadMessage()
}

// WriteMessage writes a frame to the websocket connection.
func (s *Session) WriteMessage(mt int, data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return net.ErrClosed
	}
	if s.writeTimeout > 0 {
		_ = s.conn.SetWriteDeadline(time.Now().Add(s.writeTimeout))
	}
	return s.conn.WriteMessage(mt, data)
}

// ReadJSON reads a websocket frame, unmarshals JSON into dst, and validates against inbound schema if configured.
func (s *Session) ReadJSON(dst any) error {
	// Read through ReadMessage so ReadTimeout is refreshed per message.
	_, payload, err := s.ReadMessage()
	if err != nil {
		return err
	}

	if handled, err := gofi.DecodeWebSocketJSON(s.ctx, gofi.WebSocketInbound, payload, dst); handled {
		return err
	}

	if err := json.Unmarshal(payload, dst); err != nil {
		return err
	}

	return s.ValidateInbound(dst)
}

// WriteJSON validates against outbound schema if configured and writes the payload as a text frame.
func (s *Session) WriteJSON(v any) error {
	if err := s.ValidateOutbound(v); err != nil {
		return err
	}

	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}

	// Write through WriteMessage so WriteTimeout is refreshed per message.
	return s.WriteMessage(TextMessage, payload)
}

// WriteError validates the payload against the route error contract when available and writes it as a text frame.
func (s *Session) WriteError(v any) error {
	if handled, err := gofi.ValidateWebSocketPayload(s.ctx, gofi.WebSocketError, v); handled {
		if err != nil {
			return err
		}
	}

	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}

	// Write through WriteMessage so WriteTimeout is refreshed per message.
	return s.WriteMessage(TextMessage, payload)
}

// ValidateInbound validates payload against configured inbound schema when set.
func (s *Session) ValidateInbound(v any) error {
	if handled, err := gofi.ValidateWebSocketPayload(s.ctx, gofi.WebSocketInbound, v); handled {
		return err
	}
	return validatePayloadSchema(s.ctx, v, s.inboundSchema, "inbound")
}

// ValidateOutbound validates payload against configured outbound schema when set.
func (s *Session) ValidateOutbound(v any) error {
	if handled, err := gofi.ValidateWebSocketPayload(s.ctx, gofi.WebSocketOutbound, v); handled {
		return err
	}
	return validatePayloadSchema(s.ctx, v, s.outboundSchema, "outbound")
}

// Close closes the underlying websocket connection. It is safe to call while
// another goroutine reads or writes, and after the session has ended.
//
// fasthttp closes a hijacked connection only after the session handler
// returns, so Close also expires the network connection's read and write
// deadlines: a handler blocked in a read or write returns promptly with an
// error, and later reads and writes through the Session return net.ErrClosed.
func (s *Session) Close() error {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	return s.closeLocked()
}

// closeLocked closes the session; lifeMu is held.
func (s *Session) closeLocked() error {
	s.closed.Store(true)
	if s.ended {
		return nil
	}
	now := time.Now()
	// Both deadlines are set on the network connection, which allows it
	// concurrently; the websocket connection's own write deadline does not.
	_ = s.conn.SetReadDeadline(now)
	_ = s.conn.UnderlyingConn().SetWriteDeadline(now)
	return s.conn.Close()
}

// shutdown sends a "going away" close frame, then closes the session.
func (s *Session) shutdown() {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if !s.ended {
		_ = s.conn.WriteControl(CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, "server shutting down"), time.Now().Add(time.Second))
	}
	_ = s.closeLocked()
}

// CloseWithReason writes a close control frame with code/reason and then
// closes the socket. Like Close, it is safe to call while another goroutine
// reads or writes. After the session has ended it returns net.ErrClosed.
func (s *Session) CloseWithReason(code int, reason string) error {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.ended {
		return net.ErrClosed
	}
	deadline := time.Now().Add(2 * time.Second)
	if s.writeTimeout > 0 {
		deadline = time.Now().Add(s.writeTimeout)
	}
	err := s.conn.WriteControl(CloseMessage, websocket.FormatCloseMessage(code, reason), deadline)
	closeErr := s.closeLocked()
	if err != nil {
		return err
	}
	return closeErr
}

// end marks the session over when its handler has returned, before fasthttp
// takes the connection back. A write still in flight from another goroutine
// is cut short and waited for.
func (s *Session) end() {
	s.lifeMu.Lock()
	s.closed.Store(true)
	_ = s.conn.UnderlyingConn().SetWriteDeadline(time.Now())
	s.ended = true
	s.lifeMu.Unlock()
	// Taking the write lock waits for a write in flight to finish.
	s.writeMu.Lock()
	s.writeMu.Unlock()
}

// New returns a new Gofi WebSocket handler.
func New(handler func(*Conn) error) gofi.HandlerFunc {
	return NewWithConfig(handler, defaultUpgrader)
}

// NewWithContext returns a new Gofi WebSocket handler that also exposes gofi.Context.
// The context passed to the handler is a copy safe for ws session lifetime usage.
func NewWithContext(handler func(gofi.Context, *Conn) error) gofi.HandlerFunc {
	return NewWithContextAndOptions(handler, Options{})
}

// NewWithSession returns a new Gofi WebSocket handler based on a Session wrapper.
func NewWithSession(handler func(*Session) error) gofi.HandlerFunc {
	return NewWithSessionAndOptions(handler, Options{})
}

// NewWithConfig returns a new Gofi WebSocket handler with a custom Upgrader.
func NewWithConfig(handler func(*Conn) error, upgrader Config) gofi.HandlerFunc {
	return NewWithContextAndOptions(func(_ gofi.Context, conn *Conn) error {
		return handler(conn)
	}, Options{Upgrader: &upgrader})
}

// NewWithContextAndConfig returns a new context-aware Gofi WebSocket handler with a custom Upgrader.
func NewWithContextAndConfig(handler func(gofi.Context, *Conn) error, upgrader Config) gofi.HandlerFunc {
	return NewWithContextAndOptions(handler, Options{Upgrader: &upgrader})
}

// NewWithContextAndOptions returns a new context-aware Gofi WebSocket handler with validation options.
func NewWithContextAndOptions(handler func(gofi.Context, *Conn) error, opts Options) gofi.HandlerFunc {
	return newUpgradeHandler(opts, func(s *Session) error {
		return handler(s.ctx, s.conn)
	})
}

// NewWithSessionAndConfig returns a new Session-based Gofi WebSocket handler with a custom Upgrader.
func NewWithSessionAndConfig(handler func(*Session) error, upgrader Config) gofi.HandlerFunc {
	return NewWithSessionAndOptions(handler, Options{Upgrader: &upgrader})
}

// NewWithSessionAndOptions returns a new Session-based Gofi WebSocket handler with validation options.
func NewWithSessionAndOptions(handler func(*Session) error, opts Options) gofi.HandlerFunc {
	return newUpgradeHandler(opts, handler)
}

// Refusals before the upgrade, reported to Hooks.OnUpgradeError.
var (
	errDraining        = errors.New("websocket server draining")
	errSessionLimit    = errors.New("websocket session limit reached")
	errUpgradeRequired = errors.New("websocket upgrade required")
)

// sessionContext is a session's Go context: cancellation from the session's
// own context, which ends with the session or at server shutdown, and values
// from the upgrade request's context, such as an authenticated principal.
type sessionContext struct {
	context.Context
	values context.Context
}

func (c sessionContext) Value(key any) any { return c.values.Value(key) }

// newUpgradeHandler is the upgrade path every constructor shares. The Session
// it builds is the one the registry tracks and run receives, so draining and
// the handler's writes share one write lock.
func newUpgradeHandler(opts Options, run func(*Session) error) gofi.HandlerFunc {
	checkOptions(opts)
	upgrader := defaultUpgrader
	if opts.Upgrader != nil {
		upgrader = *opts.Upgrader
	}

	return func(c gofi.Context) error {
		if opts.Hooks.OnUpgradeAttempt != nil {
			opts.Hooks.OnUpgradeAttempt(c)
		}
		refuse := func(status int, err error) error {
			if opts.Hooks.OnUpgradeError != nil {
				opts.Hooks.OnUpgradeError(c, err)
			}
			return c.SendString(status, err.Error())
		}

		if opts.Registry != nil && opts.Registry.IsDraining() {
			return refuse(http.StatusServiceUnavailable, errDraining)
		}
		if opts.Registry.full() {
			return refuse(http.StatusServiceUnavailable, errSessionLimit)
		}

		if !websocket.FastHTTPIsWebSocketUpgrade(c.Request().FastHTTPContext()) {
			return refuse(http.StatusUpgradeRequired, errUpgradeRequired)
		}

		if opts.ValidateHandshake || len(opts.HandshakeSelectors) > 0 {
			var err error
			if len(opts.HandshakeSelectors) > 0 {
				err = gofi.Validate(c, opts.HandshakeSelectors...)
			} else {
				err = gofi.Validate(c)
			}
			if err != nil {
				if opts.Hooks.OnUpgradeError != nil {
					opts.Hooks.OnUpgradeError(c, err)
				}
				return err
			}
		}

		u := &upgrader
		if opts.CheckOrigin != nil {
			checked := upgrader
			checked.CheckOrigin = func(*fasthttp.RequestCtx) bool { return opts.CheckOrigin(c) }
			u = &checked
		}

		cc := c.Copy()
		// The session context ends when the session ends or the server shuts
		// down; it does not end with the HTTP upgrade request. It keeps the
		// values middleware put on the request context.
		sessionCtx, cancelSession := context.WithCancel(gofi.ServerContext(c))
		_ = gofi.SetRequestContext(cc, sessionContext{Context: sessionCtx, values: c.Context()})
		err := u.Upgrade(c.Request().FastHTTPContext(), func(conn *websocket.Conn) {
			// The session runs on fasthttp's hijack goroutine, after HTTP
			// middleware (including Recover) has returned. Contain panics here.
			// Deferred calls run in reverse: untracking and OnSessionEnd,
			// ending the Session and closing the connection, the recovery,
			// then cancelling the session context. The connection is closed
			// even if a hook panics.
			defer cancelSession()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gofi/websocket: recovered panic in session handler: %v\n%s", r, debug.Stack())
					if opts.Hooks.OnSessionError != nil {
						opts.Hooks.OnSessionError(cc, fmt.Errorf("websocket session panicked: %v", r))
					}
				}
			}()
			session := &Session{
				conn:           conn,
				ctx:            cc,
				inboundSchema:  opts.InboundSchema,
				outboundSchema: opts.OutboundSchema,
				readTimeout:    opts.ReadTimeout,
				writeTimeout:   opts.WriteTimeout,
				registry:       opts.Registry,
			}
			defer func() {
				session.end()
				_ = conn.Close()
			}()

			if opts.MaxMessageBytes > 0 {
				conn.SetReadLimit(int64(opts.MaxMessageBytes))
			}
			if opts.ReadTimeout > 0 {
				_ = conn.SetReadDeadline(time.Now().Add(opts.ReadTimeout))
			}
			if opts.WriteTimeout > 0 {
				_ = conn.SetWriteDeadline(time.Now().Add(opts.WriteTimeout))
			}

			if !opts.Registry.track(session) {
				_ = session.CloseWithReason(1013, "server draining")
				return
			}

			// Registered before OnSessionStart, so a panicking start hook
			// still untracks the session.
			start := time.Now()
			defer func() {
				opts.Registry.untrack(session)
				if opts.Hooks.OnSessionEnd != nil {
					opts.Hooks.OnSessionEnd(cc, time.Since(start))
				}
			}()
			if opts.Hooks.OnSessionStart != nil {
				opts.Hooks.OnSessionStart(cc)
			}

			if err := run(session); err != nil {
				// Since the connection is already hijacked, we cannot propagate this error
				// back to the normal Gofi HTTP response cycle. Just drop or log it.
				if opts.Hooks.OnSessionError != nil {
					opts.Hooks.OnSessionError(cc, err)
				}
			}
		})

		if err != nil {
			cancelSession()
			if opts.Hooks.OnUpgradeError != nil {
				opts.Hooks.OnUpgradeError(c, err)
			}
			if c.Request().FastHTTPContext().Hijacked() {
				return err
			}
			// Keep the upgrader's own rejection (for example 403 for a
			// cross-origin handshake) instead of collapsing it to 400.
			if c.Request().FastHTTPContext().Response.StatusCode() >= 400 {
				return nil
			}
			return c.SendString(http.StatusBadRequest, "websocket handshake failed")
		}

		if opts.Hooks.OnUpgradeSuccess != nil {
			opts.Hooks.OnUpgradeSuccess(c)
		}

		return nil
	}
}

// validatePayloadSchema checks payload against schema's type and validate
// tags, using the custom rules registered on c's router.
func validatePayloadSchema(c gofi.Context, payload any, schema any, direction string) error {
	if schema == nil {
		return nil
	}
	if payload == nil {
		return fmt.Errorf("websocket %s payload is nil", direction)
	}

	payloadType := reflect.TypeOf(payload)
	if payloadType.Kind() == reflect.Pointer {
		payloadType = payloadType.Elem()
	}

	schemaType := reflect.TypeOf(schema)
	if schemaType.Kind() == reflect.Pointer {
		schemaType = schemaType.Elem()
	}

	if payloadType != schemaType {
		return fmt.Errorf("websocket %s payload type mismatch: expected %s, got %s", direction, schemaType.String(), payloadType.String())
	}

	if err := gofi.ValidateWebSocketStruct(c, payload); err != nil {
		return fmt.Errorf("websocket %s validation failed: %w", direction, err)
	}

	return nil
}
