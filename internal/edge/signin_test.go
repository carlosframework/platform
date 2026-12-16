package edge

// The sign-in gate's edge (#852, plan Task 6; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §3.2-§3.8, §9),
// driven through ServeHTTP.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/signin"
)

const (
	sgAcct    = "kqzvbmt"
	sgApp     = "notes"
	sgHost    = "notes.kqzvbmt.apps.example.com"
	sgNS      = "notes.paul.apps.example.com" // the namespace-derived alias: a closed name
	sgOpen    = "open.kqzvbmt.apps.example.com"
	sgGID     = "0123456789abcdef0123456789abcdef"
	sgConsole = "https://console.example.com"
	sgCol     = sgConsole + " " + sgGID
	sgSub     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sgNext    = "/orders?x=1"
)

// fakeSigninLists is the admission's lists seam (pre-flight F8).
type fakeSigninLists struct {
	mu      sync.Mutex
	revoked map[string]bool
	stale   bool // no current list for the account
	calls   int
}

func (f *fakeSigninLists) Admits(sqid, sub string, _ time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return !f.stale && sqid == sgAcct && !f.revoked[sub]
}

type signinScene struct {
	e       *Edge
	reg     *registry.Registry
	store   release.Store
	root    ed25519.PrivateKey
	meshKey []byte
	lists   *fakeSigninLists
	hash    string
	appAddr string
	mu      sync.Mutex
	saw     []string // the Cookie header of every request the apps saw
}

func (s *signinScene) appSaw() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.saw
	s.saw = nil
	return out
}

