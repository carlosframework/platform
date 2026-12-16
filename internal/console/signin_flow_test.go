package console

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/signin"
	"github.com/carlosframework/platform/internal/svcrole"
)

// The console half of signing in (#852; spec §3.3, §3.5, §7; plan Task 14):
// begin, authorize and the deploy watch's pass door, through their real
// handlers on a TLS console over s3fake, and once end to end through the real
// edge legs.

// signinFlowFx is a signinSetFx whose gate is on and finished (issuable),
// with a browser signed in as the member alice.
type signinFlowFx struct {
	*signinSetFx
	alice *http.Client
}

func newSigninFlowFx(t *testing.T) *signinFlowFx {
	t.Helper()
	fx := &signinFlowFx{signinSetFx: newSigninSetFx(t)}
	fx.on(t)
	fx.alice, _ = fx.browser(t, fx.member)
	return fx
}

func (fx *signinFlowFx) beginURL(h, next string) string {
	return fx.ts.URL + "/signin/begin?" + url.Values{"h": {h}, "next": {next}}.Encode()
}

// begin runs begin as c for h and returns the attempt id of the key-leg
// redirect, which it checks is the whole of that URL.
func (fx *signinFlowFx) begin(t *testing.T, c *http.Client, h, next string) string {
	t.Helper()
	code, loc, body := get(t, c, fx.beginURL(h, next))
	if code != http.StatusSeeOther {
		t.Fatalf("begin %s = %d %q\n%s", h, code, loc, body)
	}
	u, err := url.Parse(loc)
	if err != nil || u.Scheme != "https" || u.Host != h || u.Path != "/.carlos/signin/key" || len(u.Query()) != 1 || u.User != nil || u.Fragment != "" {
		t.Fatalf("begin redirected to %q, want https://%s/.carlos/signin/key?attempt=<A>", loc, h)
	}
	a := u.Query().Get("attempt")
	if !signin.ValidAttemptID(a) {
		t.Fatalf("begin's attempt %q", a)
	}
	return a
}

// attemptToken is the attempt cookie c holds for the console.
func (fx *signinFlowFx) attemptToken(t *testing.T, c *http.Client) string {
	t.Helper()
	u, _ := url.Parse(fx.ts.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == signinAttemptCookie {
			return ck.Value
		}
	}
	return ""
}

// signinLeg is what the edge's key leg makes for one attempt (spec §3.4).
type signinLeg struct {
	attempt, host, pk, state, v string
	sk                          *ecdh.PrivateKey
}

// makeLeg does the key leg's work under meshKey, as the edge does it.
func makeLeg(t *testing.T, meshKey []byte, attempt, host string) signinLeg {
	t.Helper()
	sk, pk, err := signin.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	state, err := signin.NewState()
	if err != nil {
		t.Fatal(err)
	}
	v, err := signin.MakeVoucher(meshKey, attempt, host, pk, state)
	if err != nil {
		t.Fatal(err)
	}
	return signinLeg{attempt: attempt, host: host, pk: pk, state: state, v: v, sk: sk}
}

// meshKey is the deployment's current mesh key.
func (fx *signinFlowFx) meshKey(t *testing.T) []byte {
	t.Helper()
	cur, _, err := edgeproof.LoadKeys(context.Background(), fx.rel)
	if err != nil || len(cur) == 0 {
		t.Fatalf("mesh key: %v", err)
	}
	return cur
}

func (fx *signinFlowFx) keyLeg(t *testing.T, attempt, host string) signinLeg {
	t.Helper()
	return makeLeg(t, fx.meshKey(t), attempt, host)
}

func (fx *signinFlowFx) authorizeURL(l signinLeg) string {
	return fx.ts.URL + "/signin/authorize?" + url.Values{"attempt": {l.attempt}, "h": {l.host}, "pk": {l.pk}, "state": {l.state}, "v": {l.v}}.Encode()
}

// start is begin then the key leg, as c, for h.
func (fx *signinFlowFx) start(t *testing.T, c *http.Client, h, next string) signinLeg {
	t.Helper()
	return fx.keyLeg(t, fx.begin(t, c, h, next), h)
}

// open checks an authorize redirect is the callback on l's host with s and
// state only, opens the box with l's key, and verifies the pass under the
// console's key.
func (fx *signinFlowFx) open(t *testing.T, l signinLeg, loc string) (signin.Pass, string, string) {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil || u.Scheme != "https" || u.Host != l.host || u.Path != "/.carlos/signin/callback" || u.User != nil || u.Fragment != "" {
		t.Fatalf("authorize redirected to %q, want https://%s/.carlos/signin/callback", loc, l.host)
	}
	q := u.Query()
	if len(q) != 2 || q.Get("state") != l.state || q.Get("s") == "" {
		t.Fatalf("callback query %v, want s and state=%s only", q, l.state)
	}
	raw, next, err := signin.Open(l.sk, q.Get("s"), l.attempt, l.state, l.host)
	if err != nil {
		t.Fatalf("the sealed box does not open with the key leg's key: %v", err)
	}
	p, err := signin.OpenPass(fx.pub, raw)
	if err != nil {
		t.Fatalf("the pass does not verify: %v", err)
	}
	return p, raw, next
}

// signedIn runs a whole console half for c and returns the pass.
func (fx *signinFlowFx) signedIn(t *testing.T, c *http.Client, next string) (signin.Pass, string) {
	t.Helper()
	l := fx.start(t, c, fx.host, next)
	code, loc, body := get(t, c, fx.authorizeURL(l))
	if code != http.StatusSeeOther {
		t.Fatalf("authorize = %d %q\n%s", code, loc, body)
	}
	p, _, got := fx.open(t, l, loc)
	return p, got
}

// neutral is the one refusal page body for who, read from a refusal no gate
// can explain: an account that does not exist.
func (fx *signinFlowFx) neutral(t *testing.T, c *http.Client) string {
	t.Helper()
	h := "shop." + domains.Sqid(999) + "." + fx.appsDomain
	code, _, body := get(t, c, fx.authorizeURL(fx.start(t, c, h, "/")))
	if code != http.StatusForbidden {
		t.Fatalf("authorize for an account that does not exist = %d\n%s", code, body)
	}
	return body
}

func wantNeutral(t *testing.T, what string, code int, body, neutral, address string) {
	t.Helper()
	if code != http.StatusForbidden || body != neutral {
		t.Fatalf("%s = %d, want the neutral 403 byte for byte:\n%s\n--- want ---\n%s", what, code, body, neutral)
	}
	if !strings.Contains(body, "You’re signed in as "+address+", which can’t open this site.") {
		t.Fatalf("%s: the neutral page does not say the reviewed sentence:\n%s", what, body)
	}
}

func wantExpired(t *testing.T, what string, code int, body string) {
	t.Helper()
	if code != http.StatusBadRequest || !strings.Contains(body, "This sign-in link has expired. Go back to the site and sign in again.") {
		t.Fatalf("%s = %d, want the expired 400:\n%s", what, code, body)
	}
}

