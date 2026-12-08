package inference

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

const testGrant = "0123456789abcdef"

// allMethods is every method a client can send.
var allMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace,
}

// served is the six paths with their methods (F15).
var served = []struct{ method, path string }{
	{http.MethodPost, "/v1/chat/completions"},
	{http.MethodGet, "/v1/models"},
	{http.MethodPost, "/carlos/v1/grants"},
	{http.MethodGet, "/carlos/v1/grants/" + testGrant},
	{http.MethodDelete, "/carlos/v1/grants/" + testGrant},
	{http.MethodPost, "/carlos/v1/grants/" + testGrant + "/tokens"},
	{http.MethodGet, "/carlos/v1/usage"},
}

type stubVendor struct{}

func (stubVendor) Caps() wire.Caps { return wire.Caps{} }
func (stubVendor) Send(context.Context, vendor.Request) (*vendor.Response, error) {
	return nil, vendor.ErrUnreachable
}

func TestNewServerDefaults(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "inference.db"), store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	auth := NewStaticAuthority()

	s, err := NewServer(Config{Authority: auth, Store: st})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	c := s.cfg
	if c.AccountInflight != DefaultAccountInflight || c.MintsPerSecond != DefaultMintsPerSecond ||
		c.OpenGrantsPerApp != DefaultOpenGrantsPerApp || c.FirstByte != DefaultFirstByte ||
		c.IdleGap != DefaultIdleGap || c.MaxStream != DefaultMaxStream || c.HoldTTL != DefaultHoldTTL ||
		c.MaxBody != DefaultMaxBody {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if DefaultAccountInflight != 32 || DefaultMintsPerSecond != 20 || DefaultOpenGrantsPerApp != 2000 ||
		DefaultFirstByte != time.Minute || DefaultIdleGap != 2*time.Minute || DefaultMaxStream != 20*time.Minute ||
		DefaultHoldTTL != 30*time.Minute || DefaultMaxBody != 4<<20 || DrainFor != 30*time.Second ||
		writeTimeout != 10*time.Second {
		t.Fatal("a default differs from the spec's starting value")
	}
	if s.logf == nil || s.clock == nil || s.ledger == nil {
		t.Fatal("logf, clock or ledger unset")
	}
	if got := s.state(); got != starting {
		t.Fatalf("new server state %v, want starting", got)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	wantError(t, w, refusal(wire.MsgNotReady, 60*time.Second))

	set := Config{Authority: auth, Store: st, AccountInflight: 3, MintsPerSecond: 4, OpenGrantsPerApp: 5,
		FirstByte: time.Second, IdleGap: 2 * time.Second, MaxStream: 3 * time.Second, HoldTTL: 4 * time.Second, MaxBody: 99}
	s, err = NewServer(set)
	if err != nil {
		t.Fatal(err)
	}
	if s.cfg.AccountInflight != 3 || s.cfg.MintsPerSecond != 4 || s.cfg.OpenGrantsPerApp != 5 ||
		s.cfg.FirstByte != time.Second || s.cfg.IdleGap != 2*time.Second || s.cfg.MaxStream != 3*time.Second ||
		s.cfg.HoldTTL != 4*time.Second || s.cfg.MaxBody != 99 {
		t.Fatalf("set limits not kept: %+v", s.cfg)
	}

	var nilStatic *StaticAuthority
	refused := map[string]Config{
		"nil authority":       {Store: st},
		"nil static":          {Authority: nilStatic, Store: st},
		"nil store":           {Authority: auth},
		"negative inflight":   {Authority: auth, Store: st, AccountInflight: -1},
		"negative mints":      {Authority: auth, Store: st, MintsPerSecond: -1},
		"negative open":       {Authority: auth, Store: st, OpenGrantsPerApp: -1},
		"negative first byte": {Authority: auth, Store: st, FirstByte: -1},
		"negative idle":       {Authority: auth, Store: st, IdleGap: -1},
		"negative max stream": {Authority: auth, Store: st, MaxStream: -1},
		"negative hold ttl":   {Authority: auth, Store: st, HoldTTL: -1},
		"negative max body":   {Authority: auth, Store: st, MaxBody: -1},
	}
	for name, cfg := range refused {
		if s, err := NewServer(cfg); err == nil || s != nil {
			t.Errorf("%s: NewServer = %v, %v; want refused", name, s, err)
		}
	}

	// An alias whose vendor is missing is logged, not refused.
	auth.SetAlias(Alias{Name: "fast", Vendor: "acme", Model: "m"}, VendorPrice{}, nil, "v1")
	auth.SetAlias(Alias{Name: "deep", Vendor: "other", Model: "m"}, VendorPrice{}, nil, "v1")
	logs := &logCapture{}
	if _, err := NewServer(Config{Authority: auth, Store: st, Logf: logs.Logf,
		Vendors: map[string]vendor.Vendor{"other": stubVendor{}}}); err != nil {
		t.Fatalf("missing vendor refused: %v", err)
	}
	if !logs.has("fast", "acme") || logs.has("deep") {
		t.Fatalf("missing-vendor log: %q", logs.Lines())
	}
}

func TestRoutes(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	key := ts.addApp("acme", "shop")

	for _, r := range served {
		w := ts.do(r.method, r.path, key)
		class := w.Code / 100
		if r.path == "/v1/models" {
			if class != 2 {
				t.Errorf("%s %s: %d, want 2xx", r.method, r.path, w.Code)
			}
		} else if class != 4 {
			t.Errorf("%s %s: %d, want 4xx", r.method, r.path, w.Code)
		}
	}

	// Anything else is 404 not_found, with a valid key.
	unrouted := []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/v1"},
		{http.MethodGet, "/v1/"},
		{http.MethodGet, "/v1/completions"},
		{http.MethodGet, "/v1/chat/completions"},
		{http.MethodPost, "/v1/models"},
		{http.MethodHead, "/v1/models"},
		{http.MethodGet, "/v1/%6Dodels"},
		{http.MethodGet, "/V1/models"},
		{http.MethodGet, "/carlos/v1/grants"},
		{http.MethodPost, "/carlos/v1/grants/" + testGrant},
		{http.MethodGet, "/carlos/v1/grants/" + testGrant + "/"},
		{http.MethodGet, "/carlos/v1/grants/" + testGrant + "/tokens"},
		{http.MethodPost, "/carlos/v1/grants/" + testGrant + "/tokens/"},
		{http.MethodPost, "/carlos/v1/grants/" + testGrant + "/x"},
		{http.MethodGet, "/carlos/v1/grants/0123456789ABCDEF"},
		{http.MethodGet, "/carlos/v1/grants/0123456789abcde"},
		{http.MethodGet, "/carlos/v1/grants/0123456789abcdef0"},
		{http.MethodPost, "/carlos/v1/usage"},
	}
	for _, r := range unrouted {
		w := ts.do(r.method, r.path, key)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", r.method, r.path, w.Code)
			continue
		}
		if r.method != http.MethodHead {
			wantError(t, w, wire.MsgNotFoundPath.Err(""))
		}
	}
}

