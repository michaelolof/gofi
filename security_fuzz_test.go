package gofi

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"mime/multipart"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
)

// Fuzz targets for the security boundaries in gofi-docs/security-audit-2.md.
// Run one with: go test -run '^$' -fuzz '^FuzzErrorEnvelope$' -fuzztime=60s .

func FuzzErrorEnvelope(f *testing.F) {
	f.Add(400, "bad \"input\"\x01\x1b[31m\xff")
	f.Add(503, "internal detail")
	f.Add(0, "")
	f.Fuzz(func(t *testing.T, code int, msg string) {
		var fctx fasthttp.RequestCtx
		c := &context{fctx: &fctx}
		defaultErrorHandler(NewHTTPError(code, msg), c)
		var body map[string]any
		if err := json.Unmarshal(fctx.Response.Body(), &body); err != nil {
			t.Fatalf("invalid JSON %q: %v", fctx.Response.Body(), err)
		}
		if string(fctx.Response.Header.ContentType()) != "application/json" {
			t.Fatalf("content type %q", fctx.Response.Header.ContentType())
		}
		status := fctx.Response.StatusCode()
		if status < 400 || status > 599 {
			t.Fatalf("status %d outside 4xx/5xx", status)
		}
	})
}

func FuzzValidHeaderField(f *testing.F) {
	f.Add("value")
	f.Add("a\r\nSet-Cookie: x=1")
	f.Add("X-Foo: bar")
	f.Add("a\tb")
	f.Fuzz(func(t *testing.T, s string) {
		// A value never carries a byte that splits or ends a header line.
		if validHeaderValue(s) && strings.ContainsAny(s, "\r\n\x00") {
			t.Fatalf("validHeaderValue(%q) accepted a line break or NUL", s)
		}
		// A name is a token: no separator a client would read as the end of it.
		if validHeaderName(s) && (s == "" || strings.ContainsAny(s, ":;, \t\r\n\x00\"()/<=>?@[\\]{}\x7f")) {
			t.Fatalf("validHeaderName(%q) accepted a separator", s)
		}
		if validHeaderName(s) && !validHeaderValue(s) {
			t.Fatalf("validHeaderName(%q) accepted a control byte", s)
		}
	})
}

func FuzzReadBodyLimited(f *testing.F) {
	f.Add([]byte(`{"a":1}`), int64(7))
	f.Add([]byte("abc"), int64(0))
	f.Fuzz(func(t *testing.T, body []byte, limit int64) {
		if limit < 0 {
			limit = -limit
		}
		got, err := ReadBodyLimited(bytes.NewReader(body), limit)
		if int64(len(body)) > limit {
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.Code != 413 {
				t.Fatalf("body of %d bytes over limit %d: err %v", len(body), limit, err)
			}
			return
		}
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("body within limit altered: %q -> %q (%v)", body, got, err)
		}
	})
}

func FuzzTrustPolicyResolve(f *testing.F) {
	f.Add("203.0.113.7, 10.0.0.2", "https")
	f.Add("not-an-ip,,::ffff:1.2.3.4", "HTTPS , http")
	policy, err := newTrustPolicy(TrustOptions{TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"}})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, xff, proto string) {
		var fctx fasthttp.RequestCtx
		fctx.Init(&fasthttp.Request{}, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, nil)
		fctx.Request.Header.Set("X-Forwarded-For", xff)
		fctx.Request.Header.Set("X-Forwarded-Proto", proto)
		ip, scheme, _ := policy.resolve(&context{fctx: &fctx})
		if _, err := netip.ParseAddr(ip); err != nil {
			t.Fatalf("resolved client %q is not an IP", ip)
		}
		if scheme != "http" && scheme != "https" {
			t.Fatalf("resolved scheme %q", scheme)
		}
	})
}

// fuzzSimpleSchema has a common shape that binds through the compiled
// fastjson path.
type fuzzSimpleSchema struct {
	Request struct {
		Body struct {
			Name  string  `json:"name" validate:"required,max=64"`
			Count int8    `json:"count" validate:"min=0"`
			Ratio float32 `json:"ratio"`
			On    bool    `json:"on"`
			Tags  []string
			Inner struct {
				ID    uint16 `json:"id"`
				Items []struct {
					Key string `json:"key"`
					Val int64  `json:"val"`
				} `json:"items"`
			} `json:"inner"`
		}
	}
}

// fuzzGenericSchema uses features that force the generic walker.
type fuzzGenericSchema struct {
	Request struct {
		Body struct {
			Raw  json.RawMessage `json:"raw"`
			Map  map[string]any  `json:"map"`
			Any  any             `json:"any"`
			Ptr  *int32          `json:"ptr"`
			Arr  [4]byte         `json:"arr"`
			PArr *[4]byte        `json:"parr"`
			Arrs [][4]byte       `json:"arrs"`
			When time.Time       `json:"when"`
			List []*struct {
				A []float64 `json:"a"`
			} `json:"list"`
		}
	}
}