func (fx *signinFlowFx) spent(t *testing.T) int {
	t.Helper()
	return signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_attempts_used`)
}

// useSigninFlowStage installs the doors' stage hook for the test.
func useSigninFlowStage(t *testing.T, f func(stage string)) {
	t.Helper()
	signinFlowStage = f
	t.Cleanup(func() { signinFlowStage = nil })
}

// setCutover puts srv's lifetimes gate in state st until the test ends.
func setCutover(t *testing.T, srv *Server, st cutoverState) {
	t.Helper()
	g := srv.cutover
	g.mu.Lock()
	old := g.state
	g.state = st
	g.mu.Unlock()
	t.Cleanup(func() {
		g.mu.Lock()
		g.state = old
		g.mu.Unlock()
	})
}

// ---- begin -----------------------------------------------------------------------

// TestSigninBeginWritesNothing (spec §3.3): begin writes nothing, to SQL or
// the bucket, whether it starts an attempt, refuses a bad h or sends a person
// to sign in; and it reads no tenant data, so an account that does not exist
// gets the same redirect as one that does.
func TestSigninBeginWritesNothing(t *testing.T) {
	fx := newSigninFlowFx(t)
	before := worldSnapshot(t, fx.consoleFixture)
	fx.begin(t, fx.alice, fx.host, "/x")
	fx.begin(t, fx.alice, "shop."+domains.Sqid(999)+"."+fx.appsDomain, "/x")
	fx.begin(t, fx.alice, "other."+fx.acct+"."+fx.appsDomain, "/x")
	if code, _, _ := get(t, fx.alice, fx.beginURL("shop.bah.example.org", "/")); code != http.StatusBadRequest {
		t.Fatalf("a bad h = %d", code)
	}
	if code, _, _ := get(t, newBrowser(t), fx.beginURL(fx.host, "/")); code != http.StatusSeeOther {
		t.Fatalf("no session = %d", code)
	}
	after := worldSnapshot(t, fx.consoleFixture)
	for k, v := range before {
		if after[k] != v {
			t.Errorf("begin changed %s:\n%s\n--- was ---\n%s", k, after[k], v)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("begin wrote %s", k)
		}
	}
	if n := fx.spent(t); n != 0 {
		t.Fatalf("begin spent %d attempts", n)
	}
}

// TestSigninBeginNextNormalised (spec §3.3 steps 1 to 6): the attempt token
// carries h, Next(next), a fresh A and ten minutes; the cookie is the
// console's __Host- cookie; a bad h is the 400 with no link and no cookie;
// with no session the person signs in first and comes back to this exact
// begin.
func TestSigninBeginNextNormalised(t *testing.T) {
	fx := newSigninFlowFx(t)
	_, key := signinKeys(t, fx.st)
	long := "/" + strings.Repeat("a", 2100)
	for _, c := range []struct{ next, want string }{
		{"/orders?x=1", "/orders?x=1"},
		{"/.carlos/signin/callback?s=x", "/"},
		{"/%2Ecarlos/gate", "/"},
		{"//evil.example/x", "/"},
		{"https://evil.example/x", "/"},
		{"/\\evil.example", "/"},
		{"", "/"},
		{long + "?q=1", "/"},
		{"/p?" + strings.Repeat("q", 2100), "/p"},
	} {
		a := fx.begin(t, fx.alice, fx.host, c.next)
		tok := fx.attemptToken(t, fx.alice)
		got, err := signin.OpenAttempt(key, tok, lifetimesNow())
		if err != nil {
			t.Fatalf("next %q: the attempt cookie does not open: %v", c.next, err)
		}
		if got.A != a || got.Host != fx.host || got.Next != c.want || got.Next != signin.Next(c.next) {
			t.Fatalf("next %q: token %+v, want A %s, h %s, next %q", c.next, got, a, fx.host, c.want)
		}
		if exp := lifetimesNow().Add(signin.AttemptLifetime).Unix(); got.Exp != exp {
			t.Fatalf("token exp %d, want %d", got.Exp, exp)
		}
	}
	// The cookie's attributes, as sent.
	req, _ := http.NewRequest(http.MethodGet, fx.beginURL(fx.host, "/"), nil)
	res, err := fx.alice.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	var set *http.Cookie
	for _, ck := range res.Cookies() {
		if ck.Name == signinAttemptCookie {
			set = ck
		}
	}
	if set == nil || set.Path != "/" || set.Domain != "" || set.MaxAge != 600 || !set.Secure || !set.HttpOnly || set.SameSite != http.SameSiteLaxMode {
		t.Fatalf("attempt cookie %+v, want __Host-, Path=/, no Domain, Max-Age=600, Secure, HttpOnly, SameSite=Lax", set)
	}
	if strings.Contains(res.Header.Get("Location"), "next") {
		t.Fatalf("the key leg URL carries next: %s", res.Header.Get("Location"))
	}

	// A bad h: 400, the reviewed sentence, no link to it, no cookie.
	for _, h := range []string{
		"", "SHOP.bah.oncarlos.com", "shop.bah.oncarlos.com.", "shop.bah.oncarlos.com:443", "u@shop.bah.oncarlos.com",
		"a.shop.bah.oncarlos.com", "shop.bah.example.org", "shop.ops.oncarlos.com", "Shop.bah.oncarlos.com", "bah.oncarlos.com",
		"shop..bah.oncarlos.com", "-x.bah.oncarlos.com",
	} {
		before := fx.attemptToken(t, fx.alice)
		code, loc, body := get(t, fx.alice, fx.beginURL(h, "/"))
		if code != http.StatusBadRequest || loc != "" || !strings.Contains(body, "This sign-in link isn’t valid. Go back to the site and sign in again.") {
			t.Fatalf("h %q = %d %q\n%s", h, code, loc, body)
		}
		if h != "" && strings.Contains(body, `href="https://`+h) {
			t.Fatalf("h %q: the 400 links to it", h)
		}
		if fx.attemptToken(t, fx.alice) != before {
			t.Fatalf("h %q: a refused begin set the attempt cookie", h)
		}
	}

	// No session: sign in, then back to this begin, path and query.
	anon := newBrowser(t)
	target := fx.beginURL(fx.host, "/orders?x=1")
	code, loc, _ := get(t, anon, target)
	u, _ := url.Parse(target)
	if code != http.StatusSeeOther || loc != "/?next="+url.QueryEscape(u.RequestURI()) {
		t.Fatalf("no session = %d %q, want 303 to the console's sign-in with next = %s", code, loc, u.RequestURI())
	}
	if fx.attemptToken(t, anon) != "" {
		t.Fatal("begin set an attempt cookie with no session")
	}
}

// TestSigninLegHeadersConsole (spec §3): every answer of begin and authorize,
// redirect, refusal and failure alike, is no-store and no-referrer.
func TestSigninLegHeadersConsole(t *testing.T) {
	fx := newSigninFlowFx(t)
	l := fx.start(t, fx.alice, fx.host, "/")
	bad := l
	bad.v = makeLeg(t, fx.meshKey(t), l.attempt, l.host).v
	stranger := fx.start(t, fx.alice, "shop."+domains.Sqid(999)+"."+fx.appsDomain, "/")
	cases := []struct {
		what string
		c    *http.Client
		u    string
		code int
	}{
		{"authorize, neutral", fx.alice, fx.authorizeURL(stranger), http.StatusForbidden},
		{"begin", fx.alice, fx.beginURL(fx.host, "/"), http.StatusSeeOther},
		{"begin, bad h", fx.alice, fx.beginURL("x.example.org", "/"), http.StatusBadRequest},
		{"begin, no session", newBrowser(t), fx.beginURL(fx.host, "/"), http.StatusSeeOther},
		{"authorize, no session", newBrowser(t), fx.authorizeURL(l), http.StatusSeeOther},
		{"authorize, bad voucher", fx.alice, fx.authorizeURL(bad), http.StatusBadRequest},
	}
	for _, c := range cases {
		res, err := c.c.Get(c.u)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != c.code {
			t.Fatalf("%s = %d, want %d", c.what, res.StatusCode, c.code)
		}
		if cc, rp := res.Header.Get("Cache-Control"), res.Header.Get("Referrer-Policy"); cc != "no-store" || rp != "no-referrer" {
			t.Errorf("%s: Cache-Control %q, Referrer-Policy %q", c.what, cc, rp)
		}
	}
	// Authorize's success (the begin above was overwritten: start again).
	l = fx.start(t, fx.alice, fx.host, "/")
	res, err := fx.alice.Get(fx.authorizeURL(l))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("authorize's success = %d, %v", res.StatusCode, res.Header)
	}
	// Starting.
	l = fx.start(t, fx.alice, fx.host, "/")
	setCutover(t, fx.srv, cutoverUnknown)
	res, err = fx.alice.Get(fx.authorizeURL(l))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("authorize while starting = %d, %v", res.StatusCode, res.Header)
	}
}

// ---- authorize -------------------------------------------------------------------

// TestSigninAuthorizeCookieIsolation (spec §3.5 "Why a substituted pk fails"):
// a crafted authorize link, voucher and all, opened in a browser that did not
// make its attempt fails at step 2, in a browser with no attempt cookie and in
// one whose own attempt is another; the attempt lives only in the console's
// __Host- cookie, never in a URL the edge sees.
func TestSigninAuthorizeCookieIsolation(t *testing.T) {
	fx := newSigninFlowFx(t)
	attacker, _ := fx.browser(t, fx.owner)
	l := fx.start(t, attacker, fx.host, "/")
	link := fx.authorizeURL(l)

	// alice has no attempt at all.
	code, _, body := get(t, fx.alice, link)
	wantExpired(t, "a crafted link, no attempt cookie", code, body)
	// alice has an attempt of her own, for the same host.
	mine := fx.start(t, fx.alice, fx.host, "/")
	code, _, body = get(t, fx.alice, link)
	wantExpired(t, "a crafted link, another attempt cookie", code, body)
	if n := fx.spent(t); n != 0 {
		t.Fatalf("refused links spent %d attempts", n)
	}
	// Each browser's own link works in that browser.
	for _, c := range []struct {
		b *http.Client
		l signinLeg
	}{{fx.alice, mine}, {attacker, l}} {
		code, loc, body := get(t, c.b, fx.authorizeURL(c.l))
		if code != http.StatusSeeOther {
			t.Fatalf("own link = %d\n%s", code, body)
		}
		fx.open(t, c.l, loc)
	}
	// The attempt cookie is the console's own: never sent to the app's host.
	u, _ := url.Parse("https://" + fx.host + "/")
	for _, ck := range fx.alice.Jar.Cookies(u) {
		if ck.Name == signinAttemptCookie {
			t.Fatal("the attempt cookie is sent to the app's host")
		}
	}
}