func TestNoRedirectEver(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	key := ts.addApp("acme", "shop")
	hs := httptest.NewServer(ts.s.Handler()) // 127.0.0.1 only
	t.Cleanup(hs.Close)
	addr := strings.TrimPrefix(hs.URL, "http://")

	paths := []string{
		"/v1//models", "/v1/models/", "/./v1/models", "/carlos/v1", "/carlos/v1/grants/",
		"/carlos/v1/grants/x/../y", "/v1/../v1/models", "//v1/models", "/carlos/v1/",
		"/carlos/v1//grants", "/carlos/v1/grants/" + testGrant + "/tokens/",
	}
	for _, r := range served {
		paths = append(paths, r.path)
	}
	for _, p := range paths {
		for _, m := range allMethods {
			for _, bearer := range []string{"", key} {
				if code := rawDo(t, addr, m, p, bearer); code/100 == 3 {
					t.Errorf("%s %s (bearer %t): %d", m, p, bearer != "", code)
				}
			}
		}
	}
}

func TestBearerMissingOrMalformed401(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	key := ts.addApp("acme", "shop")
	missing, invalid := wire.MsgKeyMissing.Err(""), wire.MsgKeyInvalid.Err("")

	cases := []struct {
		name   string
		header []string // Authorization values; nil sends none
		want   *wire.Error
	}{
		{"none", nil, &missing},
		{"empty", []string{""}, &missing},
		{"basic", []string{"Basic abc"}, &missing},
		{"other scheme with key", []string{"Token " + key}, &missing},
		{"bearer alone", []string{"Bearer"}, &missing},
		{"bearer space", []string{"Bearer "}, &missing},
		{"key without scheme", []string{key}, &missing},
		{"garbage", []string{"Bearer garbage"}, &invalid},
		{"short key", []string{"Bearer cik1.acme.shop"}, &invalid},
		{"double space", []string{"Bearer  " + key}, &invalid},
		{"trailing word", []string{"Bearer " + key + " x"}, &invalid},
		{"two headers", []string{"Bearer " + key, "Bearer " + key}, &invalid},
		{"lower-case scheme", []string{"bearer " + key}, nil},
	}
	for _, path := range []string{"/v1/models", "/carlos/v1/usage", "/carlos/v1/grants/" + testGrant} {
		for _, c := range cases {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			for _, v := range c.header {
				r.Header.Add("Authorization", v)
			}
			w := httptest.NewRecorder()
			ts.s.Handler().ServeHTTP(w, r)
			if c.want == nil {
				if w.Code == http.StatusUnauthorized {
					t.Errorf("%s %s: 401 for a good key", path, c.name)
				}
				continue
			}
			t.Run(path+" "+c.name, func(t *testing.T) { wantError(t, w, *c.want) })
		}
	}
}