// fuzzSpecSchema reaches every custom spec path. Its specs come from
// specKindSpecs in requests_test.go.
type fuzzSpecSchema struct {
	Request struct {
		Body struct {
			ID     specID     `json:"id" spec:"spec-id"`
			Opt    *specID    `json:"opt" spec:"spec-id"`
			Tags   specTags   `json:"tags" spec:"spec-tags"`
			Labels specLabels `json:"labels" spec:"spec-labels"`
			Cents  specCents  `json:"cents" spec:"spec-cents"`
			More   *specCents `json:"more" spec:"spec-cents"`
			Count  specCents  `json:"count" spec:"spec-count"`
			Name   specName   `json:"name" spec:"spec-name"`
			Alias  *specName  `json:"alias" spec:"spec-name"`
			Scope  *specName  `json:"scope" spec:"spec-ptr"`
			Vendor vendorType `json:"vendor" spec:"custom"`
			UID    specID     `json:"uid" spec:"spec-unchecked-id"`
			UCount *specCents `json:"ucount" spec:"spec-unchecked-count"`
			PNone  *specName  `json:"pnone" spec:"spec-none"`

			Money  specMoney            `json:"money" spec:"spec-money"`
			PMoney *specMoney           `json:"pmoney" spec:"spec-money"`
			Point  specPoint            `json:"point" spec:"spec-point"`
			Order  specOrder            `json:"order" spec:"spec-order"`
			IDs    []specID             `json:"ids" spec:"spec-id"`
			Counts []specCents          `json:"counts" spec:"spec-count"`
			PIDs   []*specID            `json:"pids" spec:"spec-id"`
			Arr    [2]specName          `json:"arr" spec:"spec-name"`
			ByName map[string]specID    `json:"byname" spec:"spec-id"`
			Nested [][]specName         `json:"nested" spec:"spec-name"`
			Moneys []specMoney          `json:"moneys" spec:"spec-money"`
			MMoney map[string]specMoney `json:"mmoney" spec:"spec-money"`
			N      struct {
				V string `json:"v" validate:"min=3"`
				I int    `json:"i"`
				L []struct {
					V string `json:"v" validate:"min=3"`
				} `json:"l"`
			} `json:"n"`
		}
	}
}

// fuzzBind injects body into a route bound with schema S and fails on a
// panic or any 5xx: hostile input must be a client error, never a crash.
func fuzzBind[S any](t *testing.T, r Router, contentType string, body []byte) {
	t.Helper()
	resp, err := r.Inject(InjectOptions{
		Method:  "POST",
		Path:    "/bind",
		Headers: map[string]string{"Content-Type": contentType},
		Body:    bytes.NewReader(body),
		Handler: &RouteOptions{
			Schema: new(S),
			Handler: func(c Context) error {
				_, err := ValidateAndBind[S](c)
				if err != nil {
					return err
				}
				return c.SendString(200, "ok")
			},
		},
	})
	if err != nil && strings.Contains(err.Error(), "panic") {
		t.Fatalf("binding panicked on %q: %v", body, err)
	}
	if resp == nil {
		t.Logf("request not built: %v", err)
		return
	}
	if resp.StatusCode >= 500 {
		t.Fatalf("binding %q answered %d: %s", body, resp.StatusCode, resp.Body)
	}
}