// TestSigninAuthorizeMismatchedAttempts (spec §3.5 steps 2 and 3): T's A and h
// must be the query's, and the voucher must bind the query's A, h, pk and
// state. Every mismatch is the expired 400 and spends nothing.
func TestSigninAuthorizeMismatchedAttempts(t *testing.T) {
	fx := newSigninFlowFx(t)
	other := "blog." + fx.acct + "." + fx.appsDomain
	l := fx.start(t, fx.alice, fx.host, "/")
	other2, _ := signin.NewAttemptID()
	mesh := fx.meshKey(t)
	mut := func(f func(*signinLeg)) signinLeg { c := l; f(&c); return c }
	for _, c := range []struct {
		what string
		l    signinLeg
	}{
		// Another A, with a voucher made for it: T names A, not this one.
		{"another attempt", makeLeg(t, mesh, other2, fx.host)},
		// Another h, with a voucher made for it: T names h.
		{"another host", makeLeg(t, mesh, l.attempt, other)},
		// The voucher of another pk: a substituted key.
		{"substituted pk", mut(func(c *signinLeg) {
			sub := makeLeg(t, mesh, l.attempt, fx.host)
			c.pk = sub.pk
		})},
		{"substituted state", mut(func(c *signinLeg) { c.state = strings.Repeat("0", 32) })},
		{"voucher under another key", mut(func(c *signinLeg) {
			k := make([]byte, 32)
			if _, err := rand.Read(k); err != nil {
				t.Fatal(err)
			}
			x := makeLeg(t, k, l.attempt, fx.host)
			c.pk, c.state, c.v = x.pk, x.state, x.v
		})},
		{"no voucher", mut(func(c *signinLeg) { c.v = "" })},
		{"voucher truncated", mut(func(c *signinLeg) { c.v = c.v[:len(c.v)-1] })},
		{"pk not a point", mut(func(c *signinLeg) { c.pk = strings.Repeat("A", 87) })},
		{"state not hex", mut(func(c *signinLeg) { c.state = strings.Repeat("g", 32) })},
	} {
		code, _, body := get(t, fx.alice, fx.authorizeURL(c.l))
		wantExpired(t, c.what, code, body)
	}
	if n := fx.spent(t); n != 0 {
		t.Fatalf("refused links spent %d attempts", n)
	}
	// The real one still works.
	code, loc, body := get(t, fx.alice, fx.authorizeURL(l))
	if code != http.StatusSeeOther {
		t.Fatalf("the real link = %d\n%s", code, body)
	}
	fx.open(t, l, loc)
}

// TestSigninAuthorizeReplayAfterConsumption (spec §3.5 step 8): an attempt
// mints once. The same link, cookie and voucher again is the expired 400.
func TestSigninAuthorizeReplayAfterConsumption(t *testing.T) {
	fx := newSigninFlowFx(t)
	l := fx.start(t, fx.alice, fx.host, "/")
	code, loc, _ := get(t, fx.alice, fx.authorizeURL(l))
	if code != http.StatusSeeOther {
		t.Fatalf("first = %d", code)
	}
	fx.open(t, l, loc)
	if n := fx.spent(t); n != 1 {
		t.Fatalf("%d attempts spent, want 1", n)
	}
	for range 2 {
		code, _, body := get(t, fx.alice, fx.authorizeURL(l))
		wantExpired(t, "a replay", code, body)
	}
	// A fresh voucher for the same attempt changes nothing.
	again := fx.keyLeg(t, l.attempt, fx.host)
	code, _, body := get(t, fx.alice, fx.authorizeURL(again))
	wantExpired(t, "a replay with a fresh key leg", code, body)
	var exp int64
	if err := fx.st.db.QueryRow(`SELECT expires FROM signin_attempts_used WHERE attempt = ?`, l.attempt).Scan(&exp); err != nil {
		t.Fatal(err)
	}
	_, key := signinKeys(t, fx.st)
	tok, err := signin.OpenAttempt(key, fx.attemptToken(t, fx.alice), lifetimesNow())
	if err != nil || exp != tok.Exp {
		t.Fatalf("the spent row expires %d, want T.exp (%v %v)", exp, tok.Exp, err)
	}
	// The sweep removes it only once T has expired too.
	fx.advance(t, signin.AttemptLifetime+time.Second)
	if _, err := fx.st.sweepSigninAttempts(context.Background(), lifetimesNow()); err != nil {
		t.Fatal(err)
	}
	code, _, body = get(t, fx.alice, fx.authorizeURL(again))
	wantExpired(t, "after the sweep", code, body)
}

