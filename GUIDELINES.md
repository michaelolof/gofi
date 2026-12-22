# Writing Gofi services

This is the official guide to writing applications with Gofi. It describes
one way to do each thing. Gofi accepts other ways; this guide picks one so that
every Gofi service, whoever or whatever wrote it, reads the same.

It is written for developers and for coding agents. Follow it when you write
or change code that uses Gofi.

- **MUST** and **MUST NOT** are rules. Break one only with a comment explaining why.
- **SHOULD** is the default. Deviate when you have a reason.
- Every rule has an ID (`HND-3`) so reviews can point at it.

Every code sample here is taken from the reference service in
[`gofi-test-utils/examples/reference-service`](https://github.com/michaelolof/gofi-test-utils/tree/main/examples/reference-service),
which is compiled and tested against Gofi. When this guide and that service
disagree, the service is right and this guide has a bug.

Error handling has its own document: [docs/error-handling.md](docs/error-handling.md).

---

## Contents

1. [Project layout](#1-project-layout)
2. [Handlers](#2-handlers)
3. [Schemas](#3-schemas)
4. [Struct tags](#4-struct-tags)
5. [Responses](#5-responses)
6. [Errors](#6-errors)
7. [Dependencies](#7-dependencies)
8. [Routes](#8-routes)
9. [Middleware](#9-middleware)
10. [Server setup and lifecycle](#10-server-setup-and-lifecycle)
11. [Testing](#11-testing)
12. [OpenAPI documentation](#12-openapi-documentation)
13. [Context and goroutines](#13-context-and-goroutines)
14. [Streaming and WebSockets](#14-streaming-and-websockets)
15. [Habits from other frameworks](#15-habits-from-other-frameworks)
16. [Checklist for a new endpoint](#16-checklist-for-a-new-endpoint)
17. [Using this guide with coding agents](#17-using-this-guide-with-coding-agents)

---

## 1. Project layout

Gofi does not care where files live. This is the recommended layout:

```text
cmd/
  api/main.go                 process entry: config, deps, server, signals
  openapi/main.go             writes the OpenAPI document without starting a server
internal/
  domain/                     business types and interfaces; no Gofi imports
  http/
    deps/deps.go              the Deps interface, Register, Get, MustGet
    schemas/                  shared schema blocks and response body types
    middleware/               the service's middleware and router error handler
    routes/                   RegisterXRoutes functions: URL → handler
    server/server.go          builds the router; Start, Shutdown, Router
    handlers/
      projects/               one package per OpenAPI tag
        create.go             one operation per file
        create_test.go
        get.go
        get_test.go
        support.go            helpers shared by this package's handlers
      apikeys/
        create.go
        create_test.go
  testutil/testharness/       builds the real server with test dependencies
```

- **LAY-1 (SHOULD)** Keep handlers in a dedicated `handlers` folder with one
  subfolder per resource. Large services may group resources one level deeper,
  for example `handlers/api/<resource>` and `handlers/admin/<resource>`.
- **LAY-2 (MUST)** One operation per file: `create.go`, `get.go`, `list.go`,
  `archive.go`. Its tests go in the matching `_test.go` file.
- **LAY-3 (MUST)** Name each handler package after the OpenAPI tag its
  handlers use. Tags are lowercase kebab-case; the package name is the same
  words joined: tag `projects` → package `projects`, tag `api-keys` → package
  `apikeys`. Never use `_` in package names.
- **LAY-4 (SHOULD)** Helpers shared by one package's handlers go in
  `support.go` in that package. Helpers shared across packages go in
  `schemas` (types) or a dedicated package; never import one handler package's
  helpers from another.
- **LAY-5 (MUST)** Only HTTP-layer packages (`internal/http/...`) import
  Gofi. Domain and storage code must not.

---

## 2. Handlers

A handler is an exported package-level variable created with
`gofi.DefineHandler`, followed in the same file by its schema.

```go
// GetProjectHandler returns one of the caller's projects by ID.
var GetProjectHandler = gofi.DefineHandler(gofi.RouteOptions{
	Info: gofi.Info{
		Tags:        []string{"projects"},
		Description: "Returns one of the caller's projects. A project owned by someone else answers 404.",
	},

	Schema: &getProjectSchema{},

	Handler: func(c gofi.Context) error {
		s, err := gofi.ValidateAndBind[getProjectSchema](c)
		if err != nil {
			return apperr.Wrap(1793299514311, apperr.InvalidInput, err)
		}

		caller, _ := domain.PrincipalFrom(c.Context())
		project, err := deps.MustGet(c).Projects().Get(c.Context(), caller.UserID, string(s.Request.Path.ProjectID))
		if errors.Is(err, domain.ErrNotFound) {
			return apperr.Wrap(1793299514312, apperr.NotFound, err).WithMsg("project not found")
		}
		if err != nil {
			return apperr.Wrap(1793299514313, apperr.Internal, err)
		}

		s.Ok.Body.Data = toProject(project)
		return c.Send(200, s.Ok)
	},
})

type getProjectSchema struct {
	Request struct {
		Header schemas.AuthHeader
		Path   struct {
			ProjectID schemas.ProjectID `json:"project_id" validate:"required" spec:"project-id" example:"prj_01J9Z3"`
		}
	}

	Ok  schemas.SuccessSchema[schemas.Project]
	Err schemas.ErrSchema
}
```

- **HND-1 (MUST)** Define every handler with `gofi.DefineHandler` and assign it
  to an exported package-level variable. Do not write `gofi.RouteOptions{...}`
  inline in a route registration, even for small routes.
- **HND-2 (MUST)** Name the variable `<Operation>Handler`, spelled out in full:
  `GetProjectHandler`, `CreateAPIKeyHandler`, `ListProjectsHandler`. The
  package name repeats at the call site (`projects.GetProjectHandler`); that
  is deliberate, so every handler name is unique across the codebase.
- **HND-3 (MUST)** Write the `RouteOptions` fields in the order `Info`,
  `Schema`, `Meta` (if used), `Handler`, with a blank line between each.
- **HND-4 (MUST)** The schema is an unexported type named `<operation>Schema`
  (`getProjectSchema`), in the same file, directly below its handler.
- **HND-5 (MUST)** Inside the handler, in this order:
  1. `gofi.ValidateAndBind[<schema>](c)` is the first statement.
  2. Get dependencies (`deps.MustGet(c)`) and anything middleware stored.
  3. Do the work.
  4. Fill in `s.<Status>.Body`.
  5. `return c.Send(<code>, s.<Status>)`.
- **HND-6 (MUST)** Put a one-line doc comment on every handler variable.
- **HND-7 (MUST)** Only HTTP-layer code receives a `gofi.Context`. Pass
  `c.Context()` and plain values to domain and storage code.
- **HND-8 (MUST)** Read request data from the bound schema
  (`s.Request.Path.ProjectID`), not from `c.Param`, `c.Query` or
  `c.HeaderVal`. Those accessors are for middleware, which has no schema.
- **HND-9 (MUST)** Every route that takes input or returns a body has a
  schema. A route without a schema gets no validation and no documentation.

---

## 3. Schemas

A schema is a struct with a `Request` field and one field per response. Field
names are what Gofi reads; they are not optional naming choices.

| Field | Meaning |
| --- | --- |
| `Request.Path` | Path parameters (`/projects/:project_id`) |
| `Request.Query` | Query string parameters |
| `Request.Header` | Request headers |
| `Request.Cookie` | Request cookies |
| `Request.Body` | Request body |
| `Ok`, `Created`, `Accepted`, `NoContent`, `BadRequest`, `NotFound`, ... | Response for that exact status |
| `ClientError`, `ServerError` | Response for any 4xx, or any 5xx, status without its own field |
| `Err` | Response for any 4xx or 5xx status without its own field or a `ClientError` or `ServerError` field |

Each response field holds `Header`, `Cookie` and `Body` blocks, all optional.
A field with none, such as `NoContent struct{}`, is a response without a body.

### The shared schemas package

Response wrappers and blocks used by more than one route live in
`internal/http/schemas`:

```go
// AuthHeader is the request header block for authenticated routes.
type AuthHeader struct {
	Authorization string `json:"authorization" validate:"required" description:"Bearer token." example:"Bearer eyJhbGciOi..."`
}

// SuccessSchema is the response block for a successful response carrying T.
type SuccessSchema[T any] struct {
	Body SuccessBody[T]
}

// SuccessBody is the success response payload.
type SuccessBody[T any] struct {
	Status string `json:"status" validate:"required" default:"success"`
	Data   T      `json:"data" validate:"required"`
}

// ErrSchema is the response block for every error response. Declare it as
// the Err field of every route schema.
type ErrSchema struct {
	Body ErrBody
}

// ErrBody is the error response payload written by the router's error handler.
type ErrBody struct {
	Status  string `json:"status" validate:"required" default:"error"`
	ErrorID int64  `json:"error_id" description:"Unique ID of the code path that produced the error. Quote it when reporting a problem."`
	Message string `json:"message" validate:"required"`
}
```

- **SCH-1 (MUST)** Every route schema declares `Err schemas.ErrSchema`, and
  `ErrBody` matches exactly what the router's error handler writes. This keeps
  the OpenAPI document honest about error responses.
- **SCH-2 (SHOULD)** Use one generic success wrapper (`SuccessSchema[T]`) for
  every success response, so all responses share one envelope. The exact
  envelope fields are your choice.
- **SCH-3 (SHOULD)** Write blocks used by only one route inline in that
  route's schema (`Path struct { ... }`). Move a block to `schemas` once a
  second route needs it.
- **SCH-4 (SHOULD)** Response body types (`schemas.Project`) live in
  `schemas`, one file per resource (`schemas/projects.go`), and are separate
  from domain types. Convert between them in the handler package's
  `support.go`.
- **SCH-5 (MUST)** Embed shared header blocks instead of copying their
  fields: `Header struct { schemas.AuthHeader; schemas.TraceHeaders }`.
- **SCH-6 (SHOULD)** Declare `content-type` in `Request.Header` only for
  bodies that are not JSON (`application/x-www-form-urlencoded`,
  `multipart/form-data`, or your own body parser), with the value in a
  `default` tag. A declared type, `application/json` included, picks the body
  parser whatever the request's `Content-Type` says, and is what the OpenAPI
  document shows. With none declared, Gofi uses the request's own
  `Content-Type` header, and JSON when it has none. Such a route therefore also
  accepts form and multipart bodies, which a browser sends from another site
  without a CORS preflight, so a JSON body is not CSRF protection: routes
  authenticated by cookies use `gofimw.CSRF`.

---

## 4. Struct tags

- **TAG-1 (MUST)** Every schema field has a `json` tag. It names the field
  everywhere: body property, query parameter, path parameter, header and
  cookie.
- **TAG-2 (MUST)** Header names are lowercase kebab-case:
  `json:"authorization"`, `json:"x-request-id"`, `json:"content-type"`.
- **TAG-3 (SHOULD)** Body, query and path names are lowercase snake_case:
  `json:"project_id"`, `json:"created_at"`.
- **TAG-4 (SHOULD)** Write tags in the order `json`, `validate`, `default`,
  `description`, `example`.
- **TAG-5 (SHOULD)** Give request fields a `description` when the name alone
  does not say what is expected, and an `example` for anything with a format
  (IDs, dates, enums). On a list, map or object field the example is JSON
  text, such as ``example:"[\"a\",\"b\"]"``; one that is not a JSON array (for
  a list) or object (for a map or struct) panics when the route is registered.
- **TAG-6 (MUST)** Use only rules Gofi defines in `validate` (see
  [docs/validations.md](docs/validations.md)) or rules you registered with
  `RegisterValidator` before the routes that use them. Route registration
  panics on any other rule name, including rules from other validators such
  as `dive` and `required_if`.
- **TAG-7 (SHOULD)** Add `omitempty` to an optional field whose rules should
  not apply to an empty value: `validate:"omitempty,email"`. Gofi already
  skips fields the request leaves out; `omitempty` also skips the rules when
  the value is sent but empty (`""`, `0`, `[]`). Never combine it with
  `required` or `present`. `json:"name,omitempty"` and `json:"name,omitzero"`
  work as in `encoding/json`.
- **TAG-8 (MUST)** Path parameters are `:name` in the route pattern and
  `json:"name"` in `Request.Path`. Never `{name}`.
- **TAG-9 (SHOULD)** On a `time.Time` or `*time.Time` field, `pattern` is the
  Go layout Gofi uses to parse the value from requests and to format it in
  responses (default RFC 3339). Leave it out for RFC 3339 timestamps. Use
  `pattern:"2006-01-02"` for dates. For any other layout, also add an
  `example` in that layout so clients see the expected shape: OpenAPI has no
  way to describe a Go layout, so Gofi documents RFC 3339 layouts as
  `format: date-time`, `2006-01-02` as `format: date`, and anything else
  only through an example.
- **TAG-10 (MUST NOT)** Do not rely on `pattern` to validate other fields. On
  a non-time field it is copied into the OpenAPI document as a regular
  expression and is not checked at runtime. Use `validate` rules to enforce
  a format.
- **TAG-11 (SHOULD)** Model an optional value whose zero value is meaningful
  (`0`, `false`, `""`) as a pointer: ``Age *int `json:"age" validate:"gte=18"` ``.
  Rules on a pointer field check the value it points to. A nil pointer
  (field left out or sent as `null`) skips every rule except `required` and
  `present`. Pointer fields bind in every location: body, query, path,
  header and cookie. The same goes for an array's elements: `[]*string` keeps a
  `null` element as nil, and `[]string` rejects it with a 400.
- **TAG-12 (MUST NOT)** Do not rely on `default` in a form or multipart body,
  or on a slice default other than `[]`: both are ignored. `default` fills a
  missing value in the path, query, header, cookie and JSON, as in
  ``Status string `json:"status" validate:"required" default:"success"` ``. That
  includes a pointer, and a `time.Time`, whose default is text in the field's
  layout. In a JSON body, a field sent as `null` counts as missing, so its
  default applies, and an empty JSON body is read as `{}` (a pointer `Body`
  stays nil instead). In a form or multipart body, and in an empty pointer
  `Body`, a default never satisfies `required` or `present`. A default that doesn't parse panics when the route is
  registered.

### Custom specs

A spec tells Gofi how to read and write a type it doesn't know. It names two
types: the one handlers use, and its JSON form. `Decode` and `Encode` convert
between them, and Gofi reads, validates, writes and documents the JSON form.
Specs live with the shared schemas:

```go
// ProjectID identifies a project. A malformed ID never reaches a handler.
type ProjectID string

// ProjectIDSpec reads and writes a ProjectID as text. server.New registers it
// before the routes that use it.
var ProjectIDSpec = gofi.DefineCustomSpec(gofi.SpecDefinition[ProjectID, string]{
	SpecID: "project-id",
	Encode: func(id ProjectID) (string, error) { return string(id), nil },
	Decode: func(text string) (ProjectID, error) {
		if !strings.HasPrefix(text, "prj_") {
			return "", errors.New("project ID must start with prj_")
		}
		return ProjectID(text), nil
	},
})
```

The JSON form can be an object or a list, so a handler can use a domain type
that the API shows differently:

```go
// MoneyJSON is what clients send and receive for a domain.Money.
type MoneyJSON struct {
	Amount   int64  `json:"amount" validate:"required,min=1" description:"Minor units, such as cents." example:"150000"`
	Currency string `json:"currency" validate:"required,oneof=NGN USD"`
}

// MoneySpec reads and writes a domain.Money as an object.
var MoneySpec = gofi.DefineCustomSpec(gofi.SpecDefinition[domain.Money, MoneyJSON]{
	SpecID: "money",
	Encode: func(m domain.Money) (MoneyJSON, error) {
		return MoneyJSON{Amount: m.Minor, Currency: m.Currency}, nil
	},
	Decode: func(in MoneyJSON) (domain.Money, error) {
		return domain.Money{Minor: in.Amount, Currency: in.Currency}, nil
	},
})
```

A field names the spec in its `spec` tag. On a list or map the spec reads each
item:

```go
			Budget     *domain.Money       `json:"budget" spec:"money" description:"What the project may spend. Leave it out for no limit."`
			RelatedIDs []schemas.ProjectID `json:"related_ids" validate:"max=20" spec:"project-id" description:"Projects this one depends on."`
```

- **SPEC-1 (SHOULD)** Use a spec for a vendor, ID or domain type whose JSON form
  differs from its Go form.
- **SPEC-2 (MUST)** Register specs with `RegisterSpec` before the routes that
  use them. A `spec` tag panics when the route is registered if the spec is
  unknown, if the field doesn't hold the spec's type, or if the field is a
  cookie.
- **SPEC-3 (MUST)** Put rules about the JSON form on its own fields, and checks
  that need code in `Decode`. Gofi checks the JSON type first, so `Decode` gets
  a valid value. Its error text reaches the client, so keep internal detail out
  of it.
- **SPEC-4 (MUST)** In a path, query or header, use only a spec whose JSON form
  is a string, number, bool or `time.Time`. Any other panics when the route is
  registered, and a form or multipart body that sends one gets a 400. A JSON
  body takes any spec.
- **SPEC-5 (SHOULD)** Use a pointer, such as `*domain.Money`, for an optional
  value whose JSON form has `required` fields. A response with the zero value
  fails those rules with a 500; a nil pointer is written as `null`.

The [README](README.md#custom-typesspecs) lists every JSON form and what
`Decode` and `Encode` can rely on.

---

## 5. Responses

- **RES-1 (MUST)** Send responses with `c.Send(code, s.<Status>)`, passing the
  whole response block from the bound schema (`s.Ok`, `s.Created`), not its
  `Body`.
- **RES-2 (MUST)** Fill the response by setting fields on `s.<Status>.Body`.
  Either set the payload field (`s.Ok.Body.Data = toProject(p)`) or assign a
  whole body built by a helper (`s.Ok.Body = schemas.NewSuccess(p)`). Both
  keep the compiler checking the response shape. Do not build a separate
  response value and send that.
- **RES-3 (MUST)** The status code passed to `c.Send` matches the schema
  field: `200` with `Ok`, `201` with `Created`, `202` with `Accepted`.
  Write the code as an integer literal.
- **RES-4 (MUST NOT)** Do not use `c.SendString` or `c.SendBytes` in a
  handler that has a schema. They skip response validation and the documented
  contract. They are for error handlers, health probes and similar plumbing.
- **RES-5 (SHOULD)** Fields with a fixed value (`status: "success"`) get a
  `default` tag; Gofi writes it when the field is left empty.

---

## 6. Errors

Gofi's model is simple: handlers and middleware return errors, and one error
handler, registered with `UseErrorHandler`, turns every error into a
response. Which error type or library you use is your decision.
[docs/error-handling.md](docs/error-handling.md) describes the recommended
pattern; the examples in this guide use it.

- **ERR-1 (MUST)** Handlers and middleware report failures by returning an
  error. They do not write error responses themselves.
- **ERR-2 (MUST)** Register exactly one error handler per router with
  `r.UseErrorHandler`. It decides the status, logs, and writes the body
  described by `schemas.ErrBody`. It also receives Gofi's own errors: request
  validation failures, unknown routes (404), and request-read failures
  (413, 431, 408) as `*gofi.HTTPError`.
- **ERR-3 (MUST)** Wrap the error from `ValidateAndBind` in your error type
  before returning it, so it carries the same information as every other
  error your service returns:

  ```go
  s, err := gofi.ValidateAndBind[createProjectSchema](c)
  if err != nil {
  	return apperr.Wrap(1793299514301, apperr.InvalidInput, err)
  }
  ```

- **ERR-4 (SHOULD)** Services with no error type of their own return
  `gofi.NewHTTPError(code, message)`. Gofi's default error handler sends 4xx
  messages to the client and replaces 5xx messages with the status text.
- **ERR-5 (MUST NOT)** Do not put internal error text (database errors, stack
  details) in a response. Only messages meant for clients reach them.

---

## 7. Dependencies

Handlers are package-level variables, so they get their dependencies from the
router's `GlobalStore`. A `deps` package wraps that in a typed interface.

```go
type depsKey struct{}

// Deps is everything the HTTP layer needs from the rest of the service.
type Deps interface {
	Projects() domain.ProjectStore
	APIKeys() domain.APIKeyStore
	Authenticator() domain.Authenticator
}

// Register stores d in the router's GlobalStore. Call it during setup,
// before registering routes.
func Register(r gofi.Router, d Deps) {
	gofi.StoreSet(r.GlobalStore(), depsKey{}, d)
}

// Get returns the registered Deps, or an error if Register was never called.
func Get(c gofi.Context) (Deps, error) {
	v, ok := gofi.StoreGet(c.GlobalStore(), depsKey{})
	if !ok {
		return nil, errors.New("deps: not registered; call deps.Register(r, d) during setup")
	}
	d, ok := v.(Deps)
	if !ok {
		return nil, errors.New("deps: stored value does not implement Deps")
	}
	return d, nil
}

// MustGet returns the registered Deps and panics if Register was never
// called. A missing registration is a wiring bug, not a request error.
func MustGet(c gofi.Context) Deps {
	d, err := Get(c)
	if err != nil {
		panic(err)
	}
	return d
}
```

The concrete implementation (`deps.AppDeps` in the reference service) is a
struct built in `main` and in the test harness.

- **DEP-1 (MUST)** Handlers get dependencies with `deps.MustGet(c)`. `Get` is
  for code that can carry on without them.
- **DEP-2 (MUST)** `Deps` is an interface of accessor methods, one per
  dependency, returning interfaces where the dependency has more than one
  implementation (real and fake).
- **DEP-3 (MUST)** Call `deps.Register` once, while building the router,
  before any route is registered.
- **DEP-4 (MUST)** Store keys are unexported empty struct types
  (`type depsKey struct{}`) used with `gofi.StoreSet` and `gofi.StoreGet`.
  Do not use string keys or the deprecated `Set`/`Get` store methods.
- **DEP-5 (MUST NOT)** Do not write to `GlobalStore` after the server starts.
  It is not locked; writes during serving are data races. Per-request values
  go in `c.DataStore()` (see [section 9](#9-middleware)).

---

## 8. Routes

```go
// RegisterAPIRoutes registers the public health route and the product API
// under /api/v1, where every route requires a bearer token.
func RegisterAPIRoutes(r gofi.Router, d deps.Deps) {
	r.Get("/health", health.GetHealthHandler)

	r.Route("/api/v1", func(r gofi.Router) {
		r.Use(middleware.Authenticate(d.Authenticator()))

		r.Post("/projects", projects.CreateProjectHandler)
		r.Get("/projects/:project_id", projects.GetProjectHandler)

		r.Post("/projects/:project_id/api-keys", apikeys.CreateAPIKeyHandler)
	})
}
```

- **RTE-1 (MUST)** All route registration lives in the `routes` package, in
  functions named `Register<Area>Routes(r gofi.Router, d deps.Deps)`, one per
  area (`RegisterAPIRoutes`, `RegisterAdminRoutes`). Handler packages never
  register their own routes.
- **RTE-2 (MUST)** Group routes that share a prefix with `r.Route(prefix, ...)`
  and call `r.Use` at the top of the block, before its routes. `Use` only
  applies to routes registered after it.
- **RTE-3 (SHOULD)** When routes under one prefix need different middleware
  (read scope vs write scope), write a separate `r.Route` block with the same
  prefix for each middleware stack, rather than wrapping single routes with
  `r.With`.
- **RTE-4 (MUST)** Register everything (routes, middleware, validators, body
  parsers, docs) before the server starts. Starting the server seals the
  router; later registration panics.
- **RTE-5 (MUST)** Use Gofi's pattern syntax: `:name` for one segment,
  `*name` for the rest of the path. Static segments win over parameters, and
  parameters win over catch-alls, whatever the registration order.
- **RTE-6 (MUST)** Use `:` and `*` only as the first character of a segment.
  A `:` or `*` anywhere starts a parameter that runs to the next `/`, so
  `/events:batch` is a parameter route that also matches `/eventsfoo`. Gofi
  has no literal `:`; write custom actions as their own segment
  (`/events/batch`). See [docs/routing.md](docs/routing.md).
- **RTE-7 (SHOULD)** Separate groups of related routes with a blank line, and
  comment a route block when its middleware is not obvious from the code.

---

## 9. Middleware

Middleware has the same signature as a handler and calls `c.Next()` to run
the rest of the chain.

Middleware passes values on in one of two places, depending on who reads
them. A value only HTTP-layer code reads goes in `c.DataStore()`:

```go
type requestIDKey struct{}

// RequestID reads X-Request-ID or generates one, stores it for later
// middleware and handlers, and echoes it on the response.
func RequestID(c gofi.Context) error {
	rid := c.HeaderVal("x-request-id")
	if rid == "" || len(rid) > 128 {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		rid = hex.EncodeToString(b)
	}
	gofi.StoreSet(c.DataStore(), requestIDKey{}, rid)
	c.Writer().Header().Set("X-Request-ID", rid)
	return c.Next()
}

// GetRequestID returns the ID set by RequestID, or "" if it did not run.
func GetRequestID(c gofi.Context) string {
	v, _ := gofi.StoreGet(c.DataStore(), requestIDKey{})
	rid, _ := v.(string)
	return rid
}
```

A value domain code needs (the caller, the tenant, a trace span) goes on the
request context, because domain code receives `c.Context()`, never the
`gofi.Context` (HND-7):

```go
// Authenticate verifies the bearer token and attaches the caller to the
// request context, where handlers and domain code read it with
// domain.PrincipalFrom.
func Authenticate(authn domain.Authenticator) gofi.MiddlewareFunc {
	return func(c gofi.Context) error {
		token, ok := strings.CutPrefix(c.HeaderVal("authorization"), "Bearer ")
		if !ok || token == "" {
			return apperr.New(1793299514201, apperr.Unauthorized, "missing bearer token")
		}
		p, err := authn.Authenticate(c.Context(), token)
		if err != nil {
			return apperr.Wrap(1793299514202, apperr.Unauthorized, err).WithMsg("invalid bearer token")
		}
		if err := gofi.SetRequestContext(c, domain.WithPrincipal(c.Context(), p)); err != nil {
			return apperr.Wrap(1793299514203, apperr.Internal, err)
		}
		return c.Next()
	}
}
```

The domain package owns the key and its accessors:

```go
type principalKey struct{}

// WithPrincipal returns ctx carrying the authenticated caller.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the caller stored by WithPrincipal.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
```

### Where middleware lives

- **MDW-1 (SHOULD)** In a small service, write middleware as unexported
  functions in the routes file and mount them in one `r.Use` call:

  ```go
  func RegisterRoutes(r gofi.Router, d deps.Deps) {
  	r.Use(
  		requestLogger,
  		requireJSON,
  	)

  	r.Post("/projects", projects.CreateProjectHandler)
  	r.Get("/projects/:project_id", projects.GetProjectHandler)
  }
  ```

- **MDW-2 (SHOULD)** Once a service has several middleware, or middleware
  that needs its own tests, move them into `internal/http/middleware`, one
  file per middleware, and mount them with one `r.Use` call per line.

### Writing middleware

- **MDW-3 (MUST)** A middleware that needs dependencies is a constructor that
  takes them and returns `gofi.MiddlewareFunc` (`Authenticate(authn)`). One
  that needs none is a plain function (`RequestID`).
- **MDW-4 (MUST)** A value that only HTTP-layer code reads (request ID,
  parsed headers) goes in `c.DataStore()` under an unexported empty struct
  key, with an exported getter in the same file (`GetRequestID`). Callers
  never touch the key.
- **MDW-11 (MUST)** A value that domain code reads goes on the request
  context: derive it from `c.Context()` and install it with
  `gofi.SetRequestContext` before calling `c.Next()` (CTX-5).
- **MDW-5 (MUST)** Middleware reports failures by returning an error, like a
  handler. To stop the chain, return without calling `c.Next()`.
- **MDW-6 (MUST)** Return the error from `c.Next()` unchanged unless the
  middleware's job is to change it.

### Mounting middleware

- **MDW-7 (MUST)** Mount middleware that applies to every route in
  `server.New`. Mount middleware for a group of routes inside that group's
  `r.Route` block in the `routes` package.
- **MDW-8 (SHOULD)** Mount global middleware in this order: `gofimw.Recover()`,
  request ID, security headers and CORS, logging. Authentication and
  authorization go on route groups.
- **MDW-9 (MUST)** Check the error from middleware constructors that return
  one (Gofi's `CORS`, `CSRF`, `Cache`, `Timeout`, `RateLimit`,
  `ConcurrencyLimit`, `ContextTimeout`), and fail server setup if it is set.
- **MDW-10 (SHOULD)** Import Gofi's middleware package as `gofimw` so it does
  not clash with your own `middleware` package.

---

## 10. Server setup and lifecycle

The `server` package builds the router in one function, in a fixed order.

```go
// New builds the router: limits, specs, dependencies, global middleware, error
// handler, routes and docs, in that order.
func New(args Args) (*Server, error) {
	cors, err := gofimw.CORS(gofimw.CORSConfig{
		AllowOrigins: args.CORSOrigins,
		AllowHeaders: "authorization, content-type",
	})
	if err != nil {
		return nil, err
	}

	r := gofi.NewRouter()
	r.Configure(gofi.Config{
		BodyLimit:      4 << 20,
		ReadTimeout:    30 * time.Second,
		WriteTimeout:   60 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxConnections: 5000,
	})
	r.RegisterSpec(schemas.ProjectIDSpec, schemas.MoneySpec)
	deps.Register(r, args.Deps)

	r.Use(gofimw.Recover())
	r.Use(middleware.RequestID)
	r.Use(cors)
	r.UseErrorHandler(middleware.ErrorHandler(args.Log))

	routes.RegisterAPIRoutes(r, args.Deps)

	if err := gofi.ServeDocs(r, DocsOptions()); err != nil {
		return nil, err
	}
	return &Server{router: r, addr: args.Addr}, nil
}

// Start serves until Shutdown is called.
func (s *Server) Start() error { return s.router.Listen(s.addr) }

// Shutdown stops accepting connections and waits for in-flight requests
// until ctx is done.
func (s *Server) Shutdown(ctx context.Context) error { return s.router.ShutdownWithContext(ctx) }

// Router returns the router, for tests (Router().Test) and the spec export tool.
func (s *Server) Router() gofi.Router { return s.router }
```

`main` builds the dependencies, starts the server, and shuts it down on a
signal:

```go
	go func() {
		if err := srv.Start(); err != nil {
			log.Error("server stopped", "error", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Error("shutdown failed", "error", err)
	}
```

- **SRV-1 (MUST)** Build the router in `server.New(Args) (*Server, error)` in
  this order: `gofi.NewRouter`, `Configure`, `RegisterSpec` (if needed),
  `deps.Register`, global `Use`, `UseErrorHandler`, `Register<Area>Routes`,
  docs.
- **SRV-2 (MUST)** One router per binary, built once. Tests and the spec
  export tool build it through the same `server.New`.
- **SRV-3 (MUST)** Start with `Listen` (or `ListenTLS`/`ListenTLSMutual`) and
  stop through the router, with `ShutdownWithContext` and a timeout. Do not use
  `gofi.ListenAndServe`.
- **SRV-4 (SHOULD)** Use `gofi.NewFasthttpServer` only for settings `Config`
  doesn't have, such as `ReadBufferSize` or `MaxRequestsPerConn`. The router and
  the server are then one: `r.Listen` starts that server, and
  `r.ShutdownWithContext` stops it, however it started. A `Config.BodyLimit`
  above `ServerOptions.MaxRequestBodySize` makes `Listen` return an error. With
  `Handler()` you run the server yourself, so you own its limits and shutdown.
- **SRV-5 (MUST)** Set `BodyLimit`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`
  and `MaxConnections` with `r.Configure` in `server.New`, sized to the service's
  traffic. Without them, any client can hold a connection open indefinitely.
  - `ReadTimeout` bounds reading a request, and also closes a connection that
    never sends one. `IdleTimeout` only starts after the first request, so it
    doesn't replace `ReadTimeout`.
  - `WriteTimeout` bounds a whole response, including a stream: a response still
    being written when it runs out is cut off. Set it above your slowest download
    or stream. WebSocket sessions have their own timeouts and aren't affected.
  - Keep `MaxConnections` below the process's open-file limit. Above it, the
    server answers 503.
  - `MaxConnsPerIP` is optional. Behind a proxy, every client shares the proxy's
    IP, so don't set it there.

---

## 11. Testing

Handler tests send real requests through the real router, built by a test
harness with in-memory or fake dependencies.

```go
func TestGetProjectHandler_OtherOwner_Returns404(t *testing.T) {
	h := testharness.New(t)
	project, err := h.Deps.ProjectStore.Create(context.Background(), domain.Project{Name: "Payments", OwnerID: "alice"})
	require.NoError(t, err)

	resp, err := h.Test(gofi.TestOptions{
		Method:  "GET",
		Path:    "/api/v1/projects/:project_id",
		Paths:   map[string]string{"project_id": project.ID},
		Headers: testharness.AuthHeaders("token-bob"),
	})
	require.NoError(t, err)
	require.Equal(t, 404, resp.Code(), resp.BodyString())

	var out schemas.ErrBody
	require.NoError(t, resp.BindBody(&out))
	assert.Equal(t, "project not found", out.Message)
	assert.Equal(t, int64(1793299514312), out.ErrorID)
}
```

- **TST-1 (MUST)** Each operation file has a matching `_test.go` file in an
  external test package (`package projects_test`).
- **TST-2 (MUST)** Test handlers through the full router with
  `Router.Test(gofi.TestOptions{...})`, using a router built by
  `server.New`. Tests then cover routing, middleware, validation, the handler
  and the error handler together.
- **TST-3 (MUST)** Build that router in a `testharness` package with
  `New(t *testing.T)`, which supplies test dependencies and returns an
  isolated copy of the service per test.
- **TST-4 (SHOULD)** Pass the route pattern as `Path` and the parameter
  values in `Paths`, so the test names the route it exercises.
- **TST-5 (MUST)** Assert the status first, with the body as the failure
  message: `require.Equal(t, 201, resp.Code(), resp.BodyString())`. Then
  decode the body into the `schemas` types with `resp.BindBody` and assert
  fields.
- **TST-6 (SHOULD)** Name tests `Test<Handler>_<Scenario>`, for example
  `TestCreateProjectHandler_InvalidName_Returns400`. Cover the success path,
  each documented error, and authentication.
- **TST-7 (SHOULD)** Use `Router.Inject` only to test a schema or handler in
  isolation from routing and middleware.
- **TST-8 (MUST NOT)** Do not start a listener or use `net/http/httptest` to
  test handlers.

---

## 12. OpenAPI documentation

Gofi builds the OpenAPI document from your route schemas, each handler's
`Info`, and `DocsOptions`. Everything about the document is declared in those
three places; routing and middleware never carry documentation.

### Route information

- **DOC-1 (MUST)** Every handler's `Info` has exactly one tag, the lowercase
  kebab-case tag its package is named after, and a `Description`.
  `Summary` and `OperationId` are optional.
- **DOC-2 (SHOULD)** Write `Description` for API consumers: what the route
  does, who may call it, and any non-obvious behavior ("a project owned by
  someone else answers 404").

### Security

OpenAPI ignores a header parameter named `Authorization`, so the
`schemas.AuthHeader` block in a route schema validates the header at runtime
but documents nothing about authentication. Docs UIs show an "Authorize"
button, and code generators add credentials to clients, only from security
schemes and requirements:

```go
// DocsOptions describes the API for the docs UI and the spec export tool.
// Every route requires BearerAuth unless its Info.Security says otherwise.
func DocsOptions() gofi.DocsOptions {
	return gofi.DocsOptions{
		Info: gofi.DocsInfoOptions{Title: "Projects API", Version: "1.0.0"},
		SecuritySchemes: map[string]any{
			"BearerAuth": fluid.BearerAuth(
				fluid.WithBearerFormat(""),
				fluid.WithSecurityDescription("Opaque access token issued to the caller."),
			),
		},
		Security: []gofi.SecurityRequirement{{"BearerAuth": nil}},
		Views: []gofi.DocsView{
			{RoutePrefix: "/docs", Template: gofi.StopLight()},
		},
	}
}
```

A route that needs no credentials says so in its own `Info`:

```go
// GetHealthHandler reports that the service is up.
var GetHealthHandler = gofi.DefineHandler(gofi.RouteOptions{
	Info: gofi.Info{
		Tags:        []string{"health"},
		Description: "Reports that the service is up. Needs no credentials.",
		Security:    gofi.NoSecurity,
	},
```

- **SEC-1 (MUST)** A router whose routes require credentials declares every
  scheme in `DocsOptions.SecuritySchemes`, built with `fluid`
  (`fluid.BearerAuth`, `fluid.APIKeyAuth`, `fluid.BasicAuth`,
  `fluid.OAuth2Auth`, `fluid.OpenIDConnectAuth`).
- **SEC-2 (MUST)** Set `DocsOptions.Security` to the requirement most routes
  have, so routes inherit it without repeating it.
- **SEC-3 (MUST)** Set `Info.Security` only on routes that differ from the
  default: `gofi.NoSecurity` for public routes (login, health, signup), or a
  different requirement such as `[]gofi.SecurityRequirement{{"AdminAuth":
  nil}}`. Do not write an empty slice literal for public routes; use
  `gofi.NoSecurity`.
- **SEC-4 (MUST)** Keep the documented security in step with the auth
  middleware: a route behind `Authenticate` must not be documented as public,
  and a public route must say `gofi.NoSecurity`. Cover both in the route's
  tests (TST-6).
- **SEC-5 (SHOULD)** `fluid.BearerAuth` documents a JWT by default. For
  opaque tokens or API keys, clear it with `fluid.WithBearerFormat("")`, and
  always add `fluid.WithSecurityDescription`.

`gofi.ServeDocs` returns an error if any requirement names a scheme that is
not declared, so a typo cannot publish a broken document.

### What Gofi generates from your rules

You do not write these by hand; knowing them helps you read the document.

- `min`/`max` (and `gte`/`lte`) become `minimum`/`maximum` on numbers,
  `minLength`/`maxLength` on strings, `minItems`/`maxItems` on slices, and
  `minProperties`/`maxProperties` on maps, matching what the rules check at
  runtime.
- Path parameters `:name` and `*name` are written as `{name}`.
- Request and response bodies are documented as `application/json` unless
  the schema declares another content type.
- A `json.RawMessage` or `any` body is documented as free-form JSON; give the
  `Body` field a `description` to say what it holds.
- `time.Time` fields are documented from their layout (TAG-9).
- A pointer field is `nullable`, unless `required` or `present` rejects null. A
  param or header can be left out but can't be null, so it never is.
- `float64` is `format: double` and `float32` is `format: float`. `json.Number`
  is `type: number`.

### Reusable components with fluid

[`fluid`](docs/fluid-components.md) builds OpenAPI component objects with
type-checked builders instead of `map[string]any`.

- **FLD-1 (MUST)** Build every security scheme with `fluid`.
- **FLD-2 (SHOULD)** Use `DocsView.Components.Schemas` with `fluid` schemas
  only for documentation Gofi cannot generate from route schemas, such as a
  shared model described in prose for clients. Do not hand-write schemas for
  types your route schemas already describe; Gofi generates those and keeps
  them in step with the code.
- **FLD-3 (SHOULD)** Declare schemes once in `DocsOptions.SecuritySchemes`.
  Use a view's `Components.SecuritySchemes` only when one docs view needs a
  scheme the others do not.

### Serving and exporting

- **DOC-3 (SHOULD)** Serve the docs UI from `server.New` with
  `gofi.ServeDocs`, check its error, and keep the `DocsOptions` in one
  function so the export tool uses the same options.
- **DOC-4 (SHOULD)** Provide a command (`cmd/openapi`) that builds the server
  through `server.New` with dependencies that do no I/O and writes
  `gofi.OpenAPISpec(srv.Router(), server.DocsOptions())`. Commit its output if
  clients generate code from it.
- **DOC-5 (MUST NOT)** Do not post-process the generated document to fix it
  up. If Gofi's output is wrong, fix Gofi.

---

## 13. Context and goroutines

Gofi reuses its `Context` objects. One is valid only until the handler
returns.

- **CTX-1 (MUST)** Pass `c.Context()` to anything that takes a
  `context.Context` (database calls, HTTP clients). It is cancelled when the
  request finishes or the server shuts down, not when the client disconnects.
- **CTX-2 (MUST NOT)** Do not use `c.Request().Context()`. It returns the raw
  fasthttp request, not the request's `context.Context`. When you genuinely
  need fasthttp itself (the peer address, the raw response), call
  `c.Request().FastHTTPContext()`, which says so. For the client IP, use
  `gofi.ClientIP(c)`, and for the response status after `c.Next()`, use
  `gofi.ResponseStatus(c)`.
- **CTX-3 (MUST)** Before starting a goroutine that uses request data, call
  `c.Copy()` and give the goroutine the copy. Its `Context()` is
  `context.Background()`: not cancelled when the request ends, and carrying
  none of the request's context values.
- **CTX-4 (MUST NOT)** Do not keep a `gofi.Context` after the handler
  returns, store it in a struct, or send it on a channel.
- **CTX-5 (MUST)** To pass a value to code that reads it from a
  `context.Context`, derive a context from `c.Context()` and install it with
  `gofi.SetRequestContext(c, ctx)`. Every later `c.Context()` call in the
  request, in middleware and handlers, returns it. The package that owns the
  value owns the key and provides `With<Value>`/`<Value>From` functions
  (`domain.WithPrincipal`, `domain.PrincipalFrom`). The error handler sees the
  value too, even when it was set after `ContextTimeout`.
- **CTX-6 (MUST NOT)** Do not store values on the fasthttp request
  (`SetUserValue` on `c.Request().Context()` or `FastHTTPContext()`).
  `c.Context()` does not see them. Releases up to v0.8.11 did, so code that
  relies on it breaks on upgrade.
- **CTX-7 (MUST)** A goroutine that needs the request's context values but
  must outlive the request gets `context.WithoutCancel(c.Context())`, taken
  before the handler returns. It keeps the values and drops the
  cancellation.

---

## 14. Streaming and WebSockets

The handler rules (section 2) apply to both.

- **STR-1 (MUST)** Server-sent events use `c.SendStream(code, s.<Status>, fn)`
  with a response block that declares `content-type: text/event-stream`.
  Return every write and flush error from the callback. Use
  `gofi.SendStreamWithOptions` when the stream needs a size or time limit.
  `WriteTimeout` ends the whole stream, so set it above the longest one (SRV-5).
- **STR-2 (MUST)** WebSocket routes are defined with
  `websocket.DefineWebSocket` and declare the handshake in `Schema.Request`
  and the messages in `Schema.WebSocket`. See
  [docs/websockets.md](docs/websockets.md).
- **STR-3 (SHOULD)** Use streaming when only the server sends; use WebSockets
  when both sides send at any time.

---

## 15. Habits from other frameworks

Gofi looks like chi, Fiber and Echo in places. These habits do not carry
over:

| Habit | In Gofi |
| --- | --- |
| `c.JSON(200, v)`, `c.Status(200).JSON(v)` | `s.Ok.Body.Data = v` then `c.Send(200, s.Ok)` |
| `c.ShouldBindJSON(&v)`, `c.BodyParser(&v)`, `c.Bind(&v)` | `gofi.ValidateAndBind[schema](c)` |
| `c.Param("id")` in a handler | `s.Request.Path.ID` |
| `/users/{id}` | `/users/:id` |
| `http.Handler`, `ServeHTTP`, `httptest.NewRecorder` | Not available; test with `Router.Test` |
| `dive`, `keys`, `required_if`, `excluded_with` | Not Gofi rules; registration panics (TAG-6). Nested structs are validated through their own tags |
| `r.GET`, `r.POST` | `r.Get`, `r.Post` |
| `gofi.New()` | `gofi.NewRouter()` |
| `c.Request().Context()` | `c.Context()` |
| `c.Locals(k, v)`, `c.Set(k, v)`, `ctx.SetUserValue(k, v)` | `gofi.SetRequestContext` for values domain code reads; `gofi.StoreSet(c.DataStore(), ...)` for HTTP-layer values |
| Writing an error response in the handler | Return the error (ERR-1) |
| Handler struct with dependencies as fields | Package-level handler variable and `deps.MustGet(c)` |

---

## 16. Checklist for a new endpoint

1. Pick the tag. Find or create `internal/http/handlers/<package>`.
2. Create `<operation>.go` with `<Operation>Handler` and `<operation>Schema`.
3. Declare `Request` blocks, the success response, and `Err schemas.ErrSchema`.
4. Write the handler: bind, wrap the validation error, get deps, work, fill
   `s.<Status>.Body`, `c.Send`.
5. Give every returned error a new error ID (see the error-handling doc).
6. Register the route in the right `r.Route` block in `routes`. If it needs
   no credentials, set `Info.Security: gofi.NoSecurity`.
7. Write `<operation>_test.go`: success, each documented error, auth.
8. Run `go test ./...` and regenerate the OpenAPI document if it is committed.

---

## 17. Using this guide with coding agents

This guide ships inside the Gofi module, so the copy in your module cache
always matches the Gofi version in your `go.mod`. Paste this into your
service's `AGENTS.md` (and `CLAUDE.md`, or add `@AGENTS.md` to it):

```markdown
## Gofi

This service uses the Gofi router (github.com/michaelolof/gofi). Before
writing or changing any code that imports Gofi, read the guide for the
version in go.mod:

    $(go env GOMODCACHE)/github.com/michaelolof/gofi@<version>/GUIDELINES.md

and the error-handling pattern next to it in docs/error-handling.md.

Rules that are easy to get wrong:
- One operation per file; handler = exported `var <Operation>Handler = gofi.DefineHandler(...)`
  with its unexported `<operation>Schema` directly below.
- First statement: `s, err := gofi.ValidateAndBind[<schema>](c)`; wrap and return the error.
- Read input from `s.Request.*`; respond with `c.Send(<code>, s.<Status>)` after filling `s.<Status>.Body`.
- Every schema declares `Err schemas.ErrSchema`.
- Return errors; never write error responses in handlers.
- Dependencies via `deps.MustGet(c)`; pass `c.Context()` to domain code.
- Values for domain code go on the context: `gofi.SetRequestContext(c, domain.WithX(c.Context(), x))`; never `c.Request().Context()` or `SetUserValue`.
- Path params are `:name`. Only Gofi validate rules (no `dive`, `required_if`); `omitempty` never with `required`.
- Document auth in `DocsOptions.SecuritySchemes`/`Security`; public routes set `Info.Security: gofi.NoSecurity`.
- Test through the full router with `Router.Test`, from an external `_test` package.
```