// newSigninScene is one box (box) holding the sign-in target sgHost by
// exact key, its namespace alias sgNS and an ungated sgOpen, over store,
// whose mesh key it mints if none is there.
func newSigninScene(t *testing.T, store release.Store, box string) *signinScene {
	t.Helper()
	s := &signinScene{store: store, lists: &fakeSigninLists{revoked: map[string]bool{}}}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.saw = append(s.saw, r.Header.Get("Cookie"))
		s.mu.Unlock()
		w.Header().Set("Cache-Control", "public, max-age=600")
		io.WriteString(w, "app:"+r.Host+r.URL.Path)
	}))
	t.Cleanup(app.Close)
	s.appAddr = app.Listener.Addr().String()
	var err error
	if s.hash, err = gate.Hash("unknowable password"); err != nil {
		t.Fatal(err)
	}
	s.reg = openReg(t)
	for _, rt := range []registry.Route{
		{Host: sgHost, Kind: "instance", Addr: app.Listener.Addr().String(), Status: "ready", Account: sgAcct, App: sgApp},
		{Host: sgOpen, Kind: "instance", Addr: app.Listener.Addr().String(), Status: "ready", Account: sgAcct, App: "open"},
	} {
		if err := s.reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.reg.SetGate(sgHost, s.hash, sgCol); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.UpsertAlias(registry.RouteAlias{Alias: sgNS, Host: sgHost, Account: sgAcct, App: sgApp, CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if s.e, err = New(s.reg, &fakeActivator{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.e.probers.Stop)
	if err := mintMeshKey(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	m := newHomeMap(store, box)
	refreshHomeMap(t, m)
	s.e.homes.Store(m)
	if s.meshKey, _ = m.meshKeys(); len(s.meshKey) == 0 {
		t.Fatal("precondition: no mesh key mirrored")
	}
	var pub ed25519.PublicKey
	if pub, s.root, err = ed25519.GenerateKey(nil); err != nil {
		t.Fatal(err)
	}
	s.e.staticStore, s.e.staticPub = store, pub
	s.e.useSigninLists(s.lists)
	return s
}

// signinServe serves one request at e, with cookies as the Cookie header.
func signinServe(e *Edge, method, host, target string, cookies ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+host+target, nil)
	if len(cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(cookies, "; "))
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func (s *signinScene) get(host, target string, cookies ...string) *httptest.ResponseRecorder {
	return signinServe(s.e, http.MethodGet, host, target, cookies...)
}

// mintPass is the console's pass for sgHost (spec §3.5 step 10), changed by
// mut first.
func mintPass(t *testing.T, root ed25519.PrivateKey, iat time.Time, mut func(*signin.Pass)) string {
	t.Helper()
	p, err := signin.NewPass(sgAcct, sgApp, sgHost, sgSub, sgGID, iat)
	if err != nil {
		t.Fatal(err)
	}
	if mut != nil {
		mut(&p)
	}
	raw, err := signin.SignPass(root, p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// signRawPass signs a pass payload the signer itself would refuse, as a
// root-key holder could.
func signRawPass(t *testing.T, root ed25519.PrivateKey, iat time.Time, mut func(*signin.Pass)) string {
	t.Helper()
	p, err := signin.NewPass(sgAcct, sgApp, sgHost, sgSub, sgGID, iat)
	if err != nil {
		t.Fatal(err)
	}
	mut(&p)
	b, _ := json.Marshal(p)
	enc := base64.RawURLEncoding.EncodeToString(b)
	return enc + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(root, []byte("carlos signin-pass v1\n"+enc)))
}

func passCookie(raw string) string { return gate.SigninCookieName + "=" + raw }

func respCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func wantLegHeaders(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if cc, rp := rec.Header().Get("Cache-Control"), rec.Header().Get("Referrer-Policy"); cc != "no-store" || rp != "no-referrer" {
		t.Fatalf("%s: Cache-Control %q, Referrer-Policy %q; want no-store, no-referrer", what, cc, rp)
	}
}

func wantSigninPage(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, link bool) {
	t.Helper()
	b := rec.Body.String()
	if rec.Code != status || !strings.Contains(b, "Sign-in required") {
		t.Fatalf("%s: %d %q, want the Sign-in page at %d", what, rec.Code, b, status)
	}
	if got := strings.Contains(b, "href="); got != link {
		t.Fatalf("%s: link offered %v, want %v:\n%s", what, got, link, b)
	}
	wantLegHeaders(t, what, rec)
	if rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("%s: X-Robots-Tag %q", what, rec.Header().Get("X-Robots-Tag"))
	}
}

// signinFlow is the whole flow of spec §3 at serve, with the test as the
// console: the page, start, key (its voucher checked as authorize checks
// it), the console's pass sealed to the key leg's pk, callback, and the app.
// It returns the pass cookie.
func signinFlow(t *testing.T, serve func(target string, cookies ...string) *httptest.ResponseRecorder, meshKey []byte, root ed25519.PrivateKey) *http.Cookie {
	t.Helper()
	page := serve(sgNext)
	wantSigninPage(t, "no pass", page, http.StatusUnauthorized, true)
	startLink := signin.LegPrefix + "/start?next=" + url.QueryEscape(sgNext)
	if !strings.Contains(page.Body.String(), `href="`+strings.ReplaceAll(startLink, "&", "&amp;")+`"`) {
		t.Fatalf("page link: want %q in\n%s", startLink, page.Body.String())
	}

	start := serve(startLink)
	if start.Code != http.StatusSeeOther {
		t.Fatalf("start: %d %q", start.Code, start.Body.String())
	}
	wantLegHeaders(t, "start", start)
	if loc, want := start.Header().Get("Location"), sgConsole+"/signin/begin?h="+sgHost+"&next="+url.QueryEscape(sgNext); loc != want {
		t.Fatalf("start Location %q, want %q", loc, want)
	}
	if len(start.Result().Cookies()) != 0 {
		t.Fatalf("start set a cookie: %v", start.Result().Cookies())
	}

	attempt, err := signin.NewAttemptID()
	if err != nil {
		t.Fatal(err)
	}
	key := serve(signin.LegPrefix + "/key?attempt=" + attempt)
	if key.Code != http.StatusSeeOther {
		t.Fatalf("key: %d %q", key.Code, key.Body.String())
	}
	wantLegHeaders(t, "key", key)
	loc, err := url.Parse(key.Header().Get("Location"))
	if err != nil || loc.Scheme+"://"+loc.Host != sgConsole || loc.Path != "/signin/authorize" {
		t.Fatalf("key Location %q", key.Header().Get("Location"))
	}
	q := loc.Query()
	pk, state, v := q.Get("pk"), q.Get("state"), q.Get("v")
	if q.Get("attempt") != attempt || q.Get("h") != sgHost || !signin.VerifyVoucher(meshKey, nil, attempt, sgHost, pk, state, v) {
		t.Fatalf("authorize query %v does not verify", q)
	}
	tx := respCookie(key, gate.SigninTxCookieName)
	if tx == nil {
		t.Fatal("key leg set no tx cookie")
	}

	pass := mintPass(t, root, time.Now(), nil)
	sealed, err := signin.Seal(pk, attempt, state, sgHost, pass, sgNext)
	if err != nil {
		t.Fatal(err)
	}
	cb := serve(signin.LegPrefix+"/callback?s="+sealed+"&state="+state, tx.Name+"="+tx.Value)
	if cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != sgNext {
		t.Fatalf("callback: %d -> %q %q", cb.Code, cb.Header().Get("Location"), cb.Body.String())
	}
	wantLegHeaders(t, "callback", cb)
	got := respCookie(cb, gate.SigninCookieName)
	if got == nil || got.Value != pass {
		t.Fatalf("callback pass cookie %v", got)
	}
	if cleared := respCookie(cb, gate.SigninTxCookieName); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("callback did not clear the tx cookie: %v", cleared)
	}

	app := serve(sgNext, "keep=1", passCookie(pass), tx.Name+"="+tx.Value)
	if app.Code != http.StatusOK || app.Body.String() != "app:"+sgHost+"/orders" {
		t.Fatalf("with the pass: %d %q", app.Code, app.Body.String())
	}
	if cc := app.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("admitted response Cache-Control %q, want private, no-store", cc)
	}
	return got
}

func TestSigninFullFlowOnRecordHost(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	serve := func(target string, cookies ...string) *httptest.ResponseRecorder {
		return s.get(sgHost, target, cookies...)
	}
	signinFlow(t, serve, s.meshKey, s.root)
	if saw := s.appSaw(); len(saw) != 1 || saw[0] != "keep=1" {
		t.Fatalf("the app saw %q, want only the admitted request with keep=1", saw)
	}
}

// The tx and pass cookies (spec §3.4, §3.6): host-only __Host- cookies,
// HttpOnly, Secure, Lax, Path=/, no Domain; the tx cookie lives 10 minutes
// and carries this attempt, this host and a P-256 key.
func TestSigninTxCookies(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	attempt, _ := signin.NewAttemptID()
	key := s.get(sgHost, signin.LegPrefix+"/key?attempt="+attempt)
	tx := respCookie(key, gate.SigninTxCookieName)
	if tx == nil || tx.Path != "/" || tx.Domain != "" || !tx.HttpOnly || !tx.Secure || tx.SameSite != http.SameSiteLaxMode || tx.MaxAge != 600 {
		t.Fatalf("tx cookie %+v", tx)
	}
	got, sk, ok := readSigninTx(tx.Value)
	loc, _ := url.Parse(key.Header().Get("Location"))
	if !ok || sk == nil || got.Host != sgHost || got.Attempt != attempt || got.State != loc.Query().Get("state") ||
		got.Exp < time.Now().Add(9*time.Minute).Unix() || got.Exp > time.Now().Add(10*time.Minute).Unix() {
		t.Fatalf("tx payload %+v ok %v", got, ok)
	}

	cookie := signinFlow(t, func(target string, cookies ...string) *httptest.ResponseRecorder {
		return s.get(sgHost, target, cookies...)
	}, s.meshKey, s.root)
	if cookie.Path != "/" || cookie.Domain != "" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode ||
		cookie.MaxAge < 11*3600 || cookie.MaxAge > 12*3600 {
		t.Fatalf("pass cookie %+v", cookie)
	}

	// A callback with the wrong state, another host's tx, an expired tx,
	// an unreadable tx or none at all gets the Sign-in page and no pass.
	pk, state := loc.Query().Get("pk"), loc.Query().Get("state")
	sealed, err := signin.Seal(pk, attempt, state, sgHost, mintPass(t, s.root, time.Now(), nil), "/")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := signin.NewState()
	forge := func(mut func(*signinTx)) string {
		v := got
		mut(&v)
		b, _ := json.Marshal(v)
		return gate.SigninTxCookieName + "=" + base64.RawURLEncoding.EncodeToString(b)
	}
	for name, c := range map[string]struct{ state, cookie string }{
		"wrong state":    {other, tx.Name + "=" + tx.Value},
		"other host":     {state, forge(func(x *signinTx) { x.Host = sgOpen })},
		"expired":        {state, forge(func(x *signinTx) { x.Exp = time.Now().Add(-time.Second).Unix() })},
		"other attempt":  {state, forge(func(x *signinTx) { x.Attempt, _ = signin.NewAttemptID() })},
		"unreadable":     {state, gate.SigninTxCookieName + "=bm90IGpzb24"},
		"no tx":          {state, "a=1"},
		"invalid state":  {"zz", tx.Name + "=" + tx.Value},
		"no sealed":      {state, tx.Name + "=" + tx.Value},
		"pass not valid": {state, tx.Name + "=" + tx.Value},
	} {
		target := signin.LegPrefix + "/callback?s=" + sealed + "&state=" + c.state
		if name == "no sealed" {
			target = signin.LegPrefix + "/callback?state=" + c.state
		}
		if name == "pass not valid" {
			bad, _ := signin.Seal(pk, attempt, state, sgHost, mintPass(t, s.root, time.Now(), func(p *signin.Pass) { p.GID = strings.Repeat("f", 32) }), "/")
			target = signin.LegPrefix + "/callback?s=" + bad + "&state=" + c.state
		}
		rec := s.get(sgHost, target, c.cookie)
		wantSigninPage(t, name, rec, http.StatusUnauthorized, true)
		if respCookie(rec, gate.SigninCookieName) != nil {
			t.Fatalf("%s: a pass cookie was set", name)
		}
		if !strings.Contains(rec.Body.String(), `href="/.carlos/signin/start?next=%2F"`) {
			t.Fatalf("%s: the fresh start link must not carry the callback's query:\n%s", name, rec.Body.String())
		}
	}
}

// TestSigninNoPass401: no pass, the Sign-in page at 401 with the link, on
// GET and HEAD (no body), and the app never sees the request.
func TestSigninNoPass401(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	wantSigninPage(t, "GET", s.get(sgHost, "/docs"), http.StatusUnauthorized, true)
	head := signinServe(s.e, http.MethodHead, sgHost, "/docs")
	if head.Code != http.StatusUnauthorized || head.Body.Len() != 0 || head.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HEAD: %d %q %q", head.Code, head.Body.String(), head.Header().Get("Cache-Control"))
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %d requests", len(saw))
	}
}

// TestSigninClosedName: the namespace alias of a sign-in target (spec §3):
// every request the page naming the record host, no link; the legs a plain
// 404; no sign-in cookie set or read, even with a valid pass.
func TestSigninClosedName(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	pass := passCookie(mintPass(t, s.root, time.Now(), nil))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := signinServe(s.e, method, sgNS, "/x", pass)
		wantSigninPage(t, method+" closed name", rec, http.StatusUnauthorized, false)
		if want := "<code>" + sgNS + "</code> is private. To sign in, go to <code>" + sgHost + "</code>."; !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("closed-name page lacks %q:\n%s", want, rec.Body.String())
		}
	}
	attempt, _ := signin.NewAttemptID()
	for _, leg := range []string{"/start?next=/", "/key?attempt=" + attempt, "/callback?s=x&state=y"} {
		rec := s.get(sgNS, signin.LegPrefix+leg, pass)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("closed-name leg %s: %d %q cookies %v", leg, rec.Code, rec.Header().Get("Cache-Control"), rec.Result().Cookies())
		}
	}
	if s.lists.calls != 0 {
		t.Fatal("a closed name read a pass")
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q", saw)
	}
}