// TestSigninAuthorizeSingleUseAfterChecks (spec §3.5 step 8): every refusal
// before the mint leaves the attempt unspent, so one attempt refused for a
// stranger, for a pending gate and while the console starts still mints once
// the person may have it.
func TestSigninAuthorizeSingleUseAfterChecks(t *testing.T) {
	fx := newSigninFlowFx(t)
	l := fx.start(t, fx.alice, fx.host, "/")
	neutral := ""
	steps := []struct {
		what        string
		break_, fix func()
	}{
		{"not a member", func() {
			if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
				t.Fatal(err)
			}
		}, func() {
			if err := fx.st.AddMember(fx.acctID, fx.member, RoleMember, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"pending", func() {
			fx.sql(t, `UPDATE signin_gates SET done_gen = done_gen - 1 WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		}, func() {
			fx.sql(t, `UPDATE signin_gates SET done_gen = gen WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		}},
		{"a cause", func() {
			fx.sql(t, `UPDATE signin_gates SET cause = 'x' WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		}, func() {
			fx.sql(t, `UPDATE signin_gates SET cause = '' WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		}},
		{"another host stored", func() {
			fx.sql(t, `UPDATE signin_gates SET host = 'shop.bah.example.org' WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		}, func() {
			fx.sql(t, `UPDATE signin_gates SET host = ? WHERE account_id = ? AND app = ?`, fx.host, fx.acctID, fx.app)
		}},
	}
	for _, s := range steps {
		s.break_()
		code, _, body := get(t, fx.alice, fx.authorizeURL(l))
		if neutral == "" {
			neutral = body
		}
		wantNeutral(t, s.what, code, body, neutral, fx.member)
		if n := fx.spent(t); n != 0 {
			t.Fatalf("%s: the refusal spent the attempt", s.what)
		}
		s.fix()
	}
	setCutover(t, fx.srv, cutoverDraining)
	if code, _, _ := get(t, fx.alice, fx.authorizeURL(l)); code != http.StatusServiceUnavailable {
		t.Fatalf("starting = %d", code)
	}
	setCutover(t, fx.srv, cutoverOn)
	if n := fx.spent(t); n != 0 {
		t.Fatal("starting spent the attempt")
	}
	code, loc, body := get(t, fx.alice, fx.authorizeURL(l))
	if code != http.StatusSeeOther {
		t.Fatalf("after every refusal = %d\n%s", code, body)
	}
	fx.open(t, l, loc)
	if n := fx.spent(t); n != 1 {
		t.Fatalf("%d spent, want 1", n)
	}
}

// TestSigninAuthorizeVoucherUnderNextKey (spec §3.4, §3.5 step 3): a voucher
// under the rotation's next mesh key verifies; one under a key the deployment
// does not hold does not.
func TestSigninAuthorizeVoucherUnderNextKey(t *testing.T) {
	fx := newSigninFlowFx(t)
	next := make([]byte, 32)
	if _, err := rand.Read(next); err != nil {
		t.Fatal(err)
	}
	fx.put(t, edgeproof.NextMeshKeyObject, hex.EncodeToString(next))
	stray := make([]byte, 32)
	if _, err := rand.Read(stray); err != nil {
		t.Fatal(err)
	}
	a := fx.begin(t, fx.alice, fx.host, "/")
	code, _, body := get(t, fx.alice, fx.authorizeURL(makeLeg(t, stray, a, fx.host)))
	wantExpired(t, "a stray key's voucher", code, body)
	l := makeLeg(t, next, a, fx.host)
	code, loc, body := get(t, fx.alice, fx.authorizeURL(l))
	if code != http.StatusSeeOther {
		t.Fatalf("the next key's voucher = %d\n%s", code, body)
	}
	fx.open(t, l, loc)
}

// TestSigninAuthorizeTwoAttemptCookies (spec §3.5 step 2, §3.3): any cookie of
// the name that verifies is the one; a second begin in the same browser
// replaces the first, whose authorize then fails with the expired page.
func TestSigninAuthorizeTwoAttemptCookies(t *testing.T) {
	fx := newSigninFlowFx(t)
	first := fx.start(t, fx.alice, fx.host, "/one")
	firstTok := fx.attemptToken(t, fx.alice)
	second := fx.start(t, fx.alice, fx.host, "/two")
	code, _, body := get(t, fx.alice, fx.authorizeURL(first))
	wantExpired(t, "the earlier tab", code, body)

	// Two cookies of the name, a planted junk one first: the valid one wins,
	// whichever order.
	sess := sessionToken(t, fx.consoleFixture, fx.alice)
	secondTok := fx.attemptToken(t, fx.alice)
	for _, orderOf := range []func() []string{
		func() []string { return []string{"junk", firstTok, secondTok} },
		func() []string { return []string{secondTok, "junk.x"} },
	} {
		order := orderOf()
		req, _ := http.NewRequest(http.MethodGet, fx.authorizeURL(second), nil)
		var parts []string
		parts = append(parts, sessionCookie+"="+sess)
		for _, v := range order {
			parts = append(parts, signinAttemptCookie+"="+v)
		}
		req.Header.Set("Cookie", strings.Join(parts, "; "))
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusSeeOther {
			t.Fatalf("cookies %v = %d\n%s", order, res.StatusCode, b)
		}
		_, _, next := fx.open(t, second, res.Header.Get("Location"))
		if next != "/two" {
			t.Fatalf("next %q, want the second attempt's", next)
		}
		// Spent: start again for the next order.
		second = fx.start(t, fx.alice, fx.host, "/two")
		secondTok = fx.attemptToken(t, fx.alice)
	}
}

// TestSigninAuthorizeEachStepNeutralRefusal (spec §3.5 steps 4 to 7): every
// refusal after the attempt and voucher, for a stranger and a member alike,
// is the one 403 page, byte for byte; none spends the attempt, and the log
// carries the cause.
func TestSigninAuthorizeEachStepNeutralRefusal(t *testing.T) {
	fx := newSigninFlowFx(t)
	ctx := context.Background()
	neutral := fx.neutral(t, fx.alice)
	// A second account alice is not a member of, with an issuable gate on
	// its own app at its own host.
	other := int64(8)
	otherSqid := domains.Sqid(other)
	if err := fx.st.CreateAccount(other, otherSqid, "Other", fx.owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(other, "shop", fx.owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	gid := fx.gateRow(t, fx.app)["gid"].(string)
	if _, err := fx.st.db.ExecContext(ctx, `INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, 'shop', ?, 'on', 1, ?, 1, ?, 0)`, other, "shop."+otherSqid+"."+fx.appsDomain, gid, fx.owner); err != nil {
		t.Fatal(err)
	}
	brk := func(set string) func() {
		return func() {
			fx.sql(t, `UPDATE signin_gates SET `+set+` WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		}
	}
	fix := func() {
		fx.sql(t, `UPDATE signin_gates SET state = 'on', done_gen = gen, cause = '', host = ? WHERE account_id = ? AND app = ?`, fx.host, fx.acctID, fx.app)
	}
	nothing := func() {}
	for _, c := range []struct {
		what        string
		h           string
		break_, fix func()
	}{
		{"label is no account", "shop.zzz." + fx.appsDomain, nothing, nothing},
		{"label is a deleted account's", "shop." + domains.Sqid(9) + "." + fx.appsDomain, func() {
			if err := fx.st.CreateAccount(9, domains.Sqid(9), "Gone", fx.owner, time.Now()); err != nil {
				t.Fatal(err)
			}
			fx.sql(t, `UPDATE accounts SET deleted_at = 1 WHERE id = 9`)
		}, nothing},
		{"not a member, gated app", "shop." + otherSqid + "." + fx.appsDomain, nothing, nothing},
		{"not a member, no app", "nosuch." + otherSqid + "." + fx.appsDomain, nothing, nothing},
		{"member, app with no gate", "blog." + fx.acct + "." + fx.appsDomain, nothing, nothing},
		{"member, app that does not exist", "nosuch." + fx.acct + "." + fx.appsDomain, nothing, nothing},
		{"gate turning on", fx.host, brk("done_gen = gen - 1"), fix},
		{"gate turning off", fx.host, brk("state = 'off', done_gen = gen - 1"), fix},
		{"gate off", fx.host, brk("state = 'off'"), fix},
		{"gate with a cause", fx.host, brk("cause = 'the console is running in a mode that cannot hold a sign-in gate'"), fix},
		{"another host stored", fx.host, brk("host = 'shop.bah.example.org'"), fix},
		{"lifetimes before", fx.host, func() { setCutover(t, fx.srv, cutoverBefore) }, func() { setCutover(t, fx.srv, cutoverOn) }},
		{"operator, not a member", "shop." + otherSqid + "." + fx.appsDomain, func() {
			fx.sql(t, `INSERT INTO memberships (account_id, address, role, added_at) VALUES (?, ?, 'owner', 0)`, OpsAccountID, fx.member)
		}, nothing},
	} {
		c.break_()
		l := fx.start(t, fx.alice, c.h, "/")
		logs := captureLog(t)
		code, _, body := get(t, fx.alice, fx.authorizeURL(l))
		wantNeutral(t, c.what, code, body, neutral, fx.member)
		if !strings.Contains(logs.String(), "sign-in") {
			t.Errorf("%s: no cause in the log: %q", c.what, logs.String())
		}
		if n := fx.spent(t); n != 0 {
			t.Fatalf("%s: spent the attempt", c.what)
		}
		c.fix()
	}
	// The owner of the other account gets in there; alice still gets in here.
	if _, got := fx.signedIn(t, fx.alice, "/"); got != "/" {
		t.Fatalf("next %q", got)
	}
}

// TestSigninAuthorizeRedirectFromComponents (spec §3.5 steps 10 to 13): the
// pass is for the stored record host, the row's gid and the member's subject,
// with iat on the console's clock and a 12-hour life; the redirect is built
// from verified parts only, so no other query parameter, the request's own
// host or a forwarded host ever reaches it; next comes from T, never from
// authorize's query.
func TestSigninAuthorizeRedirectFromComponents(t *testing.T) {
	fx := newSigninFlowFx(t)
	l := fx.start(t, fx.alice, fx.host, "/orders?x=1")
	u := fx.authorizeURL(l) + "&next=%2F%2Fevil.example&s=forged&host=evil.example"
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("X-Forwarded-Host", "evil.example")
	res, err := fx.alice.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("authorize = %d", res.StatusCode)
	}
	p, raw, next := fx.open(t, l, res.Header.Get("Location"))
	if next != "/orders?x=1" {
		t.Fatalf("sealed next %q, want T's", next)
	}
	row := fx.gateRow(t, fx.app)
	subKey, _ := signinKeys(t, fx.st)
	sub, _ := signin.Subject(subKey, fx.acct, fx.member)
	now := lifetimesNow().Unix()
	if p.Account != fx.acct || p.App != fx.app || p.Host != fx.host || p.GID != row["gid"].(string) || p.Sub != sub ||
		p.IAT != now || p.EXP != now+int64(signin.PassLifetime/time.Second) {
		t.Fatalf("pass %+v, want %s/%s at %s, gid %v, sub %s, iat %d", p, fx.acct, fx.app, fx.host, row["gid"], sub, now)
	}
	if _, err := signin.VerifyPass(fx.pub, raw, signin.Target{Account: fx.acct, App: fx.app, Host: fx.host, GID: row["gid"].(string)}, lifetimesNow()); err != nil {
		t.Fatalf("the edge's check refuses the pass: %v", err)
	}
}

// TestSigninAuthorizeStarting503 (spec §3.5 step 1): with a session, a
// console still starting answers 503, Retry-After 60 and the starting
// sentence, before any app is read and spending nothing; without one, the
// person signs in first.
func TestSigninAuthorizeStarting503(t *testing.T) {
	fx := newSigninFlowFx(t)
	l := fx.start(t, fx.alice, fx.host, "/")
	other := newBrowserFor(t, fx, fx.alice)
	stranger := fx.start(t, other, "shop."+domains.Sqid(999)+"."+fx.appsDomain, "/")
	for _, st := range []cutoverState{cutoverUnknown, cutoverDraining} {
		setCutover(t, fx.srv, st)
		for _, c := range []struct {
			b   *http.Client
			leg signinLeg
		}{{fx.alice, l}, {other, stranger}} {
			res, err := c.b.Get(fx.authorizeURL(c.leg))
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "60" || !strings.Contains(string(b), msgLifetimesStarting) {
				t.Fatalf("%s: %d %v\n%s", st, res.StatusCode, res.Header, b)
			}
		}
		anon := newBrowser(t)
		if code, loc, _ := get(t, anon, fx.authorizeURL(l)); code != http.StatusSeeOther || !strings.HasPrefix(loc, "/?next=") {
			t.Fatalf("%s, no session = %d %q, want the console's sign-in", st, code, loc)
		}
		// Begin is not held back: it writes nothing and reads no app.
		fx.begin(t, newBrowserFor(t, fx, fx.alice), fx.host, "/")
	}
	if n := fx.spent(t); n != 0 {
		t.Fatal("starting spent an attempt")
	}
	setCutover(t, fx.srv, cutoverOn)
	code, loc, _ := get(t, fx.alice, fx.authorizeURL(l))
	if code != http.StatusSeeOther {
		t.Fatalf("after the start = %d", code)
	}
	fx.open(t, l, loc)
}

// newBrowserFor is a second browser with c's console session (not its
// attempt cookie).
func newBrowserFor(t *testing.T, fx *signinFlowFx, c *http.Client) *http.Client {
	t.Helper()
	b := newBrowser(t)
	u, _ := url.Parse(fx.ts.URL)
	b.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: sessionToken(t, fx.consoleFixture, c), Path: "/", Secure: true}})
	return b
}

// TestSigninAuthorizeWrongModeOrStore (spec §3.5 step 6, §4.4): a finished
// row on a console in the cutover state before, or on a store without
// atomic conditional writes, issues nothing: the neutral refusal.
func TestSigninAuthorizeWrongModeOrStore(t *testing.T) {
	t.Run("before", func(t *testing.T) {
		fx := newSigninFlowFx(t)
		neutral := fx.neutral(t, fx.alice)
		l := fx.start(t, fx.alice, fx.host, "/")
		setCutover(t, fx.srv, cutoverBefore)
		code, _, body := get(t, fx.alice, fx.authorizeURL(l))
		wantNeutral(t, "before", code, body, neutral, fx.member)
	})
	t.Run("DirStore", func(t *testing.T) {
		d := &signinFlowFx{signinSetFx: &signinSetFx{signinFx: newSigninFx(t, signinFxOpts{TLS: true, DirStore: true})}}
		gid := strings.Repeat("ab", 16)
		if _, err := d.st.db.Exec(`INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, ?, ?, 'on', 1, ?, 1, ?, 0)`, d.acctID, d.app, d.host, gid, d.owner); err != nil {
			t.Fatal(err)
		}
		d.alice, _ = d.browser(t, d.member)
		neutral := d.neutral(t, d.alice)
		l := d.start(t, d.alice, d.host, "/")
		code, _, body := get(t, d.alice, d.authorizeURL(l))
		wantNeutral(t, "DirStore", code, body, neutral, d.member)
		if n := d.spent(t); n != 0 {
			t.Fatal("spent")
		}
	})
}

