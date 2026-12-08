package edgerules

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestValidRefusals(t *testing.T) {
	many := func(n int, f func(i int) string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	long := "X-" + strings.Repeat("a", MaxEntryBytes-1) // 129 bytes
	if len(long) != MaxEntryBytes+1 {
		t.Fatalf("long name is %d bytes", len(long))
	}
	longPath := "/" + strings.Repeat("a", MaxEntryBytes) // 129 bytes

	// The approved refusals (api.reserved.*, copy record ER-11 to ER-21),
	// written out whole: each names the entry it refuses, where it has one.
	const (
		framing  = ": requests need this header to work, so an app cannot reserve it"
		platform = ": the platform sets this header itself, so an app cannot reserve it"
		short    = ": a header ending in * needs at least 4 characters before the *"
		notName  = ": not a header name (letters, digits and - only)"
		tooLong  = ": longer than 128 characters"
		twice    = ": listed twice"
		slash    = ": a private path starts with /"
	)
	cases := []struct {
		name string
		r    Rules
		want string // the whole error
	}{
		{"host", Rules{Headers: []string{"Host"}}, "Host" + framing},
		{"content-length", Rules{Headers: []string{"content-length"}}, "content-length" + framing},
		{"te", Rules{Headers: []string{"TE"}}, "TE" + framing},
		{"forwarded", Rules{Headers: []string{"Forwarded"}}, "Forwarded" + platform},
		{"x-real-ip underscore", Rules{Headers: []string{"X_Real_IP"}}, "X_Real_IP" + platform},
		{"x-forwarded-for", Rules{Headers: []string{"x-forwarded-for"}}, "x-forwarded-for" + platform},
		{"x-forwarded prefix", Rules{Headers: []string{"X-Forwarded-*"}}, "X-Forwarded-*" + platform},
		{"prefix covering x-carlos-", Rules{Headers: []string{"X-Carl*"}}, "X-Carl*" + platform},
		{"prefix covering an exact name", Rules{Headers: []string{"Conn*"}}, "Conn*" + framing},
		// The edge sets these itself on requests it derives (asset fills,
		// held-stream legs) and the transport adds gzip when the header is
		// missing, so stripping them could not keep them from the app.
		{"accept-encoding", Rules{Headers: []string{"Accept-Encoding"}}, "Accept-Encoding" + framing},
		{"accept-encoding underscore", Rules{Headers: []string{"accept_encoding"}}, "accept_encoding" + framing},
		{"prefix covering accept-encoding", Rules{Headers: []string{"Accept-*"}}, "Accept-*" + framing},
		{"last-event-id", Rules{Headers: []string{"Last-Event-ID"}}, "Last-Event-ID" + framing},
		{"prefix covering last-event-id", Rules{Headers: []string{"Last-*"}}, "Last-*" + framing},
		{"carlos-visitor-login", Rules{Headers: []string{"carlos-visitor-login"}}, "carlos-visitor-login" + platform},
		{"geo header", Rules{Headers: []string{"X-Carlos-Geo-Country"}}, "X-Carlos-Geo-Country" + platform},
		{"short prefix", Rules{Headers: []string{"X-*"}}, "X-*" + short},
		{"not a token", Rules{Headers: []string{"Bad Header"}}, "Bad Header" + notName},
		{"star inside", Rules{Headers: []string{"X-Ti*to"}}, "X-Ti*to" + notName},
		{"star alone", Rules{Headers: []string{"*"}}, "*" + short},
		{"empty header", Rules{Headers: []string{""}}, notName},
		{"129-byte name", Rules{Headers: []string{long}}, long + tooLong},
		{"33 headers", Rules{Headers: many(MaxHeaders+1, func(i int) string { return fmt.Sprintf("X-Tito-%d", i) })}, "at most 32 reserved headers per app"},
		{"duplicate by case", Rules{Headers: []string{"X-Tito-Brand", "x-tito-brand"}}, "x-tito-brand" + twice},
		{"duplicate by underscore", Rules{Headers: []string{"X-Tito-Brand", "X_Tito_Brand"}}, "X_Tito_Brand" + twice},
		{"root path", Rules{Paths: []string{"/"}}, "/: that would close the whole app to visitors"},
		{"empty path", Rules{Paths: []string{""}}, slash},
		{"no slash", Rules{Paths: []string{"__internal"}}, "__internal" + slash},
		{"dot-dot", Rules{Paths: []string{"/a/../b"}}, "/a/../b: write it as /b"},
		{"trailing slash", Rules{Paths: []string{"/x/"}}, "/x/: write it as /x"},
		{"double slash", Rules{Paths: []string{"//"}}, "//: write it as /"},
		// No approved refusal names a control byte: the clean form drops it.
		{"control byte", Rules{Paths: []string{"/a\nb"}}, "/a\nb: write it as /ab"},
		// The fill is one pass: an entry holding a {name} word stays as typed.
		{"entry holding a fill word", Rules{Paths: []string{"/{clean}/"}}, "/{clean}/: write it as /{clean}"},
		{"129-byte path", Rules{Paths: []string{longPath}}, longPath + tooLong},
		{"17 paths", Rules{Paths: many(MaxPaths+1, func(i int) string { return fmt.Sprintf("/p%d", i) })}, "at most 16 private paths per app"},
		{"duplicate path by case", Rules{Paths: []string{"/__internal", "/__INTERNAL"}}, "/__INTERNAL" + twice},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Valid(c.r)
			if err == nil {
				t.Fatalf("Valid(%+v) = nil, want %q", c.r, c.want)
			}
			if err.Error() != c.want {
				t.Fatalf("Valid error = %q, want %q", err, c.want)
			}
		})
	}

	ok := Rules{Schema: 1, Headers: []string{"X-Tito-Auth-*", "X-Tito-Partner-Brand"}, Paths: []string{"/__internal"}}
	if err := Valid(ok); err != nil {
		t.Fatalf("Valid(%+v) = %v, want nil", ok, err)
	}
	full := Rules{
		Headers: many(MaxHeaders, func(i int) string { return fmt.Sprintf("X-Tito-%d", i) }),
		Paths:   many(MaxPaths, func(i int) string { return fmt.Sprintf("/p%d", i) }),
	}
	if err := Valid(full); err != nil {
		t.Fatalf("Valid at the limits = %v, want nil", err)
	}
	if err := Valid(Rules{}); err != nil {
		t.Fatalf("Valid(empty) = %v, want nil", err)
	}
}