func TestAppKeyWrongSecret401(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	tok, k, hash, err := creds.NewAppKey("acme", "shop")
	if err != nil {
		t.Fatal(err)
	}
	ts.auth.AddApp(AppCredential{Parent: Parent{"acme", "shop", "inc-1"}, Generation: k.Generation, HashHex: hash})
	if w := ts.do(http.MethodGet, "/v1/models", tok); w.Code != http.StatusOK {
		t.Fatalf("good key: %d %s", w.Code, w.Body)
	}

	_, other, _, err := creds.NewAppKey("acme", "shop")
	if err != nil {
		t.Fatal(err)
	}
	wrong := strings.Join([]string{"cik1", "acme", "shop", k.Generation, other.Secret}, ".")
	wantError(t, ts.do(http.MethodGet, "/v1/models", wrong), wire.MsgKeyInvalid.Err(""))

	// The stored hash in upper case is not the hash: Equal is exact.
	ts.auth.AddApp(AppCredential{Parent: Parent{"acme", "shop", "inc-1"}, Generation: k.Generation, HashHex: strings.ToUpper(hash)})
	wantError(t, ts.do(http.MethodGet, "/v1/models", tok), wire.MsgKeyInvalid.Err(""))

	// Source check: the secret is compared only through creds.Equal, in
	// constant time, never by == on a hash.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	direct := regexp.MustCompile(`HashHex\s*[!=]=|[!=]=\s*[\w.]*HashHex|Hash\([^)]*\)\s*[!=]=|[!=]=\s*creds\.Hash\(`)
	usesEqual := false
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if direct.Match(b) {
			t.Errorf("%s compares a credential hash with == or !=; use creds.Equal", f)
		}
		usesEqual = usesEqual || strings.Contains(string(b), "creds.Equal(c.HashHex, k.Secret)")
	}
	if !usesEqual {
		t.Error("no production file checks the app key with creds.Equal(c.HashHex, k.Secret)")
	}
}

func TestAppKeyUnknownGeneration401(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	_, k, hash, err := creds.NewAppKey("acme", "shop")
	if err != nil {
		t.Fatal(err)
	}
	ts.auth.AddApp(AppCredential{Parent: Parent{"acme", "shop", "inc-1"}, Generation: k.Generation, HashHex: hash})

	gen := "ffffffffffffffff"
	if gen == k.Generation {
		gen = "eeeeeeeeeeeeeeee"
	}
	bad := map[string]string{
		"unknown generation": strings.Join([]string{"cik1", "acme", "shop", gen, k.Secret}, "."),
		"another app":        strings.Join([]string{"cik1", "acme", "store", k.Generation, k.Secret}, "."),
		"another account":    strings.Join([]string{"cik1", "beta", "shop", k.Generation, k.Secret}, "."),
	}
	for name, tok := range bad {
		t.Run(name, func(t *testing.T) {
			wantError(t, ts.do(http.MethodGet, "/v1/models", tok), wire.MsgKeyInvalid.Err(""))
			wantError(t, ts.do(http.MethodGet, "/carlos/v1/usage", tok), wire.MsgKeyInvalid.Err(""))
		})
	}
}

