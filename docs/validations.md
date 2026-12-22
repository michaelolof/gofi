# Schema Validations

Gofi provides powerful, struct-tag based validation for your request schemas. It uses an internal validation engine largely compatible with standard ecosystem validators.

## How it Works

Validation rules are defined using the `validate` struct tag. Multiple rules can be separated by commas.

```go
type User struct {
    Name  string `validate:"required,min=2,max=50"`
    Email string `validate:"required,email"`
    Age   int    `validate:"gte=18"`
}
```

When you call `gofi.ValidateAndBind[T](c)`, Gofi validates the input data against these rules. If validation fails, it returns a structured error detailing which fields failed and why.

## Result lifetime

The `*T` returned by `gofi.ValidateAndBind` belongs to the caller. Each call allocates a new struct, Gofi never reuses it for another request, and bound path parameters are copied into it. You can hand the pointer to a goroutine, queue or cache.

Values read directly from the context are different: `c.Param(name)` returns a view into the request buffer that is only valid until the handler returns (see [Parameter value lifetime](routing.md#parameter-value-lifetime)). For background work that needs the request itself, use `gofi.SnapshotRequest(c, gofi.SnapshotOptions{})`, which returns an immutable copy of the method, path, query, headers, parameters and, optionally, a bounded copy of the body.

## Validation Only (No Binding)

If you only want to validate the request without binding the data to a struct (for example, if you want to inspect `c.Request()` manually afterwards), you can use `gofi.Validate(c)`.

```go
func(c gofi.Context) error {
    // Validates request against the route schema but does not return the binded struct.
    if err := gofi.Validate(c); err != nil {
        return err
    }

    // Access raw request data manually
    name := c.Request().URL.Query().Get("name")
    // ...
    return nil
}
```

## Selective Validation

Selective validation allows you to validate specific components of the request (e.g., Header, Query, Path) without processing the entire request. This is useful for performance optimization.

```go
// Validate only Headers and Query
if err := gofi.Validate(c, gofi.Header, gofi.Query); err != nil {
    return err
}
```

## Selective Validation and Binding

Selective validation and binding enables you to validate and bind only specific components of the request to your schema.

```go
// Validate and Bind only Body and Cookies
s, err := gofi.ValidateAndBind[UserSchema](c, gofi.Body, gofi.Cookie)
if err != nil {
    return err
}
```

Only the parts you name are validated. Headers, queries, paths and cookies you
leave out are neither validated nor bound. The body is the exception: when you
leave out `gofi.Body`, `ValidateAndBind` still decodes the request body into the
result, but runs none of its `validate` rules, so a body field can arrive empty
or invalid. A body that fails to decode is skipped without an error. Name
`gofi.Body` whenever the handler relies on body fields. `gofi.Validate` without
`gofi.Body` doesn't read the body at all.

## Supported Validators

Here is the complete list of supported validation tags in Gofi.

Only these rules, `omitempty`, and custom rules you register are accepted. A
rule Gofi does not know (a typo, or a rule borrowed from another validator
such as `dive` or `required_if`) makes route registration panic with the rule
and field name, so a misspelled rule can never silently validate nothing.
A built-in rule treats a named type like `type Status string` as its plain type;
a custom rule receives the value as it is.
The same applies to WebSocket message types declared in `Schema.WebSocket`,
which also accept your custom rules.

`validators.Validate` knows only the built-in rules and returns an
`unknown validation rule` error for anything else; use
`validators.ValidateWith` to include custom rules.

### Comparison & Length
| Tag | Description | Example |
| :--- | :--- | :--- |
| **`required`** | Field must be present AND non-zero (rejects `0`, `false`, `""`, `[]`, `{}`). | `validate:"required"` |
| **`present`** | Field must be present. Zero-values (`0`, `false`, `""`, `[]`) are allowed. Equivalent to `required,allow_zero`. | `validate:"present"` |
| **`allow_zero`** | Modifier for `required`. Relaxes the zero-value check so that `required,allow_zero` behaves like `present`. | `validate:"required,allow_zero"` |
| **`not_empty`** | Field must not be empty (strings, slices, maps). | `validate:"not_empty"` |
| **`len`** | Exact length (string/array/slice) or value (number). | `validate:"len=5"` |
| **`min`** | Minimum length (string/array/slice), number of entries (map) or value (number). | `validate:"min=5"` |
| **`max`** | Maximum length (string/array/slice), number of entries (map) or value (number). | `validate:"max=10"` |
| **`eq`** | Equals. A string must equal the parameter exactly (case-sensitive), a number must equal its value, and a slice, array or map must have that many elements. To check a string's length, use `len`. | `validate:"eq=admin"`, `validate:"eq=10"` |
| **`ne`** | Not equal: the same comparison as `eq`, inverted. | `validate:"ne=root"`, `validate:"ne=0"` |
| **`gt`** | Greater Than (>). | `validate:"gt=10"` |
| **`lt`** | Less Than (<). | `validate:"lt=10"` |
| **`gte`** | Greater Than or Equal (>=). | `validate:"gte=10"` |
| **`lte`** | Less Than or Equal (<=). | `validate:"lte=10"` |
| **`oneof`** | Value must be one of the specified options (space separated). On a number or bool field the options are read as that type, so `oneof=1 2 3` works on an `int`; an option that isn't a number of the field's type, such as `oneof=1 2 300` on an `int8` or `oneof=NaN` on a `float64`, panics when the route is registered. An empty or zero value passes; add `required` to reject it. | `validate:"oneof=red green blue"` |

`len`, `min`, `max`, `gt`, `lt`, `gte` and `lte` take one finite number. Anything else, `NaN` and
`Inf` included, panics when the route is registered; called through `validators.Validate`, such a
rule fails every value.

### String & Text Content
| Tag | Description |
| :--- | :--- |
| **`alpha`** | Alpha characters only. |
| **`alphanum`** | Alpha-numeric characters. |
| **`alphaunicode`** | Alpha unicode characters. |
| **`alphaunicodenum`** | Alpha-numeric unicode characters. |
| **`numeric`** | Numeric characters only. |
| **`number`** | Must be a valid number. |
| **`hexadecimal`** | Must be a valid hexadecimal string. |
| **`ascii`** | ASCII characters only. |
| **`printascii`** | Printable ASCII characters. |
| **`multibyte`** | Contains multi-byte characters. |
| **`lowercase`** | Must be lowercase. |
| **`uppercase`** | Must be uppercase. |
| **`contains`** | Must contain substring. |
| **`containsany`** | Must contain at least one of the characters in the param. |
| **`containsrune`** | Must contain the rune, given as one character: `containsrune=@`. |
| **`excludes`** | Must not contain substring. |
| **`excludesall`** | Must not contain any of the characters. |
| **`excludesrune`** | Must not contain the rune, given as one character: `excludesrune=@`. |
| **`startswith`** | Must start with substring. |
| **`endswith`** | Must end with substring. |

### Format & Encoding
| Tag | Description |
| :--- | :--- |
| **`email`** | Valid email address. |
| **`json`** | Valid JSON string. |
| **`jwt`** | Valid JWT string. |
| **`base32`** | Valid Base32 string. |
| **`base64`** | Valid Base64 string. |
| **`base64url`** | Valid Base64 URL safe string. |
| **`base64rawurl`** | Valid Base64 Raw URL string. |
| **`html`** | Valid HTML tags. |
| **`html_encoded`** | Valid HTML encoded string. |
| **`url_encoded`** | Valid URL encoded string. |
| **`datauri`** | Valid Data URI Scheme. |
| **`semver`** | Valid Semantic Versioning 2.0.0. |

### Network & IP
| Tag | Description |
| :--- | :--- |
| **`ip`** | Valid IP address (v4 or v6). |
| **`ipv4`** | Valid IPv4 address. |
| **`ipv6`** | Valid IPv6 address. |
| **`ip_addr`** | Resolvable IP address. |
| **`ip4_addr`** | Resolvable IPv4 address. |
| **`ip6_addr`** | Resolvable IPv6 address. |
| **`cidr`** | Valid CIDR notation. |
| **`cidrv4`** | Valid IPv4 CIDR notation. |
| **`cidrv6`** | Valid IPv6 CIDR notation. |
| **`mac`** | Valid MAC address. |
| **`hostname`** | Valid hostname (RFC 952): dot-separated labels that start with a letter, such as `localhost` or `api.example.com`. |
| **`hostname_rfc1123`**| Valid Hostname (RFC 1123). |
| **`hostname_port`** | Valid Hostname and Port. |
| **`fqdn`** | Full Qualified Domain Name. |
| **`tcp_addr`** | Resolvable TCP address: an IPv4 or IPv6 address with a port, such as `127.0.0.1:80` or `[::1]:80`. |
| **`tcp4_addr`** | Resolvable TCP4 address. |
| **`tcp6_addr`** | Resolvable TCP6 address. |
| **`udp_addr`** | Resolvable UDP address: an IPv4 or IPv6 address with a port. |
| **`udp4_addr`** | Resolvable UDP4 address. |
| **`udp6_addr`** | Resolvable UDP6 address. |
| **`unix_addr`** | Resolvable Unix address. |
| **`uri`** | Valid URI. |
| **`url`** | Absolute URL with any scheme, including `javascript:`, `mailto:` and `file:` URLs. |
| **`http_url`** | Absolute `http` or `https` URL with a host. |
| **`fileUrl`** | Valid File URL. |
| **`urn_rfc2141`** | Valid URN (RFC 2141). |

> **Security:** `url` accepts `javascript:alert(1)` and `file:///etc/passwd`.
> For a link you render, a redirect target or a URL your server fetches, use
> `http_url`, which accepts only `http` and `https` URLs with a host.

### Identifiers
| Tag | Description |
| :--- | :--- |
| **`uuid`** / **`uuid4`** | Valid UUID (v4). |
| **`uuid3`** | Valid UUID (v3). |
| **`uuid5`** | Valid UUID (v5). |
| **`uuid_rfc4122`** | Valid UUID (RFC 4122). |
| **`ulid`** | Valid ULID. |
| **`ssn`** | Valid Social Security Number (US). |
| **`bic`** | Valid Business Identifier Code (SWIFT). |
| **`ein`** | Valid Employer Identification Number. |
| **`cve`** | Valid Common Vulnerabilities and Exposures ID. |
| **`isbn10`** | Valid ISBN 10. |
| **`isbn13`** | Valid ISBN 13. |
| **`issn`** | Valid ISSN. |

### Cryptography & Hashing
| Tag | Description |
| :--- | :--- |
| **`md4`** | Valid MD4 hash. |
| **`md5`** | Valid MD5 hash. |
| **`sha256`** | Valid SHA256 hash. |
| **`sha384`** | Valid SHA384 hash. |
| **`sha512`** | Valid SHA512 hash. |
| **`ripemd128`** | Valid RIPE MD128 hash. |
| **`ripemd160`** | Valid RIPE MD160 hash. |
| **`tiger128`** | Valid Tiger128 hash. |
| **`tiger160`** | Valid Tiger160 hash. |
| **`tiger192`** | Valid Tiger192 hash. |

### Time & Date
| Tag | Description |
| :--- | :--- |
| **`datetime`** | Parses as valid datatime. |
| **`timezone`** | Valid timezone. |
| **`cron`** | Valid cron expression: 5 to 7 fields of numbers, `*`, lists (`1,15`), ranges (`1-5`) and steps (`*/5`), or a descriptor such as `@daily` or `@every 1h`. The whole value must be the expression. |

### File System
| Tag | Description |
| :--- | :--- |
| **`file`** | Path of an existing file (not a directory) on the machine running the check. |
| **`dir`** | Path of an existing directory on the machine running the check. |
| **`filepath`** | Valid file path characters. |

> **Security:** `file` and `dir` look the path up on your server's filesystem.
> Use them only on trusted, local input, such as configuration checked with
> `validators.ValidateStruct`. Never put them on request or WebSocket fields:
> whether a client's path passes tells the client whether it exists on your
> server. Their errors never include the path or the operating system's error,
> and a missing path fails with the same error as a path of the wrong type.

### Color
- `hexcolor` - Valid Hex color
- `rgb` - Valid RGB color
- `rgba` - Valid RGBA color
- `hsl` - Valid HSL color
- `hsla` - Valid HSLA color

### Finance
- `credit_card` - Valid credit card number
- `btc_addr` - Valid Bitcoin address
- `btc_addr_bech32` - Valid Bitcoin Bech32 address
- `eth_addr` - Valid Ethereum address
- `luhn_checksum` - Valid Luhn checksum (an empty value fails)

### Geo & Location
- `latitude` - Valid Latitude
- `longitude` - Valid Longitude

### Database & Specialized
- `mongodb` - Valid MongoDB ObjectID
- `spicedb_id` - Valid SpiceDB ID
- `spicedb_permission` - Valid SpiceDB Permission
- `spicedb_type` - Valid SpiceDB Type

### Miscellaneous
- `boolean` - String "true"/"false" or boolean
- `isdefault` - Value must be the zero value for its type (`""`, `0`, `false`, an empty list, or missing). It never sets a value; use the `default` tag for that
- `e164` - Valid E.164 phone number format

## Presence and Zero-Value Validation

Gofi distinguishes between two closely related but distinct concepts:

- **Presence** — the field exists in the payload (is not missing or null).
- **Non-zero** — the field's value is not the zero-value for its type (`0`, `false`, `""`, `[]`, `{}`).

The built-in `required` tag enforces **both**, which means it rejects legitimate zero-values like `0` for numeric counters or `false` for boolean flags. Use `present` or `required,allow_zero` when you need the field to exist but want to allow any value including the zero-value.

### Comparison Table

| Tag | Field Missing | Field = zero-value | Field = non-zero |
| :--- | :---: | :---: | :---: |
| *(no tag)* | OK | OK | OK |
| `validate:"required"` | ERROR | ERROR | OK |
| `validate:"present"` | ERROR | OK | OK |
| `validate:"required,allow_zero"` | ERROR | OK | OK |
| `validate:"omitempty,..."` | OK | OK, other rules skipped | OK, other rules applied |

> `present` and `required,allow_zero` are semantically identical. Both are supported for ergonomics — `present` is more concise, `required,allow_zero` is more explicit.

### `omitempty`

Gofi never validates a field the request leaves out (unless it is `required`
or `present`), and it treats an empty query parameter (`?site=`) as left out.
`omitempty` covers the remaining case: a value that is sent but empty. With
`omitempty` anywhere in the tag, the field's other rules are skipped when its
value is empty: `""`, `0`, `false`, `nil`, or a slice or map of length zero.

```go
Body struct {
    // "" passes; "nope" fails the email rule
    Email string `json:"email" validate:"omitempty,email"`
    // [] passes; ["a"] fails min=2
    Tags []string `json:"tags" validate:"omitempty,min=2"`
}
```

`omitempty` cannot be combined with `required` or `present`; route
registration panics if it is.

### Pointer fields

Rules on a pointer field check the value it points to, so
``Age *int `validate:"gte=18"` `` accepts `30` and rejects `3`, and
``Choice *string `validate:"oneof=a b"` `` accepts `"a"`. A nil pointer, from a
field left out or sent as `null`, skips every rule except `required` and
`present`, which reject it. Custom validators receive the pointed-to type in
`ValidatorContext.Type` and the pointed-to value at runtime. Pointer fields
bind in the body, query, path, header and cookie.

In a JSON array, a `null` element of a pointer type stays nil, so
``Tags []*string `json:"tags"` `` accepts `[null,"a"]` as two elements. In an array
of primitives, such as `[]string`, a `null` element is a 400. Rules on the array
count every element, including a nil one.

### Types that decode themselves

Rules on a field whose type has `UnmarshalJSON` check the value it decoded to, so
``Color MyColor `validate:"oneof=red green"` `` sees what the method produced, not
what the client sent. Rules on the fields inside such a type don't run, because
Gofi doesn't read them. Use a rule on the field itself, or check inside the method.

### Usage Examples

**`present` — field must exist, zero-values allowed:**

```go
type OrderSchema struct {
    Query struct {
        // Quantity must be provided but 0 is a valid amount
        Quantity float64 `json:"quantity" validate:"present"`

        // Confirmed must be provided but false is a valid state
        Confirmed bool `json:"confirmed" validate:"present"`

        // Tags must be provided but an empty list is acceptable
        Tags []string `json:"tags" validate:"present"`
    }
}

func handler(c gofi.Context) error {
    s, err := gofi.ValidateAndBind[OrderSchema](c)
    if err != nil {
        return err // error if any present-tagged field is missing from payload
    }
    // s.Query.Quantity == 0 → OK
    // s.Query.Confirmed == false → OK
    // s.Query.Tags == [] → OK
    return nil
}
```

**`required,allow_zero` — explicit form, identical semantics:**

```go
type PaymentSchema struct {
    Body struct {
        Amount   float64  `json:"amount"   validate:"required,allow_zero"`
        Currency string   `json:"currency" validate:"required"`
    }
}
```

### Migration Guide

If you have a field that should be **required but accepts zero-values** (e.g., a counter that can be `0`, a flag that can be `false`), change the validate tag from `required` to `present`:

```go
// Before: 0 was incorrectly rejected
Volume int `json:"volume" validate:"required"`

// After: 0 is now accepted, field still must be present in payload
Volume int `json:"volume" validate:"present"`
```

This change is **non-breaking** for all non-zero values — it only affects payloads where the field carries a zero-value.

---

## Validation Utilities
Gofi also exposes two (2) lower-level validation functions that you can use anywhere in your application, not just within route handlers.

### `Validate(val any, rules string) error`
Validates a single value against a rule string.
```go
import "github.com/michaelolof/gofi/validators"

func checkEmail(email string) error {
    // Returns error if validation fails
    return validators.Validate(email, "required,email")
}

func main() {
    err := validators.Validate("not-an-email", "email")
    if err != nil {
        fmt.Println(err) // invalid email value
    }
}
```

Every rule in the string is checked before any runs, as when a route is
registered: an unknown rule, or `omitempty` combined with `required` or
`present`, is an error whatever the value. `required,allow_zero` accepts a zero
value but not a missing one, as on request fields.

### `ValidateStruct(s any) error`
Validates a struct's fields based on `validate` tags. Unexported fields are
skipped. Fields promoted from an embedded struct are checked like the struct's
own; when an embedded pointer is nil, its fields have no value, so only their
`required` and `present` rules can fail.

```go
type Config struct {
    Port int    `validate:"min=1024,max=65535"`
    Host string `validate:"required,hostname"`
}

func loadConfig() error {
    cfg := Config{Port: 8080, Host: "localhost"}

    // Passes. With Port: 80 it returns
    // "field 'Port': value must be equal or greater than minimum limit of 1024.000000".
    if err := validators.ValidateStruct(&cfg); err != nil {
        return err
    }
    return nil
}
```

## Custom Validators

You can register your own custom validation rules. A custom validator must implement the `Validator` interface.

```go
type Validator interface {
    // Name returns the tag name to be used in structs
    Name() string
    // Rule returns the validation function generator
    Rule(c ValidatorContext) func(arg any) error
}
```

### Implementing a Custom Validator

Here is an example of a validator that checks if a string is "cool".

```go
import (
    "errors"
    "github.com/michaelolof/gofi"
)

type CoolValidator struct{}

func (v *CoolValidator) Name() string {
    return "is-cool"
}

// Rule generates a validation function.
// c contains context about the field being validated (like parameters).
func (v *CoolValidator) Rule(c gofi.ValidatorContext) func(arg any) error {
    return func(arg any) error {
        // Assert the type you expect
        s, ok := arg.(string)
        if !ok {
            // Skip validation if type doesn't match, or error out depending on logic
            return nil 
        }
        
        if s != "cool" {
            return errors.New("value must be 'cool'")
        }
        return nil
    }
}
```

### Registering the Validator

Register your custom validator with the router instance, before any route
that uses it. Rules are resolved when a route is registered, so a route that
uses a rule registered later panics as an unknown rule.

```go
func main() {
    r := gofi.NewRouter()
    
    // Register the custom validator
    r.RegisterValidator(&CoolValidator{})
    
    // Usage in schema
    type MySchema struct {
        Status string `validate:"required,is-cool"`
    }
    
    // ...
}
```