// TestSigninNamespaceHandover: once the namespace name points at another
// tenant's app, a browser's sign-in cookies for the old target never reach
// that app, and the legs there are a plain 404.
func TestSigninNamespaceHandover(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	pass := passCookie(mintPass(t, s.root, time.Now(), nil))
	if err := s.reg.UpsertAlias(registry.RouteAlias{Alias: sgNS, Host: sgOpen, Account: sgAcct, App: "open", CreatedAt: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	rec := s.get(sgNS, "/x", "a=1", pass, gate.SigninTxCookieName+"=tx")
	if rec.Code != http.StatusOK {
		t.Fatalf("handed-over name: %d %q", rec.Code, rec.Body.String())
	}
	if saw := s.appSaw(); len(saw) != 1 || saw[0] != "a=1" {
		t.Fatalf("the new app saw %q, want a=1 only", saw)
	}
	if rec := s.get(sgNS, signin.LegPrefix+"/callback?s=x&state=y", pass); rec.Code != http.StatusNotFound {
		t.Fatalf("leg on the handed-over name: %d", rec.Code)
	}
}

// TestSigninGatePOSTNoCompare: POST /.carlos/gate on a sign-in target is the
// Sign-in page, 401: no bcrypt compare (the right password does not open
// it) and no limiter token (no 429 however many come).
func TestSigninGatePOSTNoCompare(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	for i := 0; i < 12; i++ {
		pw := "wrong password"
		if i == 11 {
			pw = "unknowable password"
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+sgHost+gate.LoginPath, strings.NewReader(url.Values{"password": {pw}, "next": {"/"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		s.e.ServeHTTP(rec, req)
		wantSigninPage(t, "login POST", rec, http.StatusUnauthorized, true)
		if len(rec.Result().Cookies()) != 0 {
			t.Fatalf("login POST %d set %v", i, rec.Result().Cookies())
		}
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q", saw)
	}
}

// TestSigninRefusesForgedExpiredWrongGidRevoked: every pass §3.7 refuses is
// the Sign-in page, and the app never sees the request.
func TestSigninRefusesForgedExpiredWrongGidRevoked(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	_, other, _ := ed25519.GenerateKey(nil)
	now := time.Now()
	cases := map[string]string{
		"forged":         mintPass(t, other, now, nil),
		"expired":        mintPass(t, s.root, now.Add(-12*time.Hour-time.Minute), nil),
		"future iat":     mintPass(t, s.root, now.Add(6*time.Minute), nil),
		"wrong gid":      mintPass(t, s.root, now, func(p *signin.Pass) { p.GID = strings.Repeat("f", 32) }),
		"wrong app":      mintPass(t, s.root, now, func(p *signin.Pass) { p.App = "other"; p.Host = "other." + sgAcct + ".apps.example.com" }),
		"wrong host":     mintPass(t, s.root, now, func(p *signin.Pass) { p.Host = sgApp + "." + sgAcct + ".apps.other.com" }),
		"too long":       signRawPass(t, s.root, now, func(p *signin.Pass) { p.EXP = p.IAT + 13*3600 }),
		"not a pass":     "x.y",
		"revoked member": "revoked",
		"stale list":     "stale",
	}
	for name, raw := range cases {
		s.lists.mu.Lock()
		s.lists.revoked, s.lists.stale = map[string]bool{}, false
		switch raw {
		case "revoked":
			s.lists.revoked[sgSub] = true
			raw = mintPass(t, s.root, now, nil)
		case "stale":
			s.lists.stale = true
			raw = mintPass(t, s.root, now, nil)
		}
		s.lists.mu.Unlock()
		wantSigninPage(t, name, s.get(sgHost, "/", passCookie(raw)), http.StatusUnauthorized, true)
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q", saw)
	}
	// The same lists, cleared, admit a good pass: the cases above failed on
	// their own fault.
	s.lists.mu.Lock()
	s.lists.revoked, s.lists.stale = map[string]bool{}, false
	s.lists.mu.Unlock()
	if rec := s.get(sgHost, "/", passCookie(mintPass(t, s.root, now, nil))); rec.Code != http.StatusOK {
		t.Fatalf("a good pass: %d", rec.Code)
	}
	// Several pass cookies: any that verifies admits (a sibling may plant
	// one that sorts first).
	if rec := s.get(sgHost, "/", passCookie(cases["forged"]), passCookie(mintPass(t, s.root, now, nil))); rec.Code != http.StatusOK {
		t.Fatalf("a good pass behind a planted one: %d", rec.Code)
	}
}

// TestSigninRefusesCarlosGate: a valid carlos_gate for the record host,
// minted under the row's own hash, never opens a sign-in target.
func TestSigninRefusesCarlosGate(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	g := gate.CookieName + "=" + gate.Mint(sgHost, s.hash, time.Now().Add(time.Hour))
	wantSigninPage(t, "carlos_gate", s.get(sgHost, "/", g), http.StatusUnauthorized, true)
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q", saw)
	}
}

// TestSigninNoPubkeyNoStoreAdmitsNobody: an edge with no release key, no
// deployment store or no lists (enableStaticFromEnv's preconditions, Task
// 7's mirror) admits nobody, and neither does a row whose column it cannot
// read.
func TestSigninNoPubkeyNoStoreAdmitsNobody(t *testing.T) {
	for _, c := range []string{"no pubkey", "no store", "no lists", "bad column"} {
		s := newSigninScene(t, meshTestStore(t), "annie")
		pass := passCookie(mintPass(t, s.root, time.Now(), nil))
		if rec := s.get(sgHost, "/", pass); rec.Code != http.StatusOK {
			t.Fatalf("%s: precondition: a good pass got %d", c, rec.Code)
		}
		link := true
		switch c {
		case "no pubkey":
			s.e.staticPub = nil
		case "no store":
			s.e.staticStore = nil
		case "no lists":
			s.e.useSigninLists(nil)
		case "bad column":
			if err := s.reg.SetGate(sgHost, s.hash, sgConsole+"/x "+sgGID); err != nil {
				t.Fatal(err)
			}
			if err := s.e.Reload(); err != nil {
				t.Fatal(err)
			}
			link = false
			if rec := s.get(sgHost, signin.LegPrefix+"/start?next=/"); rec.Code != http.StatusUnauthorized || rec.Header().Get("Location") != "" {
				t.Fatalf("bad column start: %d %q", rec.Code, rec.Header().Get("Location"))
			}
		}
		s.appSaw()
		wantSigninPage(t, c, s.get(sgHost, "/", pass), http.StatusUnauthorized, link)
		if saw := s.appSaw(); len(saw) != 0 {
			t.Fatalf("%s: the app saw %q", c, saw)
		}
	}
}

// TestSigninKeyNoMeshKey503: the key leg on an edge with no mesh key is the
// Sign-in page at 503, sets no cookie and names no console; a malformed
// attempt is the page at 401.
func TestSigninKeyNoMeshKey503(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	for _, bad := range []string{"", "short", strings.Repeat("A", 23), strings.Repeat("A", 21) + "B"} {
		rec := s.get(sgHost, signin.LegPrefix+"/key?attempt="+url.QueryEscape(bad))
		wantSigninPage(t, "attempt "+bad, rec, http.StatusUnauthorized, true)
		if len(rec.Result().Cookies()) != 0 {
			t.Fatalf("attempt %q: cookies %v", bad, rec.Result().Cookies())
		}
	}
	s.e.homes.Store(nil)
	attempt, _ := signin.NewAttemptID()
	rec := s.get(sgHost, signin.LegPrefix+"/key?attempt="+attempt)
	wantSigninPage(t, "no mesh key", rec, http.StatusServiceUnavailable, true)
	if rec.Header().Get("Retry-After") != "10" || rec.Header().Get(answerHeader) == "" {
		t.Fatalf("no mesh key: 503 without Retry-After and its site: %v", rec.Header())
	}
	if !strings.Contains(rec.Body.String(), "Sign-in isn’t available right now.") || len(rec.Result().Cookies()) != 0 || rec.Header().Get("Location") != "" {
		t.Fatalf("no mesh key: %q cookies %v", rec.Body.String(), rec.Result().Cookies())
	}
}

// TestSigninLegHeaders: every leg answer, success or failure, is no-store
// and no-referrer, and the start leg sets no cookie.
func TestSigninLegHeaders(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	attempt, _ := signin.NewAttemptID()
	for _, target := range []string{
		"/start?next=/a", "/start", "/start?next=//evil.example/", "/key?attempt=" + attempt, "/key?attempt=x",
		"/callback?s=x&state=y", "/other", "/start/",
	} {
		rec := s.get(sgHost, signin.LegPrefix+target)
		wantLegHeaders(t, target, rec)
	}
	for _, target := range []string{"/start?next=//evil.example/", "/start?next=/.carlos/signin/key", "/start?next=" + url.QueryEscape("/%2e%63arlos/x")} {
		loc := s.get(sgHost, signin.LegPrefix+target).Header().Get("Location")
		if !strings.HasSuffix(loc, "&next=%2F") {
			t.Fatalf("start %s: Location %q, want next=/", target, loc)
		}
	}
	post := signinServe(s.e, http.MethodPost, sgHost, signin.LegPrefix+"/start?next=/")
	if post.Code != http.StatusNotFound {
		t.Fatalf("POST start: %d", post.Code)
	}
	wantLegHeaders(t, "POST start", post)
}

// TestSigninLegs404OffTarget: a leg path anywhere but a sign-in target is a
// plain no-store 404, never the app: an ungated row, a password-gated row,
// a host served only through a catch-all with no owner elsewhere, and a
// path target (pre-flight F4: admitGate answers it whatever the arm).
func TestSigninLegs404OffTarget(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	if err := s.reg.Upsert(registry.Route{Host: "*.wild.example.com", Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: "wild"}); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.Upsert(registry.Route{Host: "pw.example.com", Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.SetGate("pw.example.com", s.hash, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	attempt, _ := signin.NewAttemptID()
	for _, host := range []string{sgOpen, "pw.example.com", "x.wild.example.com"} {
		for _, leg := range []string{"/start?next=/", "/key?attempt=" + attempt, "/callback?s=x&state=y", "", "/", "/anything"} {
			for _, prefix := range []string{signin.LegPrefix, "/.CARLOS/signin", "/a/../.carlos/signin"} {
				rec := s.get(host, prefix+leg)
				if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" || strings.HasPrefix(rec.Body.String(), "app:") {
					t.Fatalf("%s%s%s: %d %q %q", host, prefix, leg, rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
				}
			}
		}
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("an app saw %q", saw)
	}
	// The catch-all's 404 came from admitGate (no exact key): F4.
	if s.e.servesExactly("x.wild.example.com") {
		t.Fatal("precondition: the catch-all host must not be an exact key")
	}
}

// TestSigninCarlosGateRuleUnchanged: on a route that is not a sign-in target
// carlos_gate keeps today's rule exactly: a password gate's Admit strips
// it, an ungated route selected by its own name passes it, and the sign-in
// cookies go either way.
func TestSigninCarlosGateRuleUnchanged(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	if err := s.reg.Upsert(registry.Route{Host: "pw.example.com", Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.SetGate("pw.example.com", s.hash, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	sg := []string{passCookie("p"), gate.SigninTxCookieName + "=t"}
	g := gate.CookieName + "=" + gate.Mint("pw.example.com", s.hash, time.Now().Add(time.Hour))
	if rec := s.get("pw.example.com", "/", append([]string{"a=1", g}, sg...)...); rec.Code != http.StatusOK {
		t.Fatalf("password gate: %d", rec.Code)
	}
	if rec := s.get(sgOpen, "/", append([]string{"a=1", g}, sg...)...); rec.Code != http.StatusOK {
		t.Fatalf("ungated: %d", rec.Code)
	}
	if saw := s.appSaw(); len(saw) != 2 || saw[0] != "a=1" || saw[1] != "a=1; "+g {
		t.Fatalf("the apps saw %q", saw)
	}
}

// TestSigninUnreadableCookie400: a sign-in cookie net/http cannot read is
// refused with the 400 page wherever tenant code would get the request:
// before an ungated app, after a password gate's Admit, after a sign-in
// admission.
func TestSigninUnreadableCookie400(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	bad := gate.SigninTxCookieName + `=a"b`
	for _, c := range []struct{ host, cookie string }{
		{sgOpen, bad},
		{sgHost, passCookie(mintPass(t, s.root, time.Now(), nil)) + "; " + bad},
	} {
		rec := s.get(c.host, "/", "a=1", c.cookie)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "This request can’t be read") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %q", c.host, rec.Code, rec.Body.String())
		}
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q", saw)
	}
}

// TestSigninUnreadableCookieBesideGateCookie: carlos_gate beside the sign-in
// cookies hides nothing. Stripping either cookie rewrites the header from the
// cookies net/http read, dropping the rest, so both sign-in names are judged
// on the header as it came: a valid pass, a stale carlos_gate and an
// unreadable sign-in cookie are the 400, not an admission.
func TestSigninUnreadableCookieBesideGateCookie(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	pass := passCookie(mintPass(t, s.root, time.Now(), nil))
	stale := gate.CookieName + "=stale"
	for _, bad := range []string{gate.SigninTxCookieName + `=a"b`, gate.SigninCookieName + `=a"b`} {
		rec := s.get(sgHost, "/", stale, pass, bad)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "This request can’t be read") {
			t.Errorf("%s: %d %q, want the 400 page", bad, rec.Code, rec.Body.String())
		}
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q", saw)
	}
	// The same cookies, all readable, are admitted and all stripped.
	if rec := s.get(sgHost, "/", "a=1", stale, pass, gate.SigninTxCookieName+"=t"); rec.Code != http.StatusOK {
		t.Fatalf("readable cookies: %d", rec.Code)
	}
	if saw := s.appSaw(); len(saw) != 1 || saw[0] != "a=1" {
		t.Fatalf("the app saw %q, want a=1 alone", saw)
	}
}

// TestSigninCookiesScannedOnce: a request handed to an app is judged for the
// sign-in cookies once (spec §9), ungated, behind a password, on a sign-in
// target or a path target. The counter counts judgments, not walks of the
// header. A request that names neither cookie costs that one scan, and its
// Cookie header reaches the app byte for byte, odd spellings included. One
// with a leftover sign-in cookie is parsed again, to count the cookies
// net/http read and to rebuild the header without it.
func TestSigninCookiesScannedOnce(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	const pw, docs = "pw.example.com", "docs.kqzvbmt.apps.example.com"
	for host, app := range map[string]string{pw: "pw", docs: "docs"} {
		if err := s.reg.Upsert(registry.Route{Host: host, Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: app}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.reg.SetGate(pw, s.hash, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.UpsertPath(registry.RoutePath{Host: sgOpen, Prefix: "docs", Target: docs, Account: sgAcct, App: "open"}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	scans := 0
	gate.OnSigninCookieScan(func(*http.Request) { scans++ })
	t.Cleanup(func() { gate.OnSigninCookieScan(nil) })
	const odd = `a=1;  weird="q";b = 2; =x`
	password := gate.CookieName + "=" + gate.Mint(pw, s.hash, time.Now().Add(time.Hour))
	for _, c := range []struct{ what, host, path, cookie, saw string }{
		{"ungated, no cookie", sgOpen, "/", "", ""},
		{"ungated, app cookies", sgOpen, "/", odd, odd},
		{"path target, app cookies", sgOpen, "/docs/x", odd, odd},
		{"ungated, a leftover pass", sgOpen, "/", "a=1; " + passCookie("p"), "a=1"},
		{"password gate", pw, "/", "a=1; " + password, "a=1"},
		{"sign-in target", sgHost, "/", "a=1; " + passCookie(mintPass(t, s.root, time.Now(), nil)), "a=1"},
	} {
		scans = 0
		var cookies []string
		if c.cookie != "" {
			cookies = []string{c.cookie}
		}
		if rec := s.get(c.host, c.path, cookies...); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", c.what, rec.Code)
		}
		if scans != 1 {
			t.Errorf("%s: the header was scanned %d times, want once", c.what, scans)
		}
		if saw := s.appSaw(); len(saw) != 1 || saw[0] != c.saw {
			t.Errorf("%s: the app saw %q, want %q", c.what, saw, c.saw)
		}
	}
}

// TestSigninStripKeepsUnreadableGateCookieRule: an unreadable carlos_gate on
// a path target is refused 400 (gate.StripCookie's rule), and a leftover
// sign-in cookie beside it does not change that.
func TestSigninStripKeepsUnreadableGateCookieRule(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	if err := s.reg.Upsert(registry.Route{Host: "docs.kqzvbmt.apps.example.com", Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: "docs"}); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.UpsertPath(registry.RoutePath{Host: sgOpen, Prefix: "docs", Target: "docs.kqzvbmt.apps.example.com", Account: sgAcct, App: "open"}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	bad := gate.CookieName + `=a"b`
	for _, cookies := range [][]string{{bad}, {bad, passCookie("p")}} {
		if rec := s.get(sgOpen, "/docs/x", cookies...); rec.Code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", cookies, rec.Code)
		}
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q", saw)
	}
	if rec := s.get(sgOpen, "/docs/x", "a=1", gate.CookieName+"=g", passCookie("p")); rec.Code != http.StatusOK {
		t.Fatalf("readable cookies: %d", rec.Code)
	}
	if saw := s.appSaw(); len(saw) != 1 || saw[0] != "a=1" {
		t.Fatalf("the path target saw %q, want a=1 alone", saw)
	}
}

// TestSigninCachesUntouchedBeforeAdmission: with a response cache armed, a
// sign-in target's app answer (public, max-age=600 from the app) is never
// stored or served from it: a request with no pass after an admitted one
// gets the Sign-in page, and the admitted answer leaves private, no-store.
func TestSigninCachesUntouchedBeforeAdmission(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	s.e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	pass := passCookie(mintPass(t, s.root, time.Now(), nil))
	for i := 0; i < 2; i++ {
		rec := s.get(sgHost, "/page", pass)
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "private, no-store" || rec.Header().Get("Carlos-Cache") == "hit" {
			t.Fatalf("admitted %d: %d %q %q", i, rec.Code, rec.Header().Get("Cache-Control"), rec.Header().Get("Carlos-Cache"))
		}
	}
	wantSigninPage(t, "no pass after admitted ones", s.get(sgHost, "/page"), http.StatusUnauthorized, true)
	s.e.cache.mu.Lock()
	n := len(s.e.cache.entries)
	s.e.cache.mu.Unlock()
	if n != 0 {
		t.Fatalf("the response cache holds %d entries", n)
	}
	if saw := s.appSaw(); len(saw) != 2 {
		t.Fatalf("the app saw %d requests, want both admitted ones", len(saw))
	}
	// An ungated neighbour on the same box still caches: the cache is armed.
	for i := 0; i < 2; i++ {
		s.get(sgOpen, "/c")
	}
	if saw := s.appSaw(); len(saw) != 1 {
		t.Fatalf("precondition: the ungated app saw %d requests, want 1 (the second from the cache)", len(saw))
	}
}

// TestSigninCacheAcrossGateChange: the response cache neither answers nor
// keeps a gated route's responses (spec §9), so nothing cached under one
// gate is replayed under the next. The route's identity (host, account, app)
// survives every switch, so only the lookup's own exclusion stops it. Every
// request below is one the app must see, with a live entry there to hit:
// open to password, password to sign-in, and back to open.
func TestSigninCacheAcrossGateChange(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	s.e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	setGate := func(hash, col string) {
		t.Helper()
		if err := s.reg.SetGate(sgHost, hash, col); err != nil {
			t.Fatal(err)
		}
		if err := s.e.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	reachesApp := func(what, path string, cookies ...string) {
		t.Helper()
		for i := range 2 {
			rec := s.get(sgHost, path, cookies...)
			if rec.Code != http.StatusOK || rec.Body.String() != "app:"+sgHost+path {
				t.Errorf("%s, request %d: %d %q, want the app's own answer", what, i+1, rec.Code, rec.Body.String())
			}
			if n := len(s.appSaw()); n != 1 {
				t.Errorf("%s, request %d: the app saw %d requests, want this one", what, i+1, n)
			}
		}
	}
	plant := func(path, body string) {
		t.Helper()
		putServed(t, s.e, CacheKey{Host: sgHost, Method: http.MethodGet, Path: path}, &CachedResponse{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/plain"}}, Body: []byte(body),
			StoredAt: time.Now(), TTL: 10 * time.Minute,
		})
	}

	// Open: cached as ever. The second answer comes from the cache.
	setGate("", "")
	for range 2 {
		s.get(sgHost, "/a")
	}
	if n := len(s.appSaw()); n != 1 {
		t.Fatalf("precondition: an open route reached the app %d times for two requests, want 1", n)
	}

	setGate(s.hash, "")
	password := gate.CookieName + "=" + gate.Mint(sgHost, s.hash, time.Now().Add(time.Hour))
	reachesApp("open to password, a live entry", "/a", password)
	reachesApp("password, nothing cached", "/b", password)

	// An entry an older binary cached under the password gate.
	plant("/c", "cached under the password gate")
	setGate(s.hash, sgCol)
	pass := passCookie(mintPass(t, s.root, time.Now(), nil))
	reachesApp("password to sign-in, a live entry", "/c", pass)
	reachesApp("password to sign-in, served under the password", "/b", pass)

	// Nothing a gated request brought back is there for an open visitor.
	setGate("", "")
	if s.get(sgHost, "/b"); len(s.appSaw()) != 1 {
		t.Error("a response to a gated request was cached and replayed once the gate was off")
	}
}

// TestSigninLegQueriesNotRecorded: the key and callback queries reach no log
// line, request record or analytics event.
func TestSigninLegQueriesNotRecorded(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	if err := s.reg.Upsert(registry.Route{Host: "*.wild.example.com", Kind: "instance", Addr: s.appAddr, Status: "ready", Account: sgAcct, App: "wild"}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	logs := captureLog(t)
	recs := &signinRecorder{}
	s.e.EnableRequestRecords(recs)
	meter := &signinAnalytics{}
	s.e.EnableAnalytics(meter)
	s.e.SetAnalyticsOn(map[string]bool{sgAcct + "/wild": true, sgAcct + "/" + sgApp: true})
	attempt, _ := signin.NewAttemptID()
	key := s.get(sgHost, signin.LegPrefix+"/key?attempt="+attempt)
	state := mustQuery(t, key.Header().Get("Location"), "state")
	tx := respCookie(key, gate.SigninTxCookieName)
	const sealedMark = "SEALEDsecretSEALED"
	s.get(sgHost, signin.LegPrefix+"/callback?s="+sealedMark+"&state="+state, tx.Name+"="+tx.Value)
	// The same legs where they are refused after the observer: a host
	// served only through a catch-all reaches admitGate's 404.
	s.get("x.wild.example.com", signin.LegPrefix+"/callback?s="+sealedMark+"&state="+state)
	s.get("x.wild.example.com", signin.LegPrefix+"/key?attempt="+attempt)
	for _, secret := range []string{attempt, sealedMark, state} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("the log holds %q:\n%s", secret, logs.String())
		}
		for _, r := range recs.all() {
			if strings.Contains(r.RawQuery, secret) || strings.Contains(r.Path, secret) {
				t.Fatalf("a request record holds %q: %+v", secret, r)
			}
		}
		for _, o := range meter.all() {
			if strings.Contains(o.Path, secret) {
				t.Fatalf("an analytics event holds %q: %+v", secret, o)
			}
		}
	}
	if len(recs.all()) != 2 || len(meter.all()) != 2 {
		t.Fatalf("precondition: the two refused legs were filed %d times and observed %d times, want 2 and 2", len(recs.all()), len(meter.all()))
	}
}

func mustQuery(t *testing.T, loc, name string) string {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil || u.Query().Get(name) == "" {
		t.Fatalf("Location %q has no %s", loc, name)
	}
	return u.Query().Get(name)
}

// TestSigninPinnedRequestNoLink: a linked request (ServeLinked) for a
// sign-in target is never Direct: no link, no admission even with a valid
// pass, the legs a plain 404, and the app is never handed it.
func TestSigninPinnedRequestNoLink(t *testing.T) {
	e, act, want, root := signinPinnedScene(t)
	pass := passCookie(mintPass(t, root, time.Now(), nil))
	for _, target := range []string{"/", "/x?y=1"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://"+want.PublicHost+target, nil)
		req.Header.Set("Cookie", pass)
		e.ServeLinked(rec, req, want)
		wantSigninPage(t, "pinned "+target, rec, http.StatusUnauthorized, false)
	}
	for _, leg := range []string{"/start?next=/", "/callback?s=x&state=y"} {
		rec := httptest.NewRecorder()
		e.ServeLinked(rec, httptest.NewRequest(http.MethodGet, "http://"+want.PublicHost+signin.LegPrefix+leg, nil), want)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("pinned leg %s: %d %q", leg, rec.Code, rec.Body.String())
		}
	}
	if n := act.served.Load(); n != 0 {
		t.Fatalf("the activator was handed %d requests", n)
	}
}

// signinPinnedScene is TestLinkPinActivatorBackend's pinned app, sgHost,
// carrying a sign-in gate, with a lists fake and a release key.
func signinPinnedScene(t *testing.T) (*Edge, *genActivator, LinkedTarget, ed25519.PrivateKey) {
	t.Helper()
	dir := genSockDir(t)
	app := startGenApp(t, dir+"/a.sock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "gen") }))
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: sgHost, Kind: "instance", Hibernate: true, Socket: dir + "/canon.sock",
		Status: "ready", Version: "v0", Account: sgAcct, App: sgApp}); err != nil {
		t.Fatal(err)
	}
	h, _ := gate.Hash("unknowable password")
	if err := reg.SetGate(sgHost, h, sgCol); err != nil {
		t.Fatal(err)
	}
	act := &genActivator{fakeGens: newFakeGens(true)}
	act.switchTo(sgHost, GenInfo{Socket: app.sock, N: 1, Build: laBuild})
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	if up := e.current()[sgHost]; !up.localBackend {
		t.Fatal("precondition: the pinned app must have a local backend")
	}
	pub, root, _ := ed25519.GenerateKey(nil)
	e.staticStore, e.staticPub = meshTestStore(t), pub
	e.useSigninLists(&fakeSigninLists{revoked: map[string]bool{}})
	return e, act, LinkedTarget{Host: sgHost, Account: sgAcct, App: sgApp, PublicHost: "notes.pub.example.com"}, root
}

// signinRecorder is a RequestRecorder keeping every Response.
type signinRecorder struct {
	mu   sync.Mutex
	resp []reqrec.Response
}

func (r *signinRecorder) Response(x reqrec.Response) {
	r.mu.Lock()
	r.resp = append(r.resp, x)
	r.mu.Unlock()
}
func (r *signinRecorder) Match(reqrec.Match) {}
func (r *signinRecorder) Trip(reqrec.Trip)   {}
func (r *signinRecorder) all() []reqrec.Response {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]reqrec.Response(nil), r.resp...)
}

// signinAnalytics is an AnalyticsMeter keeping every Obs.
type signinAnalytics struct {
	mu  sync.Mutex
	obs []analytics.Obs
}

func (m *signinAnalytics) Observe(o analytics.Obs) {
	m.mu.Lock()
	m.obs = append(m.obs, o)
	m.mu.Unlock()
}
func (m *signinAnalytics) all() []analytics.Obs {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]analytics.Obs(nil), m.obs...)
}