// deadParents is an authority whose parents are never live, while their
// credentials are still listed.
type deadParents struct{ Authority }

func (deadParents) ParentLive(Parent) bool { return false }

func TestAppKeyRemovedFromAuthority401(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	key := ts.addApp("acme", "shop")
	keep := ts.addApp("acme", "blog")
	if w := ts.do(http.MethodGet, "/v1/models", key); w.Code != http.StatusOK {
		t.Fatalf("before removal: %d %s", w.Code, w.Body)
	}
	ts.auth.RemoveApp("acme", "shop")
	wantError(t, ts.do(http.MethodGet, "/v1/models", key), wire.MsgKeyInvalid.Err(""))
	wantError(t, ts.do(http.MethodGet, "/carlos/v1/grants/"+testGrant, key), wire.MsgKeyInvalid.Err(""))
	if w := ts.do(http.MethodGet, "/v1/models", keep); w.Code != http.StatusOK {
		t.Fatalf("another app of the account: %d %s", w.Code, w.Body)
	}

	// A credential still listed whose parent is no longer live is refused.
	ts.s.auth = deadParents{ts.auth}
	wantError(t, ts.do(http.MethodGet, "/v1/models", keep), wire.MsgKeyInvalid.Err(""))
}

func TestTaskTokenOnManagementPlane403(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	ts.addApp("acme", "shop")
	tok, _, err := creds.NewTaskToken(testGrant)
	if err != nil {
		t.Fatal(err)
	}
	counting := &countingAuthority{Authority: ts.auth}
	ts.s.auth = counting
	ts.ledger.reset()

	paths := []string{
		"/carlos/v1/grants", "/carlos/v1/grants/" + testGrant, "/carlos/v1/grants/" + testGrant + "/tokens",
		"/carlos/v1/usage", "/carlos/v1/", "/carlos/v1/other", "/carlos/v1/grants/", "/carlos/v1/grants/x/../y",
		"/carlos/v1//grants",
	}
	want := wire.MsgPermissionTaskToken.Err("")
	for _, p := range paths {
		for _, m := range allMethods {
			w := ts.do(m, p, tok)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s %s: %d, want 403", m, p, w.Code)
				continue
			}
			if m != http.MethodHead {
				wantError(t, w, want)
			}
		}
	}
	// A malformed task token is refused the same way, before any lookup.
	wantError(t, ts.do(http.MethodPost, "/carlos/v1/grants", "cit1.nope"), want)
	// While the authority is stale, grant GET and DELETE still refuse it.
	ts.auth.SetServing(errors.New("lease lapsed"))
	wantError(t, ts.do(http.MethodDelete, "/carlos/v1/grants/"+testGrant, tok), want)

	if n := counting.lookups(); n != 0 {
		t.Errorf("%d authority lookups for task tokens on the management plane, want 0", n)
	}
	if n := ts.ledger.total(); n != 0 {
		t.Errorf("%d store calls for task tokens on the management plane, want 0", n)
	}
}