func FuzzBindJSONBody(f *testing.F) {
	f.Add([]byte(`{"name":"a","count":1,"ratio":0.5,"on":true,"Tags":["x"],"inner":{"id":7,"items":[{"key":"k","val":-1}]}}`))
	f.Add([]byte(`{"name":"a","count":300,"inner":{"id":70000}}`))
	f.Add([]byte(`{"raw":{"x":[1,2]},"map":{"a":{"b":null}},"any":[1,"2",{}],"ptr":-5,"when":"2026-01-02T03:04:05Z","list":[null,{"a":[1e308,-0]}]}`))
	f.Add([]byte(`[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[]]]`))
	f.Add([]byte(`{"name":"\ud800","count":"1","inner":{"items":{"key":1}}}`))
	f.Add([]byte(`{"id":"0123456789abcdef0123456789abcdef","opt":"0123456789abcdef0123456789abcdef","tags":"a,b","labels":"k=v","cents":"12.34","more":"5","count":9007199254740993,"name":"n","alias":"a","scope":"s","vendor":"v"}`))
	f.Add([]byte(`{"id":1,"opt":true,"tags":[1],"labels":{},"cents":{},"more":[],"count":"x","vendor":[]}`))
	f.Add([]byte(`{"name":1}`))
	f.Add([]byte(`{"alias":{"a":1}}`))
	f.Add([]byte(`{"scope":[1]}`))
	f.Add([]byte(`{"arr":"AQIDBA==","parr":"AQIDBA==","arrs":["AQIDBA=="]}`))
	f.Add([]byte(`{"arr":"AQ=="}`))
	f.Add([]byte(`{"arrs":["***",1]}`))
	f.Add([]byte(`{"pnone":"y"}`))
	f.Add([]byte(`{"money":{"amount":5,"currency":"NGN"},"pmoney":null,"point":[1,2],"order":{"id":"0123456789abcdef0123456789abcdef","total":{"amount":1,"currency":"USD"},"tags":["x"]}}`))
	f.Add([]byte(`{"ids":["0123456789abcdef0123456789abcdef",null],"counts":[1,2],"pids":[null],"arr":["a","b","c"],"byname":{"a":null},"nested":[["a"],null]}`))
	f.Add([]byte(`{"moneys":[{"amount":1,"currency":"NGN"},{}],"mmoney":{"a":{"amount":0}},"money":[1],"point":{"x":1}}`))
	f.Add([]byte(`{"uid":1}`))
	f.Add([]byte(`{"ucount":"x"}`))
	simple := NewRouter()
	generic := NewRouter()
	specs := NewRouter()
	specs.RegisterSpec(specKindSpecs()...)
	f.Fuzz(func(t *testing.T, body []byte) {
		fuzzBind[fuzzSimpleSchema](t, simple, "application/json", body)
		fuzzBind[fuzzGenericSchema](t, generic, "application/json", body)
		fuzzBind[fuzzSpecSchema](t, specs, "application/json", body)
	})
}

func FuzzBindFormBody(f *testing.F) {
	f.Add([]byte("name=a&count=1&Tags=x&Tags=y&inner.id=7"))
	f.Add([]byte("name=%zz&count=-1&count=999999999999999999999&=&&&="))
	f.Add([]byte("id=0123456789abcdef0123456789abcdef&opt=x&tags=a,b&labels=k=v&cents=12.34&more=5&count=7&name=n&alias=a&scope=s&vendor=v&id.x=1"))
	f.Add([]byte("ucount=x"))
	f.Add([]byte("ids=0123456789abcdef0123456789abcdef&ids=x&counts=1&counts=2&arr=a&money.amount=5&moneys.0.amount=1&mmoney.a=1&nested=a"))
	r := NewRouter()
	specs := NewRouter()
	specs.RegisterSpec(specKindSpecs()...)
	f.Fuzz(func(t *testing.T, body []byte) {
		fuzzBind[fuzzSimpleSchema](t, r, "application/x-www-form-urlencoded", body)
		fuzzBind[fuzzSpecSchema](t, specs, "application/x-www-form-urlencoded", body)
	})
}

type fuzzMultipartSchema struct {
	Request struct {
		Body struct {
			Name  string                  `json:"name" validate:"required"`
			Count int8                    `json:"count"`
			File  *multipart.FileHeader   `json:"file"`
			Files []*multipart.FileHeader `json:"files"`
		}
	}
}

func FuzzBindMultipartBody(f *testing.F) {
	var seed bytes.Buffer
	w := multipart.NewWriter(&seed)
	_ = w.SetBoundary("b")
	_ = w.WriteField("name", "a")
	_ = w.WriteField("count", "3")
	fw, _ := w.CreateFormFile("file", "a.txt")
	_, _ = fw.Write([]byte("content"))
	_ = w.Close()
	f.Add(seed.Bytes())
	f.Add([]byte("--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nx\r\n--b--\r\n--b\r\n"))
	f.Add([]byte("--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"../../etc/passwd\"\r\n\r\nx\r\n--b"))
	f.Add([]byte("--b\r\nContent-Disposition: form-data; name=\"id\"\r\n\r\n0123456789abcdef0123456789abcdef\r\n--b\r\nContent-Disposition: form-data; name=\"more\"\r\n\r\n5\r\n--b--\r\n"))
	f.Add([]byte("--b\r\nContent-Disposition: form-data; name=\"ucount\"\r\n\r\nx\r\n--b--\r\n"))
	f.Add([]byte("--b\r\nContent-Disposition: form-data; name=\"n.v\"\r\n\r\na\r\n--b\r\nContent-Disposition: form-data; name=\"n.i\"\r\n\r\nx\r\n--b\r\nContent-Disposition: form-data; name=\"n.l.0.v\"\r\n\r\na\r\n--b--\r\n"))
	r := NewRouter()
	specs := NewRouter()
	specs.RegisterSpec(specKindSpecs()...)
	f.Fuzz(func(t *testing.T, body []byte) {
		fuzzBind[fuzzMultipartSchema](t, r, "multipart/form-data; boundary=b", body)
		fuzzBind[fuzzSpecSchema](t, specs, "multipart/form-data; boundary=b", body)
	})
}