func TestStripFoldsCaseAndUnderscore(t *testing.T) {
	m := Compile(Rules{Schema: 1, Headers: []string{"X-Tito-Auth-*", "X-Tito-Partner-Brand"}})
	h := http.Header{}
	for _, k := range []string{"X-Tito-Auth-User", "x_tito_auth_user", "X-TITO-PARTNER-BRAND", "X_Tito_Partner_Brand", "X-Tito-Pay-Now", "X-Tito-Authx"} {
		h[k] = []string{"v"} // raw keys, as a trailer map or a Header literal may hold them
	}
	m.StripHeaders(h)
	for _, gone := range []string{"X-Tito-Auth-User", "x_tito_auth_user", "X-TITO-PARTNER-BRAND", "X_Tito_Partner_Brand"} {
		if _, ok := h[gone]; ok {
			t.Errorf("%s survived StripHeaders", gone)
		}
	}
	for _, kept := range []string{"X-Tito-Pay-Now", "X-Tito-Authx"} {
		if _, ok := h[kept]; !ok {
			t.Errorf("%s was stripped, want kept", kept)
		}
	}
}

func TestPrivatePathSpellings(t *testing.T) {
	m := Compile(Rules{Schema: 1, Paths: []string{"/__internal"}})
	for _, p := range []string{
		"/__internal",
		"/__internal/",
		"/__internal/canonical-host",
		"/__INTERNAL/x",
		"//__internal/x",
		"/x/../__internal/x",
		"/__internal/../__internal/x",
	} {
		if !m.PrivatePath(p) {
			t.Errorf("PrivatePath(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"/__internals", "/x/__internal", "/", ""} {
		if m.PrivatePath(p) {
			t.Errorf("PrivatePath(%q) = true, want false", p)
		}
	}
}

func TestNilMatcherIsInert(t *testing.T) {
	var m *Matcher
	h := http.Header{"X-Tito-Auth-User": {"v"}}
	m.StripHeaders(h)
	if len(h) != 1 {
		t.Fatalf("nil matcher stripped headers")
	}
	if m.PrivatePath("/__internal") {
		t.Fatalf("nil matcher made a path private")
	}
}

func TestParseSchema(t *testing.T) {
	if _, err := Parse([]byte(`{"schema":2}`)); !errors.Is(err, ErrSchema) {
		t.Fatalf("schema 2: err = %v, want ErrSchema", err)
	}
	if _, err := Parse([]byte(`{"schema":`)); err == nil {
		t.Fatalf("garbage JSON parsed")
	}
	if _, err := Parse([]byte(`{"schema":1,"headers":["Host"]}`)); err == nil || errors.Is(err, ErrSchema) {
		t.Fatalf("invalid rules: err = %v, want a Valid error", err)
	}
	r, err := Parse([]byte(`{"schema":1}`))
	if err != nil {
		t.Fatalf("schema 1: %v", err)
	}
	if !r.Empty() {
		t.Fatalf("schema 1 with no lists: %+v, want Empty", r)
	}
	r, err = Parse([]byte(`{"schema":1,"headers":["X-Tito-Auth-*"],"paths":["/__internal"]}`))
	if err != nil || r.Empty() {
		t.Fatalf("Parse = %+v, %v", r, err)
	}
}

// Parse decodes strictly: a misspelt list must not read as an empty one,
// which would replace a working rule set with nothing, and the body is
// exactly one JSON value. The schema-1 empty object stays valid.
func TestParseStrict(t *testing.T) {
	for _, body := range []string{
		`{"schema":1,"header":["X-Tito-Auth-*"]}`,
		`{"schema":1,"headers":[],"paths":[],"path":["/__internal"]}`,
		`{"schema":1,"extra":true}`,
		`{"schema":1}{"schema":1}`,
		`{"schema":1} {"schema":1,"paths":["/__internal"]}`,
		`{"schema":1} garbage`,
		`{"schema":1}]`,
	} {
		if r, err := Parse([]byte(body)); err == nil {
			t.Errorf("Parse(%s) = %+v, nil; want refused", body, r)
		} else if errors.Is(err, ErrSchema) {
			t.Errorf("Parse(%s) = %v; want a decode error, not ErrSchema", body, err)
		}
	}
	for _, body := range []string{
		`{"schema":1}`,
		`{"schema":1,"headers":[],"paths":[]}`,
		"{\"schema\":1,\"headers\":[],\"paths\":[]}\n",
		` {"schema":1,"headers":null,"paths":null} `,
	} {
		r, err := Parse([]byte(body))
		if err != nil || !r.Empty() {
			t.Errorf("Parse(%q) = %+v, %v; want the empty rules", body, r, err)
		}
	}
}

// NormalizeValid is Normalize, then Valid on the exact result: lower-casing
// can lengthen a path (U+023A is two bytes, its lower case U+2C65 three),
// so an entry valid as written can be invalid as stored.
func TestNormalizeValid(t *testing.T) {
	grows := "/" + strings.Repeat("Ⱥ", 63) // 127 bytes; lower-cased, 190
	if len(grows) > MaxEntryBytes || len(strings.ToLower(grows)) <= MaxEntryBytes {
		t.Fatalf("fixture: %d bytes, %d lower-cased", len(grows), len(strings.ToLower(grows)))
	}
	raw := Rules{Schema: Schema, Paths: []string{grows}}
	if err := Valid(raw); err != nil {
		t.Fatalf("fixture: Valid(raw) = %v, want nil", err)
	}
	if n, err := NormalizeValid(raw); err == nil {
		t.Fatalf("NormalizeValid = %+v, nil; want the stored form refused", n)
	}

	n, err := NormalizeValid(Rules{Headers: []string{"x-tito-auth-*"}, Paths: []string{"/__INTERNAL"}})
	if err != nil {
		t.Fatal(err)
	}
	if n.Schema != Schema || strings.Join(n.Headers, ",") != "X-Tito-Auth-*" || strings.Join(n.Paths, ",") != "/__internal" {
		t.Fatalf("NormalizeValid = %+v", n)
	}
	if _, err := NormalizeValid(Rules{Headers: []string{"Host"}}); err == nil {
		t.Fatal("NormalizeValid accepted an invalid entry")
	}
}

func TestMatcherEqual(t *testing.T) {
	tito := Rules{Headers: []string{"X-Tito-Auth-*", "X-Tito-Brand"}, Paths: []string{"/__internal"}}
	var none *Matcher
	if !none.Equal(nil) || none.Equal(Compile(Rules{})) || Compile(Rules{}).Equal(nil) {
		t.Fatal("nil must equal only nil")
	}
	if !Compile(tito).Equal(Compile(tito)) || !Compile(Rules{}).Equal(Compile(Rules{})) {
		t.Fatal("the same rules compiled twice are not Equal")
	}
	for _, other := range []Rules{
		{Headers: []string{"X-Tito-Auth-*"}, Paths: []string{"/__internal"}},
		{Headers: []string{"X-Tito-Auth", "X-Tito-Brand"}, Paths: []string{"/__internal"}},
		{Headers: tito.Headers, Paths: []string{"/__internal", "/admin"}},
		{},
	} {
		if Compile(tito).Equal(Compile(other)) {
			t.Errorf("%+v Equal to %+v", other, tito)
		}
	}
}

// Empty is what the edge's hold and far-cache cut keys on (#1689 R2 C1):
// a matcher that reserves nothing, nil included.
func TestMatcherEmpty(t *testing.T) {
	var none *Matcher
	if !none.Empty() || !Compile(Rules{}).Empty() || !Compile(Rules{Headers: []string{}, Paths: []string{}}).Empty() {
		t.Fatal("nil and the compiled empty rule set must be Empty")
	}
	for _, r := range []Rules{
		{Headers: []string{"X-Tito-Brand"}},
		{Headers: []string{"X-Tito-Auth-*"}},
		{Paths: []string{"/__internal"}},
	} {
		if Compile(r).Empty() {
			t.Errorf("%+v compiled Empty", r)
		}
	}
}

func TestNormalize(t *testing.T) {
	got := Normalize(Rules{Headers: []string{"x-tito-auth-*", "x-tito-partner-brand"}, Paths: []string{"/__INTERNAL"}})
	if got.Schema != Schema {
		t.Errorf("Schema = %d, want %d", got.Schema, Schema)
	}
	if strings.Join(got.Headers, ",") != "X-Tito-Auth-*,X-Tito-Partner-Brand" {
		t.Errorf("Headers = %q", got.Headers)
	}
	if strings.Join(got.Paths, ",") != "/__internal" {
		t.Errorf("Paths = %q", got.Paths)
	}
	empty := Normalize(Rules{})
	if empty.Headers == nil || empty.Paths == nil {
		t.Errorf("Normalize(empty) = %+v, want non-nil lists so the body says []", empty)
	}
}

func TestKeyRoundTrip(t *testing.T) {
	key := Key("abc", "shop")
	if key != "apps/abc/shop/edge-rules.json" {
		t.Fatalf("Key = %q", key)
	}
	acct, app, ok := KeyFor(key)
	if !ok || acct != "abc" || app != "shop" {
		t.Fatalf("KeyFor(%q) = %q, %q, %v", key, acct, app, ok)
	}
	for _, bad := range []string{
		"apps/abc/shop/x/edge-rules.json",
		"apps/abc/shop/edge-rules.json.bak",
		"apps/shop/edge-rules.json",
		"apps//shop/edge-rules.json",
		"apps/abc/Bad_App/edge-rules.json",
		"other/abc/shop/edge-rules.json",
	} {
		if a, b, ok := KeyFor(bad); ok {
			t.Errorf("KeyFor(%q) = %q, %q, true; want refused", bad, a, b)
		}
	}
}

// TestKeyIsUnderTheAppPrefix: Key spells out release.AppPrefix rather than
// import it (the release-importers ratchet), so the two must agree, and
// KeyFor must accept exactly the apps release does.
func TestKeyIsUnderTheAppPrefix(t *testing.T) {
	for _, c := range [][2]string{{"bab", "shop"}, {"ab12", "web-2"}, {"x", "a.b"}} {
		if got, want := Key(c[0], c[1]), release.AppPrefix(c[0], c[1])+"edge-rules.json"; got != want {
			t.Errorf("Key(%q, %q) = %q, want %q", c[0], c[1], got, want)
		}
	}
	for _, app := range []string{"shop", "web-2", "", "-x", "a/b", "UPPER", ".."} {
		_, _, ok := KeyFor("apps/bab/" + app + "/edge-rules.json")
		if ok != release.ValidApp(app) {
			t.Errorf("KeyFor accepts app %q: %v, release.ValidApp says %v", app, ok, release.ValidApp(app))
		}
	}
}

// The CDN opt-in (#1791): parsed, carried through Normalize and Compile,
// compared by Equal, and omitted from the stored form while off, so an
// app that never sets it stores exactly what a box from before the field
// parses.
func TestCDNClientIP(t *testing.T) {
	r, err := Parse([]byte(`{"schema":1,"headers":[],"paths":[],"cdn_client_ip":true}`))
	if err != nil || !r.CDNClientIP || r.Empty() {
		t.Fatalf("Parse = %+v, %v; want the opt-in set and not Empty", r, err)
	}
	n, err := NormalizeValid(r)
	if err != nil || !n.CDNClientIP {
		t.Fatalf("NormalizeValid = %+v, %v; want the opt-in kept", n, err)
	}
	m := Compile(n)
	if !m.KeepsCDNClientIP() {
		t.Fatal("Compile dropped the opt-in")
	}
	if m.Empty() {
		t.Fatal("a matcher with the opt-in is not Empty: an opted-in app is never held or far-served")
	}
	off := Compile(Normalize(Rules{}))
	if off.KeepsCDNClientIP() || (*Matcher)(nil).KeepsCDNClientIP() {
		t.Fatal("the opt-in is off by default")
	}
	if m.Equal(off) || off.Equal(m) {
		t.Fatal("Equal must tell the opt-in apart, so a change reloads held streams")
	}
	b, err := json.Marshal(Normalize(Rules{Headers: []string{"X-A"}}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"schema":1,"headers":["X-A"],"paths":[]}`; got != want {
		t.Fatalf("stored form with the opt-in off = %s, want %s", got, want)
	}
	b, _ = json.Marshal(n)
	if got, want := string(b), `{"schema":1,"headers":[],"paths":[],"cdn_client_ip":true}`; got != want {
		t.Fatalf("stored form with the opt-in on = %s, want %s", got, want)
	}
	if _, err := Parse([]byte(`{"schema":1,"cdn_client_ip":"yes"}`)); err == nil {
		t.Fatal("a non-boolean opt-in parsed")
	}
}