// TestSigninFlowRefusesOnClaimsConsole (§22 item 5, R14): on a host-claim
// console begin, authorize and the watch door answer 409 with the one
// sentence before any other step: no session, no attempt, no app read.
func TestSigninFlowRefusesOnClaimsConsole(t *testing.T) {
	cx := newClaimCase(t)
	for _, b := range []*http.Client{cx.browser, newBrowser(t)} {
		for _, p := range []string{
			"/signin/begin?h=titogo.bab.carlosapp.dev&next=%2F",
			"/signin/begin",
			"/signin/authorize?attempt=x&h=titogo.bab.carlosapp.dev&pk=x&state=x&v=x",
			"/signin/authorize",
		} {
			res, err := b.Get(cx.ts.URL + p)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), claimSigninUnsupportedMsg) {
				t.Errorf("%s = %d\n%s", p, res.StatusCode, body)
			}
			if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("%s: headers %v", p, res.Header)
			}
		}
	}
	for _, app := range []string{"titogo", "nosuch"} {
		code, body := claimRefusedAPI(http.MethodPost, "/api/cli/apps/bab/"+app+"/instances/"+app+".bab.carlosapp.dev/signin-pass", "")(t, cx)
		if code != http.StatusConflict || !strings.Contains(body, claimSigninUnsupportedMsg) {
			t.Errorf("watch door %s = %d %s", app, code, body)
		}
	}
}

// TestSigninAuthorizeAudit (spec §3.5 step 12): one activity row per pass,
// kind signin, naming the record host and the pass's sid; a refusal writes
// none.
func TestSigninAuthorizeAudit(t *testing.T) {
	fx := newSigninFlowFx(t)
	audits := func() []string {
		rows, err := fx.st.db.Query(`SELECT address, action, detail FROM audit WHERE account_id = ? AND app = ? AND action = 'signin' ORDER BY id`, fx.acctID, fx.app)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var a, k, d string
			if err := rows.Scan(&a, &k, &d); err != nil {
				t.Fatal(err)
			}
			out = append(out, a+" "+k+": "+d)
		}
		return out
	}
	fx.neutral(t, fx.alice)
	p, _ := fx.signedIn(t, fx.alice, "/")
	want := []string{fmt.Sprintf("%s signin: signed in to %s (console, sid %s)", fx.member, fx.host, p.SID)}
	if got := audits(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("activity %q, want %q", got, want)
	}
}