func TestAuthorityStale503(t *testing.T) {
	ts := newTestServer(t)
	ts.setCurrency("acme", "eur")
	key := ts.addApp("acme", "shop")
	ts.auth.SetServing(errors.New("lease lapsed"))
	stale := refusal(wire.MsgAuthorityStale, 60*time.Second)

	for _, r := range served {
		w := ts.do(r.method, r.path, key)
		if r.path == "/carlos/v1/grants/"+testGrant && (r.method == http.MethodGet || r.method == http.MethodDelete) {
			// Reading 9: revocation and its read still work.
			if w.Code == http.StatusServiceUnavailable {
				t.Errorf("%s %s: 503 while stale, want served", r.method, r.path)
			}
			continue
		}
		t.Run(r.method+" "+r.path, func(t *testing.T) { wantError(t, w, stale) })
	}
	// The renew path is a grant path but not exempt: only GET and DELETE are.
	for _, m := range allMethods {
		p := "/carlos/v1/grants/" + testGrant
		if m == http.MethodGet || m == http.MethodDelete || m == http.MethodHead {
			continue
		}
		wantError(t, ts.do(m, p, key), stale)
		wantError(t, ts.do(m, p+"/tokens", key), stale)
	}
	// Stale comes before the bearer, and unknown paths too.
	wantError(t, ts.do(http.MethodGet, "/v1/models", ""), stale)
	wantError(t, ts.do(http.MethodGet, "/nowhere", key), stale)
	// The exempt paths still authenticate.
	wantError(t, ts.do(http.MethodGet, "/carlos/v1/grants/"+testGrant, ""), wire.MsgKeyMissing.Err(""))
	wantError(t, ts.do(http.MethodDelete, "/carlos/v1/grants/"+testGrant, "garbage"), wire.MsgKeyInvalid.Err(""))

	ts.auth.SetServing(nil)
	if w := ts.do(http.MethodGet, "/v1/models", key); w.Code != http.StatusOK {
		t.Fatalf("serving again: %d %s", w.Code, w.Body)
	}
}

func TestNotReady503(t *testing.T) {
	ctx := t.Context()
	notReady := refusal(wire.MsgNotReady, 60*time.Second)

	t.Run("starting", func(t *testing.T) {
		ts := newTestServer(t, withoutRecover())
		ts.setCurrency("acme", "eur")
		key := ts.addApp("acme", "shop")
		ts.auth.SetServing(errors.New("lease lapsed")) // not ready comes first
		for _, r := range served {
			for _, bearer := range []string{"", key} {
				wantError(t, ts.do(r.method, r.path, bearer), notReady)
			}
		}
		wantError(t, ts.do(http.MethodGet, "/nowhere", key), notReady)
		ts.auth.SetServing(nil)
		if err := ts.s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if w := ts.do(http.MethodGet, "/v1/models", key); w.Code != http.StatusOK {
			t.Fatalf("after Recover: %d %s", w.Code, w.Body)
		}
		// Recover on a ready server does nothing.
		ts.ledger.reset()
		if err := ts.s.Recover(ctx); err != nil || ts.ledger.total() != 0 {
			t.Fatalf("second Recover: %v, %d store calls", err, ts.ledger.total())
		}
	})

	t.Run("recovering", func(t *testing.T) {
		var during *httptest.ResponseRecorder
		var state readiness
		h := &hooks{}
		ts := newTestServer(t, withoutRecover(), withHooks(h))
		ts.setCurrency("acme", "eur")
		key := ts.addApp("acme", "shop")
		h.duringRecover = func() {
			state = ts.s.state()
			during = ts.do(http.MethodGet, "/v1/models", key)
		}
		if err := ts.s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if state != recovering || during == nil {
			t.Fatalf("duringRecover: state %v, response %v", state, during)
		}
		wantError(t, during, notReady)
	})

	t.Run("restore pending", func(t *testing.T) {
		ts := newTestServer(t, withoutRecover())
		ts.setCurrency("acme", "eur")
		key := ts.addApp("acme", "shop")
		if err := ts.st.SetRestorePending(ctx); err != nil {
			t.Fatal(err)
		}
		if err := ts.s.Recover(ctx); err != nil {
			t.Fatalf("Recover on a pending store: %v, want nil", err)
		}
		if ts.s.state() != starting {
			t.Fatalf("state %v, want starting", ts.s.state())
		}
		wantError(t, ts.do(http.MethodGet, "/v1/models", key), notReady)
		if !ts.logs.has("restore confirm") {
			t.Fatalf("no restore log: %q", ts.logs.Lines())
		}
		if err := ts.st.ConfirmRestore(ctx); err != nil {
			t.Fatal(err)
		}
		if err := ts.s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if w := ts.do(http.MethodGet, "/v1/models", key); w.Code != http.StatusOK {
			t.Fatalf("after confirm and Recover: %d %s", w.Code, w.Body)
		}
	})

	t.Run("failed recovery", func(t *testing.T) {
		ts := newTestServer(t, withoutRecover())
		ts.setCurrency("acme", "eur")
		key := ts.addApp("acme", "shop")
		boom := errors.New("disk gone")
		for _, method := range []string{"RestorePending", "LiveGrants"} {
			ts.ledger.fail(method, boom)
			if err := ts.s.Recover(ctx); !errors.Is(err, boom) {
				t.Fatalf("%s failing: Recover = %v, want %v", method, err, boom)
			}
			if ts.s.state() != starting {
				t.Fatalf("%s failing: state %v, want starting", method, ts.s.state())
			}
			wantError(t, ts.do(http.MethodGet, "/v1/models", key), notReady)
			ts.ledger.fail(method, nil)
		}
		if err := ts.s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if w := ts.do(http.MethodGet, "/v1/models", key); w.Code != http.StatusOK {
			t.Fatalf("after a retry: %d %s", w.Code, w.Body)
		}
	})

	t.Run("draining", func(t *testing.T) {
		ts := newTestServer(t)
		ts.setCurrency("acme", "eur")
		key := ts.addApp("acme", "shop")
		ts.s.Drain(ctx)
		// D5 (Fable final I1): grant GET and DELETE are still served, so
		// an unknown grant is 404; every other route is 503 draining.
		for _, r := range served {
			want := refusal(wire.MsgNotReady, 5*time.Second)
			if rt, _ := match(httptest.NewRequest(r.method, r.path, nil)); rt.grantRead() {
				want = *notFoundGrant()
			}
			wantError(t, ts.do(r.method, r.path, key), want)
		}
	})
}