func FuzzNormalizeHost(f *testing.F) {
	f.Add("Example.COM.:8080")
	f.Add("[::1]:443")
	f.Add("[0:0::01]:80")
	f.Add("[fe80::1%25en0]")
	f.Add("a..b")
	f.Add("ex ample.com")
	f.Fuzz(func(t *testing.T, h string) {
		name, ok := normalizeHost(h)
		if !ok {
			return
		}
		if name == "" || name != strings.ToLower(name) || strings.ContainsAny(name, " \t\r\n/\\@?#%") ||
			strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
			t.Fatalf("normalizeHost(%q) = %q", h, name)
		}
		if again, ok := normalizeHost(name); !ok || again != name {
			t.Fatalf("normalizeHost is not idempotent: %q -> %q -> %q (%v)", h, name, again, ok)
		}
	})
}

func FuzzForwardedHeader(f *testing.F) {
	f.Add(`for="[2001:db8::1]:4711";proto=https;host=api.example.com, for=10.0.0.2`)
	f.Add(`for=unknown;proto=ftp, for=_hidden, for="`)
	policy, err := newTrustPolicy(TrustOptions{TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"}, UseForwarded: true, AllowedHosts: []string{"api.example.com"}})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, forwarded string) {
		var fctx fasthttp.RequestCtx
		fctx.Init(&fasthttp.Request{}, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, nil)
		fctx.Request.Header.Set("Host", "api.example.com")
		fctx.Request.Header.Set("Forwarded", forwarded)
		c := &context{fctx: &fctx}
		ip, scheme, _ := policy.resolve(c)
		if _, err := netip.ParseAddr(ip); err != nil {
			t.Fatalf("resolved client %q is not an IP", ip)
		}
		if scheme != "http" && scheme != "https" {
			t.Fatalf("resolved scheme %q", scheme)
		}
		if err := policy.middleware(c); err == nil {
			if name, ok := normalizeHost(c.host); !ok || name != "api.example.com" {
				t.Fatalf("host %q accepted outside AllowedHosts", c.host)
			}
		}
	})
}

type fuzzEncodeItem struct {
	Text  string            `json:"text"`
	Ratio float64           `json:"ratio"`
	Small float32           `json:"small"`
	Count int64             `json:"count"`
	Tags  []string          `json:"tags"`
	Attrs map[string]string `json:"attrs"`
	Any   any               `json:"any"`
	When  time.Time         `json:"when"`
	Zero  time.Time         `json:"zero,omitzero"`
	Opt   int64             `json:"opt,omitzero"`
}

type fuzzEncodeSchema struct {
	Ok struct {
		Body []fuzzEncodeItem
	}
}

// FuzzEncodeResponse checks the schema encoder against encoding/json (without
// HTML escaping): the same bytes for every encodable value, and an error,
// never invalid JSON, for values JSON cannot represent.
func FuzzEncodeResponse(f *testing.F) {
	f.Add("plain", "k", 1.5, float32(0.1), int64(-7), int64(0))
	f.Add("q\"\\\x00\x1f\x7f\u2028\xff<>&é", "\n", 1e21, float32(1e-7), int64(1)<<62, int64(1)<<40)
	f.Add("", "", math.Inf(1), float32(0), int64(0), int64(-1))
	var item fuzzEncodeItem
	r := NewRouter()
	r.Get("/e", RouteOptions{Schema: &fuzzEncodeSchema{}, Handler: func(c Context) error {
		var s fuzzEncodeSchema
		s.Ok.Body = []fuzzEncodeItem{item}
		return c.Send(200, s.Ok)
	}})
	f.Fuzz(func(t *testing.T, text, key string, ratio float64, small float32, count, unix int64) {
		item = fuzzEncodeItem{
			Text: text, Ratio: ratio, Small: small, Count: count, Opt: count,
			Tags:  []string{text, key},
			Attrs: map[string]string{key: text, text: key, "z": ""},
			Any:   map[string]any{"n": ratio, "s": []any{key, true, nil}},
			When:  time.Unix(unix%(1<<34), unix%1e9).UTC(),
		}
		var want bytes.Buffer
		enc := json.NewEncoder(&want)
		enc.SetEscapeHTML(false)
		wantErr := enc.Encode([]fuzzEncodeItem{item})

		resp, err := r.Test(TestOptions{Method: "GET", Path: "/e"})
		if err != nil {
			t.Fatal(err)
		}
		if wantErr != nil {
			if resp.StatusCode != 500 {
				t.Fatalf("encoding/json rejects %+v (%v), gofi answered %d %s", item, wantErr, resp.StatusCode, resp.Body)
			}
			return
		}
		if got := string(resp.Body); got != strings.TrimSuffix(want.String(), "\n") {
			t.Fatalf("encoder mismatch\n got: %s\nwant: %s", got, want.String())
		}
	})
}