// TestSigninRemovalBetweenCheckAndMint (spec §3.5 steps 8 and 9, §6.2): a
// member removed after authorize's first membership check, or a gate that
// stops being issuable then, gets nothing; the attempt is spent all the same.
// A removal that commits after the mint is stamped after its iat.
func TestSigninRemovalBetweenCheckAndMint(t *testing.T) {
	fx := newSigninFlowFx(t)
	neutral := fx.neutral(t, fx.alice)
	for _, c := range []struct {
		what        string
		break_, fix func()
	}{
		{"removed", func() {
			if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
				t.Error(err)
			}
		}, func() {
			if err := fx.st.AddMember(fx.acctID, fx.member, RoleMember, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"gate turning off", func() {
			if _, err := fx.st.db.Exec(`UPDATE signin_gates SET state = 'off', gen = gen + 1 WHERE account_id = ? AND app = ?`, fx.acctID, fx.app); err != nil {
				t.Error(err)
			}
		}, func() {
			fx.sql(t, `UPDATE signin_gates SET state = 'on', done_gen = gen WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		}},
	} {
		l := fx.start(t, fx.alice, fx.host, "/")
		before := fx.spent(t)
		useSigninFlowStage(t, func(stage string) {
			if stage == "authorize checked" {
				c.break_()
			}
		})
		code, _, body := get(t, fx.alice, fx.authorizeURL(l))
		signinFlowStage = nil
		wantNeutral(t, c.what, code, body, neutral, fx.member)
		if fx.spent(t) != before+1 {
			t.Fatalf("%s: the attempt was not spent", c.what)
		}
		c.fix()
		code, _, body = get(t, fx.alice, fx.authorizeURL(l))
		wantExpired(t, c.what+", again", code, body)
	}
	// The other order: a removal that commits after the mint has at >= iat.
	p, _ := fx.signedIn(t, fx.alice, "/")
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.signinDrainAccount(context.Background(), fx.acctID); err != nil {
		t.Fatal(err)
	}
	var at int64
	if err := fx.st.db.QueryRow(`SELECT at FROM signin_revocations WHERE account_id = ? AND subject = ? ORDER BY id DESC LIMIT 1`, fx.acctID, p.Sub).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if at < p.IAT {
		t.Fatalf("removal stamped %d, before the pass's iat %d", at, p.IAT)
	}
}

// ---- the watch door --------------------------------------------------------------

type signinPassJSON struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Expires string `json:"expires"`
	Error   string `json:"error"`
}

func (fx *signinFlowFx) watchURL(host string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.acct + "/" + fx.app + "/instances/" + host + "/signin-pass"
}

func (fx *signinFlowFx) watch(t *testing.T, token, host string) (int, http.Header, signinPassJSON) {
	t.Helper()
	code, hdr, body := rawReq(t, http.MethodPost, fx.watchURL(host), token, "")
	var a signinPassJSON
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		a.Error = strings.TrimSpace(body)
	}
	return code, hdr, a
}

// TestSigninWatchDoorPersonOnly (spec §7, R6): a member gets a 15-minute pass
// for the stored record host, in the legacy door's shape under the sign-in
// cookie's name; every service credential is refused 403, a non-member gets
// the family's 404, and another host the gate is not on is refused.
func TestSigninWatchDoorPersonOnly(t *testing.T) {
	fx := newSigninFlowFx(t)
	code, _, a := fx.watch(t, fx.memberTok, fx.host)
	if code != http.StatusOK || a.Name != gate.SigninCookieName {
		t.Fatalf("member = %d %+v", code, a)
	}
	row := fx.gateRow(t, fx.app)
	p, err := signin.VerifyPass(fx.pub, a.Value, signin.Target{Account: fx.acct, App: fx.app, Host: fx.host, GID: row["gid"].(string)}, lifetimesNow())
	if err != nil {
		t.Fatalf("the watch pass does not verify: %v", err)
	}
	subKey, _ := signinKeys(t, fx.st)
	sub, _ := signin.Subject(subKey, fx.acct, fx.member)
	if p.Sub != sub || p.IAT != lifetimesNow().Unix() || p.EXP-p.IAT != int64(15*time.Minute/time.Second) {
		t.Fatalf("pass %+v, want sub %s, iat now, 15 minutes", p, sub)
	}
	if exp, err := time.Parse(time.RFC3339, a.Expires); err != nil || exp.Unix() != p.EXP {
		t.Fatalf("expires %q, want the pass's exp %d", a.Expires, p.EXP)
	}
	var detail string
	if err := fx.st.db.QueryRow(`SELECT detail FROM audit WHERE account_id = ? AND app = ? AND address = ? ORDER BY id DESC LIMIT 1`, fx.acctID, fx.app, fx.member).Scan(&detail); err != nil ||
		detail != "issued a 15-minute sign-in pass for "+fx.host+" to watch a deploy (cli)" {
		t.Fatalf("audit %q %v", detail, err)
	}

	deploy, err := fx.st.NewServicePrincipalScoped(fx.acctID, "ci-deploy", fx.app, svcrole.Deploy, []string{"edge"}, nil, fx.owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{"deploy": deploy}
	for _, role := range []svcrole.Role{svcrole.Instance, svcrole.Publish, svcrole.Admin} {
		app := fx.app
		if role == svcrole.Admin {
			app = ""
		}
		tokens[string(role)] = serviceToken(t, fx.st, fx.acctID, "ci-"+string(role), app, role)
	}
	for role, tok := range tokens {
		code, _, a := fx.watch(t, tok, fx.host)
		if code != http.StatusForbidden || a.Value != "" {
			t.Errorf("service %s = %d %+v, want 403", role, code, a)
		}
	}
	stranger := cliToken(t, fx.consoleFixture, "eve@keymail.dev", "code-signin-watch-eve")
	if code, _, a := fx.watch(t, stranger, fx.host); code != http.StatusNotFound || a.Value != "" {
		t.Fatalf("stranger = %d %+v", code, a)
	}
	for _, h := range []string{"blog." + fx.acct + "." + fx.appsDomain, "shop.bah.example.org"} {
		if code, _, a := fx.watch(t, fx.memberTok, h); code == http.StatusOK || a.Value != "" {
			t.Fatalf("host %s = %d %+v", h, code, a)
		}
	}
	if code, _, a := fx.watch(t, fx.memberTok, "Not..A.Host"); code != http.StatusNotFound || a.Value != "" {
		t.Fatalf("bad host = %d %+v", code, a)
	}
}

// TestSigninWatchDoorStarting503 (spec §7): a console still starting answers
// 503, Retry-After 60, the starting sentence, before anything about the app.
func TestSigninWatchDoorStarting503(t *testing.T) {
	fx := newSigninFlowFx(t)
	for _, st := range []cutoverState{cutoverUnknown, cutoverDraining} {
		setCutover(t, fx.srv, st)
		for _, h := range []string{fx.host, "nosuch.example.org"} {
			code, hdr, a := fx.watch(t, fx.memberTok, h)
			if code != http.StatusServiceUnavailable || hdr.Get("Retry-After") != "60" || a.Error != msgLifetimesStarting {
				t.Fatalf("%s %s = %d %v %+v", st, h, code, hdr, a)
			}
		}
	}
	setCutover(t, fx.srv, cutoverOn)
	if code, _, _ := fx.watch(t, fx.memberTok, fx.host); code != http.StatusOK {
		t.Fatalf("after the start = %d", code)
	}
}

// TestSigninWatchDoorPendingConflict (spec §7, ruling F5, F12): 409 with the
// cause while the row is not issuable: still switching (done_gen < gen), a
// cause set, another mode, a store without atomic writes, no gate.
func TestSigninWatchDoorPendingConflict(t *testing.T) {
	fx := newSigninFlowFx(t)
	reset := func() {
		fx.sql(t, `UPDATE signin_gates SET state = 'on', done_gen = gen, cause = '' WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
	}
	for _, c := range []struct {
		what, set, msg string
		retry          bool
	}{
		{"turning on", "done_gen = gen - 1", "the sign-in gate on shop is still switching. try again in a minute", true},
		{"turning off", "state = 'off', done_gen = gen - 1", "the sign-in gate on shop is still switching. try again in a minute", true},
		{"a cause", "cause = 'the app''s instance could not be switched over. an operator should check the console''s log'", "the app's instance could not be switched over. an operator should check the console's log", false},
		{"off", "state = 'off'", "no sign-in gate is set on " + fx.host, false},
	} {
		fx.sql(t, `UPDATE signin_gates SET `+c.set+` WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
		code, hdr, a := fx.watch(t, fx.memberTok, fx.host)
		if code != http.StatusConflict || a.Error != c.msg || a.Value != "" || (hdr.Get("Retry-After") == "60") != c.retry {
			t.Fatalf("%s = %d %v %+v, want 409 %q", c.what, code, hdr, a, c.msg)
		}
		reset()
	}
	setCutover(t, fx.srv, cutoverBefore)
	if code, _, a := fx.watch(t, fx.memberTok, fx.host); code != http.StatusConflict || a.Error != signinCauseMode {
		t.Fatalf("before = %d %+v", code, a)
	}
	setCutover(t, fx.srv, cutoverOn)
	fx.sql(t, `DELETE FROM signin_gates WHERE account_id = ? AND app = ?`, fx.acctID, fx.app)
	if code, _, a := fx.watch(t, fx.memberTok, fx.host); code != http.StatusConflict || a.Error != "no sign-in gate is set on "+fx.host {
		t.Fatalf("no row = %d %+v", code, a)
	}

	t.Run("DirStore", func(t *testing.T) {
		d := newSigninFx(t, signinFxOpts{TLS: true, DirStore: true})
		if _, err := d.st.db.Exec(`INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, ?, ?, 'on', 1, ?, 1, ?, 0)`, d.acctID, d.app, d.host, strings.Repeat("ab", 16), d.owner); err != nil {
			t.Fatal(err)
		}
		tok := cliToken(t, d.consoleFixture, d.member, "code-signin-watch-dir")
		code, _, body := rawReq(t, http.MethodPost, d.ts.URL+"/api/cli/apps/"+d.acct+"/"+d.app+"/instances/"+d.host+"/signin-pass", tok, "")
		if code != http.StatusConflict || !strings.Contains(body, signinStoreMsg) {
			t.Fatalf("DirStore = %d %s", code, body)
		}
	})
}

// TestSigninWatchDoorRemovalBetweenCheckAndMint (spec §7, ruling F19): iat is
// read before the final membership check, so a member removed after the
// door's first check gets nothing.
func TestSigninWatchDoorRemovalBetweenCheckAndMint(t *testing.T) {
	fx := newSigninFlowFx(t)
	useSigninFlowStage(t, func(stage string) {
		if stage == "watch checked" {
			if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
				t.Error(err)
			}
		}
	})
	code, _, a := fx.watch(t, fx.memberTok, fx.host)
	if code == http.StatusOK || a.Value != "" {
		t.Fatalf("removed between the checks = %d %+v", code, a)
	}
}

// ---- end to end ------------------------------------------------------------------

// signinEdge is a real edge holding the fixture's gated route by exact key,
// reading the mesh key and the member lists from the fixture's bucket, on
// the lifetimes clock.
func (fx *signinFlowFx) signinEdge(t *testing.T) *edge.Edge {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "edge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "app:"+r.URL.RequestURI()+" cookies:"+r.Header.Get("Cookie"))
	}))
	t.Cleanup(app.Close)
	rec := fx.stored(t)
	if rec.SignIn == nil || rec.Gate == "" {
		t.Fatalf("the finished record carries no sign-in gate: %+v", rec)
	}
	if err := reg.Upsert(registry.Route{Host: fx.host, Kind: "instance", Addr: app.Listener.Addr().String(), Status: "ready", Account: fx.acct, App: fx.app}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetGate(fx.host, rec.Gate, rec.SignInColumn()); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(fx.rel, fx.pub, "")
	// The fixture's own clock, not the package variable a later test
	// replaces; and the mirror stopped and joined before the fixture's
	// store and clock go (cleanups run last-registered first).
	e.SetSigninClock(fx.clock.Now)
	t.Cleanup(e.StopSigninMirror)
	if run := e.ArmHomeMap(); run == nil {
		t.Fatal("the edge has no home map")
	}
	read := make(chan struct{}, 1)
	e.SigninMirror().OnGet(func(g edge.SigninGet) {
		if g.Account == fx.acct && g.Revision > 0 {
			select {
			case read <- struct{}{}:
			default:
			}
		}
	})
	e.MarkServing()
	select {
	case <-read:
	case <-time.After(20 * time.Second):
		t.Fatal("the edge never read the account's member list")
	}
	return e
}

// TestSigninFlowThroughTheEdge is spec §3's whole flow with the real edge
// legs and the real console doors agreeing on every byte: the Sign-in page,
// start, begin, key, authorize, callback and the app. Then the pass is
// refused once alice is removed and the list published.
func TestSigninFlowThroughTheEdge(t *testing.T) {
	t.Run("flow", signinFlowThroughTheEdge)
	// Review finding 7: the edge's mirror is stopped and joined by the
	// fixture's cleanup, so no worker outlives the test, reading a closed
	// store on a clock a later test replaces.
	buf := make([]byte, 1<<22)
	if n := runtime.Stack(buf, true); strings.Contains(string(buf[:n]), "(*SigninMirror).Run") {
		t.Fatal("the edge's sign-in mirror is still running after its test")
	}
}

func signinFlowThroughTheEdge(t *testing.T) {
	fx := newSigninFlowFx(t)
	e := fx.signinEdge(t)
	serve := func(target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://"+fx.host+target, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	cookie := func(rec *httptest.ResponseRecorder, name string) *http.Cookie {
		for _, c := range rec.Result().Cookies() {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("no %s cookie in %v", name, rec.Result().Cookies())
		return nil
	}
	pathOf := func(loc, origin string) string {
		u, err := url.Parse(loc)
		if err != nil || u.Scheme+"://"+u.Host != origin {
			t.Fatalf("%q is not on %s", loc, origin)
		}
		return u.RequestURI()
	}
	next := "/orders?x=1&y=<2>"

	page := serve(next)
	if page.Code != http.StatusUnauthorized || !strings.Contains(page.Body.String(), "/.carlos/signin/start") {
		t.Fatalf("the Sign-in page = %d\n%s", page.Code, page.Body.String())
	}
	start := serve(signin.LegPrefix + "/start?next=" + url.QueryEscape(next))
	if start.Code != http.StatusSeeOther {
		t.Fatalf("start = %d", start.Code)
	}
	code, loc, body := get(t, fx.alice, start.Header().Get("Location"))
	if code != http.StatusSeeOther {
		t.Fatalf("begin = %d\n%s", code, body)
	}
	key := serve(pathOf(loc, "https://"+fx.host))
	if key.Code != http.StatusSeeOther {
		t.Fatalf("key = %d %s", key.Code, key.Body.String())
	}
	tx := cookie(key, gate.SigninTxCookieName)
	code, loc, body = get(t, fx.alice, key.Header().Get("Location"))
	if code != http.StatusSeeOther {
		t.Fatalf("authorize = %d\n%s", code, body)
	}
	cb := serve(pathOf(loc, "https://"+fx.host), tx)
	if cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != next {
		t.Fatalf("callback = %d -> %q\n%s", cb.Code, cb.Header().Get("Location"), cb.Body.String())
	}
	pass := cookie(cb, gate.SigninCookieName)
	app := serve(next, pass)
	if app.Code != http.StatusOK || !strings.HasPrefix(app.Body.String(), "app:"+next+" cookies:") || strings.Contains(app.Body.String(), "carlos_signin") {
		t.Fatalf("with the pass = %d %q", app.Code, app.Body.String())
	}
	// The watch door's pass opens the app too.
	_, _, w := fx.watch(t, fx.memberTok, fx.host)
	if got := serve("/", &http.Cookie{Name: w.Name, Value: w.Value}); got.Code != http.StatusOK {
		t.Fatalf("with the watch pass = %d", got.Code)
	}

	// alice is removed; once the list is out the edge refuses her pass.
	var published uint64
	if err := fx.st.db.QueryRow(`SELECT revision FROM signin_lists WHERE account_id = ?`, fx.acctID).Scan(&published); err != nil {
		t.Fatal(err)
	}
	newer := make(chan struct{}, 1)
	e.SigninMirror().OnGet(func(g edge.SigninGet) {
		if g.Account == fx.acct && g.Revision > published {
			select {
			case newer <- struct{}{}:
			default:
			}
		}
	})
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	fx.advance(t, time.Second)
	if err := fx.srv.signinDrainAccount(context.Background(), fx.acctID); err != nil {
		t.Fatal(err)
	}
	e.SigninMirror().ObserveSerial(time.Now().UnixNano())
	select {
	case <-newer:
	case <-time.After(20 * time.Second):
		t.Fatal("the edge never read the list that names the removal")
	}
	if got := serve(next, pass); got.Code != http.StatusUnauthorized {
		t.Fatalf("a removed member's pass = %d", got.Code)
	}
}

// ---- fix round 1 -------------------------------------------------------------------

// TestSigninAuthorizeExpiredInFlight (review finding 1): a replay that passed
// the early checks while its attempt was live, and reaches the spend after
// the attempt expired and the sweep deleted the spent row, mints nothing.
func TestSigninAuthorizeExpiredInFlight(t *testing.T) {
	fx := newSigninFlowFx(t)
	l := fx.start(t, fx.alice, fx.host, "/")
	code, loc, _ := get(t, fx.alice, fx.authorizeURL(l))
	if code != http.StatusSeeOther {
		t.Fatalf("first = %d", code)
	}
	fx.open(t, l, loc)
	swept := false
	useSigninFlowStage(t, func(stage string) {
		if stage != "authorize checked" || swept {
			return
		}
		swept = true
		fx.clock.Advance(signin.AttemptLifetime + time.Second)
		if n, err := fx.st.sweepSigninAttempts(context.Background(), lifetimesNow()); err != nil || n != 1 {
			t.Errorf("sweep = %d %v, want the spent row deleted", n, err)
		}
	})
	code, _, body := get(t, fx.alice, fx.authorizeURL(l))
	if !swept {
		t.Fatal("the replay did not reach the spend")
	}
	wantExpired(t, "a replay whose attempt expired in flight", code, body)
}

// TestSigninWatchDoorClearInTheGap (review finding 2): a clear that commits
// after the door's first reads leaves nothing to mint: iat, membership and
// the issuable gate are read together.
func TestSigninWatchDoorClearInTheGap(t *testing.T) {
	fx := newSigninFlowFx(t)
	useSigninFlowStage(t, func(stage string) {
		if stage == "watch checked" {
			fx.sql(t, `UPDATE signin_gates SET state = 'off', gen = gen + 1, gid = ? WHERE account_id = ? AND app = ?`,
				strings.Repeat("cd", 16), fx.acctID, fx.app)
		}
	})
	code, _, a := fx.watch(t, fx.memberTok, fx.host)
	if code == http.StatusOK || a.Value != "" {
		t.Fatalf("a clear in the gap = %d %+v, want no pass", code, a)
	}
}

// TestSigninWatchDoorCauseWinsOverPending (review finding 3): a row still
// switching that carries a cause tells the cause, not "try again".
func TestSigninWatchDoorCauseWinsOverPending(t *testing.T) {
	fx := newSigninFlowFx(t)
	fx.sql(t, `UPDATE signin_gates SET done_gen = gen - 1, cause = ? WHERE account_id = ? AND app = ?`, signinCauseRecord, fx.acctID, fx.app)
	code, hdr, a := fx.watch(t, fx.memberTok, fx.host)
	if code != http.StatusConflict || a.Error != signinCauseRecord || hdr.Get("Retry-After") != "" {
		t.Fatalf("pending with a cause = %d %v %+v, want 409 with the cause", code, hdr, a)
	}
}

// signinCountingDB counts every call made on the console's database.
type signinCountingDB struct {
	sqlHandle
	n atomic.Int64
}

func (c *signinCountingDB) Exec(q string, a ...any) (sql.Result, error) {
	c.n.Add(1)
	return c.sqlHandle.Exec(q, a...)
}
func (c *signinCountingDB) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	c.n.Add(1)
	return c.sqlHandle.ExecContext(ctx, q, a...)
}
func (c *signinCountingDB) Query(q string, a ...any) (*sql.Rows, error) {
	c.n.Add(1)
	return c.sqlHandle.Query(q, a...)
}
func (c *signinCountingDB) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	c.n.Add(1)
	return c.sqlHandle.QueryContext(ctx, q, a...)
}
func (c *signinCountingDB) QueryRow(q string, a ...any) *sql.Row {
	c.n.Add(1)
	return c.sqlHandle.QueryRow(q, a...)
}
func (c *signinCountingDB) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	c.n.Add(1)
	return c.sqlHandle.QueryRowContext(ctx, q, a...)
}
func (c *signinCountingDB) Begin() (*sql.Tx, error) {
	c.n.Add(1)
	return c.sqlHandle.Begin()
}
func (c *signinCountingDB) BeginTx(ctx context.Context, o *sql.TxOptions) (*sql.Tx, error) {
	c.n.Add(1)
	return c.sqlHandle.BeginTx(ctx, o)
}

// TestSigninAuthorizeRefusalsSameWork (review finding 4): an account that
// does not exist and one the person is not a member of are refused after the
// same number of database calls, with the same headers and no
// Server-Timing; begin carries none either.
func TestSigninAuthorizeRefusalsSameWork(t *testing.T) {
	fx := newSigninFlowFx(t)
	if fx.srv.store != fx.st {
		t.Fatal("the server does not use the fixture's store")
	}
	other := int64(8)
	if err := fx.st.CreateAccount(other, domains.Sqid(other), "Other", fx.owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.neutral(t, fx.alice) // the session's last-seen stamp, once
	run := func(h string) (int64, http.Header, string) {
		l := fx.start(t, fx.alice, h, "/")
		c := &signinCountingDB{sqlHandle: fx.st.db}
		fx.st.db = c
		res, err := fx.alice.Get(fx.authorizeURL(l))
		fx.st.db = c.sqlHandle
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("%s = %d", h, res.StatusCode)
		}
		res.Header.Del("Date")
		return c.n.Load(), res.Header, string(b)
	}
	nA, hA, bA := run("shop." + domains.Sqid(999) + "." + fx.appsDomain)
	nB, hB, bB := run("shop." + domains.Sqid(other) + "." + fx.appsDomain)
	if nA != nB {
		t.Errorf("database calls: no account %d, not a member %d", nA, nB)
	}
	if fmt.Sprint(hA) != fmt.Sprint(hB) || bA != bB {
		t.Errorf("headers differ:\n%v\n%v", hA, hB)
	}
	if hA.Get("Server-Timing") != "" {
		t.Errorf("authorize carries Server-Timing %q", hA.Get("Server-Timing"))
	}
	res, err := fx.alice.Get(fx.beginURL(fx.host, "/"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("Server-Timing") != "" {
		t.Errorf("begin carries Server-Timing %q", res.Header.Get("Server-Timing"))
	}
}

// TestSigninWatchDoorClaimsBeforeCredentials (review finding 5): on a
// host-claim console the watch door answers 409 with the one sentence to a
// missing bearer and a service credential too, before credential dispatch.
func TestSigninWatchDoorClaimsBeforeCredentials(t *testing.T) {
	cx := newClaimCase(t)
	svc := serviceToken(t, cx.st, OpsAccountID, "ci-claims", "titogo", svcrole.Instance)
	for what, tok := range map[string]string{"no bearer": "", "a bad bearer": "nope", "a service credential": svc} {
		code, _, body := rawReq(t, http.MethodPost, cx.ts.URL+"/api/cli/apps/bab/titogo/instances/titogo.bab.carlosapp.dev/signin-pass", tok, "")
		if code != http.StatusConflict || !strings.Contains(body, claimSigninUnsupportedMsg) {
			t.Errorf("%s = %d %s", what, code, body)
		}
	}
}

// TestSigninLegHeadersOnRetiredHost (review finding 6): a sign-in leg reaching
// a retired console hostname is redirected with no-store and no-referrer.
func TestSigninLegHeadersOnRetiredHost(t *testing.T) {
	fx := newSigninFlowFx(t)
	fx.srv.redirects["old.console.test"] = true
	l := fx.start(t, fx.alice, fx.host, "/")
	for _, u := range []string{fx.authorizeURL(l), fx.beginURL(fx.host, "/")} {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		req.Host = "old.console.test"
		res, err := fx.alice.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusMovedPermanently {
			t.Fatalf("%s on the retired host = %d", u, res.StatusCode)
		}
		if cc, rp := res.Header.Get("Cache-Control"), res.Header.Get("Referrer-Policy"); cc != "no-store" || rp != "no-referrer" {
			t.Errorf("%s: Cache-Control %q, Referrer-Policy %q", u, cc, rp)
		}
	}
}

// ---- fix round 2 -------------------------------------------------------------------

// TestSigninEarlyChecksMatchTheRouter (review round 2, finding A): the
// checks made before the mux (the claims refusal, the leg headers before a
// retired-host redirect, the lifetimes admission's exemption and the perf
// skip) decide the route as the mux does, so a path with an escaped
// character in a literal segment, or one the mux cleans, gets them too.
func TestSigninEarlyChecksMatchTheRouter(t *testing.T) {
	t.Run("claims console", func(t *testing.T) {
		cx := newClaimCase(t)
		svc := serviceToken(t, cx.st, OpsAccountID, "ci-claims-esc", "titogo", svcrole.Instance)
		for _, p := range []string{
			"/api/cli/apps/bab/titogo/%69nstances/titogo.bab.carlosapp.dev/signin-pass",
			"/api/cli/apps/bab/titogo/instances/titogo.bab.carlosapp.dev/s%69gnin-pass",
			"/api/cli/%61pps/bab/titogo/instances/titogo.bab.carlosapp.dev/signin-pass",
			"/api/cli/apps/bab/titogo/instances/a%2Fb/signin-pass",
		} {
			for what, tok := range map[string]string{"no bearer": "", "a service credential": svc} {
				code, _, body := rawReq(t, http.MethodPost, cx.ts.URL+p, tok, "")
				if code != http.StatusConflict || !strings.Contains(body, claimSigninUnsupportedMsg) {
					t.Errorf("%s, %s = %d %s", p, what, code, body)
				}
			}
		}
		// Set and clear (and the settings form) answer the same 409 before
		// their credential dispatch, under every spelling the mux routes.
		for _, c := range []struct{ method, path string }{
			{http.MethodPut, "/api/cli/apps/bab/titogo/signin-gate"},
			{http.MethodPut, "/api/cli/apps/bab/titogo/s%69gnin-gate"},
			{http.MethodDelete, "/api/cli/%61pps/bab/titogo/signin-gate"},
			{http.MethodDelete, "/api/cli/apps/bab/titogo/signin-gate"},
			{http.MethodPost, "/a/bab/apps/titogo/signin-gate"},
			{http.MethodPost, "/a/bab/%61pps/titogo/signin-gate"},
		} {
			for what, tok := range map[string]string{"no bearer": "", "a service credential": svc} {
				code, _, body := rawReq(t, c.method, cx.ts.URL+c.path, tok, "")
				if code != http.StatusConflict || !strings.Contains(body, claimSigninUnsupportedMsg) {
					t.Errorf("%s %s, %s = %d %s", c.method, c.path, what, code, body)
				}
			}
		}
		for _, p := range []string{"/s%69gnin/begin?h=x", "/signin/%61uthorize?attempt=x", "//signin/begin"} {
			code, _, body := get(t, cx.browser, cx.ts.URL+p)
			if code != http.StatusConflict || !strings.Contains(body, claimSigninUnsupportedMsg) {
				t.Errorf("%s = %d", p, code)
			}
		}
	})
	t.Run("lifetimes console", func(t *testing.T) {
		fx := newSigninFlowFx(t)
		fx.srv.redirects["old.console.test"] = true
		l := fx.start(t, fx.alice, fx.host, "/")
		q := strings.TrimPrefix(fx.authorizeURL(l), fx.ts.URL+"/signin/authorize")
		for _, p := range []string{"/s%69gnin/authorize" + q, "/signin/%61uthorize" + q, "//signin/authorize" + q, "/s%69gnin/begin?h=" + fx.host} {
			req, _ := http.NewRequest(http.MethodGet, fx.ts.URL+p, nil)
			req.Host = "old.console.test"
			res, err := fx.alice.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusMovedPermanently || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("%s on the retired host = %d, Cache-Control %q, Referrer-Policy %q", p, res.StatusCode, res.Header.Get("Cache-Control"), res.Header.Get("Referrer-Policy"))
			}
		}
		// On the console's own host the escaped spelling is authorize itself,
		// with no Server-Timing.
		res, err := fx.alice.Get(fx.ts.URL + "/s%69gnin/authorize" + q)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusSeeOther || res.Header.Get("Server-Timing") != "" || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("escaped authorize = %d, %v", res.StatusCode, res.Header)
		}
		// While starting, the escaped watch path is the door's own 503, not
		// the admission's.
		setCutover(t, fx.srv, cutoverUnknown)
		code, hdr, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/%69nstances/"+fx.host+"/signin-pass", fx.memberTok, "")
		if code != http.StatusServiceUnavailable || hdr.Get("Retry-After") != "60" || !strings.Contains(body, msgLifetimesStarting) {
			t.Errorf("escaped watch path while starting = %d %v %s", code, hdr, body)
		}
	})
	t.Run("lifetimes console, set and clear", func(t *testing.T) {
		fx := newSigninSetFx(t)
		if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != http.StatusOK || a.State != "on" {
			t.Fatalf("set = %d %+v", code, a)
		}
		// While starting, a repeated set under an escaped spelling is the
		// door's own repeated-state answer, not the admission's 503.
		setCutover(t, fx.srv, cutoverUnknown)
		for _, p := range []string{"/api/cli/apps/" + fx.acct + "/" + fx.app + "/s%69gnin-gate", "/api/cli/%61pps/" + fx.acct + "/" + fx.app + "/signin-gate"} {
			code, _, body := rawReq(t, http.MethodPut, fx.ts.URL+p, fx.ownerTok, "")
			if code != http.StatusOK || !strings.Contains(body, `"on"`) {
				t.Errorf("escaped repeated set while starting %s = %d %s", p, code, body)
			}
		}
	})
}

// TestSigninRouteMatchesTheMux holds signinRoute to a real http.ServeMux
// carrying every declared route: for every method and path below, the
// sign-in route it names is the one the mux would send the request to, and
// it names none where the mux sends the request anywhere else. It also pins
// the three pattern constants to the declarations.
func TestSigninRouteMatchesTheMux(t *testing.T) {
	m := http.NewServeMux()
	seen := map[string]bool{}
	for _, d := range routeDecls {
		if seen[d.Pattern] {
			continue
		}
		seen[d.Pattern] = true
		m.HandleFunc(d.Pattern, func(http.ResponseWriter, *http.Request) {})
	}
	for _, p := range []string{signinBeginPattern, signinAuthorizePattern, signinPassPattern, signinSetPattern, signinClearPattern, signinFormPattern} {
		if !seen[p] {
			t.Fatalf("%s is not a declared route", p)
		}
	}
	paths := []string{
		"/signin/begin", "/signin/authorize", "/s%69gnin/begin", "/signin/%61uthorize", "/signin%2Fbegin",
		"//signin/begin", "/signin//authorize", "/signin/./authorize", "/x/../signin/begin", "/signin/begin/",
		"/signin/begin/x", "/SIGNIN/begin", "/signin", "/signin/", "/%2e%2e/signin/begin",
		"/api/cli/apps/bab/titogo/instances/h.x/signin-pass", "/api/cli/apps/bab/titogo/%69nstances/h.x/signin-pass",
		"/api/cli/apps/bab/titogo/instances/a%2Fb/signin-pass", "/api/cli/apps/bab/titogo/instances/h.x/s%69gnin-pass",
		"/api/cli/%61pps/bab/titogo/instances/h.x/signin-pass", "/api/cli/apps/bab/titogo/instances//signin-pass",
		"/api/cli/apps/bab/titogo/instances/h.x/signin-pass/", "/api//cli/apps/bab/titogo/instances/h.x/signin-pass",
		"/api/cli/apps/bab/titogo/instances/h.x/gate-pass", "/api/cli/apps/bab/titogo/instances/h.x/../h.y/signin-pass",
		"/api/cli/apps/bab/%20/instances/h.x/signin-pass", "/api/cli/apps/bab/titogo/instances/h.x/signin-pass%2F",
		"/api/cli/apps/%2F/titogo/instances/h.x/signin-pass", "/api/cli/apps/bab/%2F/instances/h.x/signin-pass",
		"/api/cli/apps/bab/titogo/instances/%2F/signin-pass", "/api/cli/apps/bab/titogo/instances/%2f/signin-pass",
		"/api/cli/apps/bab/titogo/signin-gate", "/api/cli/apps/bab/titogo/s%69gnin-gate", "/api/cli/%61pps/bab/titogo/signin-gate",
		"/api//cli/apps/bab/titogo/signin-gate", "/api/cli/apps/bab/titogo/signin-gate/", "/api/cli/apps/bab/%2F/signin-gate",
		"/api/cli/apps/%2F/titogo/signin-gate", "/api/cli/apps/bab//signin-gate", "/api/cli/apps/bab/titogo/x/../signin-gate",
		"/api/cli/apps/bab/titogo/signin-gate%2F", "/api/cli/apps/bab/a%2Fb/signin-gate",
		"/a/bab/apps/titogo/signin-gate", "/a/bab/%61pps/titogo/signin-gate", "/%61/bab/apps/titogo/signin-gate",
		"/a/bab/apps/titogo/signin-gate/", "/a//bab/apps/titogo/signin-gate", "/a/%2F/apps/titogo/signin-gate",
		"/a/bab/apps/%2F/signin-gate", "/a/bab/apps/titogo/s%69gnin-gate",
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, p := range paths {
			r := httptest.NewRequest(method, "http://console.test"+p, nil)
			_, pat := m.Handler(r)
			want := ""
			switch pat {
			case signinBeginPattern, signinAuthorizePattern, signinPassPattern, signinSetPattern, signinClearPattern, signinFormPattern:
				want = pat
			}
			if got := signinRouteOf(r.Method, r.URL.EscapedPath()); got != want {
				t.Errorf("%s %s: signinRoute %q, the mux %q", method, p, got, pat)
			}
		}
	}
}