func TestModelsListByCurrency(t *testing.T) {
	ts := newTestServer(t)
	eur := Price{Version: "p1", Input: 1, Output: 2}
	usd := Price{Version: "p1", Input: 3, Output: 4}
	ts.auth.SetAlias(Alias{Name: "fast", Vendor: "v", Model: "m1"}, VendorPrice{}, map[string]Price{"eur": eur, "usd": usd}, "p1")
	ts.auth.SetAlias(Alias{Name: "deep", Vendor: "v", Model: "m2"}, VendorPrice{}, map[string]Price{"usd": usd}, "p1")
	ts.auth.SetAlias(Alias{Name: "cheap", Vendor: "v", Model: "m3"}, VendorPrice{}, map[string]Price{"eur": eur}, "p1")
	ts.auth.SetAlias(Alias{Name: "zed", Vendor: "v", Model: "m4"}, VendorPrice{}, map[string]Price{"eur": eur, "gbp": eur}, "p1")
	ts.setCurrency("acme", "eur")
	ts.setCurrency("gamma", "usd")
	acme := ts.addApp("acme", "shop")
	beta := ts.addApp("beta", "shop")
	gamma := ts.addApp("gamma", "shop")

	entry := func(id string) string {
		return `{"id":"` + id + `","object":"model","created":0,"owned_by":"carlos"}`
	}
	list := func(ids ...string) string {
		var e []string
		for _, id := range ids {
			e = append(e, entry(id))
		}
		return `{"object":"list","data":[` + strings.Join(e, ",") + `]}`
	}
	check := func(key, want string) {
		t.Helper()
		w := ts.do(http.MethodGet, "/v1/models", key)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("got %d %s\nwant 200 %s", w.Code, w.Body, want)
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type %q", ct)
		}
	}
	check(acme, list("cheap", "fast", "zed"))
	check(gamma, list("deep", "fast"))
	check(beta, list()) // no currency: [] and never null

	// A set currency is cached; an unset one is read each time.
	ts.ledger.fail("Currency", errors.New("disk gone"))
	check(acme, list("cheap", "fast", "zed"))
	wantError(t, ts.do(http.MethodGet, "/v1/models", beta), wire.MsgRetry.Err(""))
	ts.ledger.fail("Currency", nil)
	ts.setCurrency("beta", "gbp")
	check(beta, list("zed"))
}
