// Package gate is the password curtain the edge holds in front of a gated
// host: one shared password per hostname, a neutral page that asks for it,
// and a cookie that remembers the answer for a week. Spec:
// docs/superpowers/specs/2026-09-07-password-gate-design.md.
//
// The edge calls Admit once per request to a route whose registry row
// carries a gate hash. Everything else here — the rules the console
// applies before hashing, the cookie's shape, the attempt limiter — is
// owned by this package so the two console doors and the edge cannot
// drift from one another.
//
// The cookie is Secure, always. A gate that a network can read the answer
// to is not a curtain, and the platform terminates TLS at the edge for
// every real host — so the one place this bites is a plain-http dev edge
// (`carlos edge -dev`), which cannot pass its own gate except on
// localhost, where browsers make an exception for Secure. Testing a gate
// off-localhost means testing it over https.
package gate

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// CookieName is the browser cookie a passed gate sets; stripped from
	// the request before it reaches the app.
	CookieName = "carlos_gate"
	// SigninCookieName is the sign-in gate's pass cookie (spec
	// docs/superpowers/specs/2026-12-07-signin-gate-design.md §3.6), and
	// SigninTxCookieName the key leg's transaction cookie (§3.4). Both are
	// host-only __Host- cookies, verified only by a platform edge holding a
	// sign-in target and stripped before any dispatch to tenant code
	// (JudgeSigninCookies). Named here, not in internal/signin, because this
	// package never imports that one (pre-flight ruling F9).
	SigninCookieName   = "__Host-carlos_signin"
	SigninTxCookieName = "__Host-carlos_signin_tx"
	// LoginPath is the form's action on a gated host. Ordinary on every
	// other host and for every other method.
	LoginPath = "/.carlos/gate"
	// Lifetime is how long a cookie stays valid; the expiry is inside the
	// value, so a stolen cookie is bounded even if the browser keeps it.
	Lifetime = 7 * 24 * time.Hour

	// MaxFormBody bounds the login POST's body. Exported because the edge
	// parses that form too — it routes a login POST by the `next` field
	// (spec §4.2) — and the two must agree on one number.
	MaxFormBody = 4 << 10

	bcryptCost  = 10
	minPassword = 8
	maxPassword = 72 // bcrypt's input limit; longer is refused, never truncated
)

// CheckPassword is the door's rule, applied by the console before hashing.
func CheckPassword(p string) error {
	if len(p) < minPassword {
		return fmt.Errorf("password must be at least %d characters", minPassword)
	}
	if len(p) > maxPassword {
		return fmt.Errorf("password must be at most %d bytes", maxPassword)
	}
	return nil
}

// Hash is bcrypt at cost 10. The console calls it once per set; the edge
// never does (it compares on the login POST and verifies an HMAC cookie
// on every other request).
func Hash(p string) (string, error) {
	if err := CheckPassword(p); err != nil {
		return "", err
	}
	b, err := bcrypt.GenerateFromPassword([]byte(p), bcryptCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func comparePassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// Gate is the per-edge instance: one limiter shared by every gated host on
// the box (keys carry the host), a clock and a comparer for tests.
type Gate struct {
	limiter *Limiter
	now     func() time.Time
	compare func(hash, password string) bool
}

// New is the edge's constructor. There is no configuration.
func New() *Gate {
	g := &Gate{now: time.Now, compare: comparePassword}
	g.limiter = NewLimiter(func() time.Time { return g.now() })
	return g
}

// Admit decides one request to a gated host. host is the route's own
// hostname (the row's, not the request's — an alias and a path-routed
// prefix must agree on which key signs), hash the row's gate.
//
// true: the request carries a valid cookie, now stripped from the Cookie
// header; the caller proxies it exactly as it would have. false: Admit has
// written the whole response — the login page (401), the redirect after a
// successful POST (303), the cross-origin refusal (403), or the
// too-many-attempts page (429).
//
// Do not call Admit for a row with an empty hash. An empty hash fails
// closed, not open — no password can match it and no cookie verifies
// against it, so the host would become unreachable rather than public.
// The edge gates on up.route.Gate != "" before it gets here.
func (g *Gate) Admit(w http.ResponseWriter, r *http.Request, host, hash string) bool {
	if r.Method == http.MethodPost && r.URL.Path == LoginPath {
		g.login(w, r, host, hash)
		return false
	}
	// Any cookie by this name will do. Tenant hosts share a wildcard apex,
	// so a sibling host — or an XSS on one — can plant a second
	// carlos_gate for .apex that sorts ahead of the real one; taking only
	// the first would let that lock the visitor out for good.
	for _, c := range r.Cookies() {
		if c.Name == CookieName && Verify(c.Value, host, hash, g.now()) {
			stripCookie(r)
			return true
		}
	}
	writePage(w, r, host, http.StatusUnauthorized, "", SafeNext(r.URL.RequestURI()))
	return false
}

func (g *Gate) login(w http.ResponseWriter, r *http.Request, host, hash string) {
	// The edge may already have parsed this form — it routes a login POST
	// by the `next` field (spec §4.2) — in which case the body is spent
	// and was bounded there. ParseForm itself is idempotent: with PostForm
	// already set it returns the cached values.
	if r.PostForm == nil {
		r.Body = http.MaxBytesReader(w, r.Body, MaxFormBody)
	}
	if err := r.ParseForm(); err != nil {
		writePage(w, r, host, http.StatusUnauthorized, msgWrong, "/")
		return
	}
	next := SafeNext(r.PostForm.Get("next"))
	if !sameOrigin(r) {
		// The POST needs no cookie, so SameSite does not cover it: a hidden
		// form on an attacker's page could auto-submit eleven guesses and
		// park a visitor at 429 on a site they can otherwise reach. Refuse
		// before the bucket is touched and before bcrypt runs, and say
		// nothing about the password — none was judged.
		writePage(w, r, host, http.StatusForbidden, "", next)
		return
	}
	if !g.limiter.Allow(clientKey(r) + "\x1f" + host) {
		w.Header().Set("Retry-After", "60")
		writePage(w, r, host, http.StatusTooManyRequests, msgTooMany, next)
		return
	}
	if !g.compare(hash, r.PostForm.Get("password")) {
		writePage(w, r, host, http.StatusUnauthorized, msgWrong, next)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    Mint(host, hash, g.now().Add(Lifetime)),
		Path:     "/",
		MaxAge:   int(Lifetime / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// sameOrigin reports whether the POST came from the host it is posting to.
// An absent Origin is allowed — curl and older clients send none — but a
// present one must match, and "null" (a sandboxed frame, a file:// page)
// never does. The comparison is against r.Host, not the route's host: an
// alias posts from its own name, and the route's primary is a different
// string. A request carrying a public host (WithPublicHost) is compared
// against that instead.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	host := r.Host
	if public, ok := r.Context().Value(publicHostKey{}).(string); ok && public != "" {
		host = public
	}
	return strings.EqualFold(hostOnly(u.Host), hostOnly(host))
}

type publicHostKey struct{}

// WithPublicHost marks ctx's request as one the visitor sent to host, not
// to the request's own Host. The edge sets it for a request a linked
// deployment's hub delivered (linked deployments spec §6.3): the edge
// routes it under the home's hostname, while the visitor's browser posts
// the login form from the public one, so the Origin check compares against
// host.
func WithPublicHost(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, publicHostKey{}, host)
}

type clientAddrKey struct{}

// WithClientAddr marks ctx's request as one from the visitor at addr,
// whatever its RemoteAddr says, for the attempt limiter. The edge sets it
// only where RemoteAddr is shared by every visitor and a verified party
// named the real one: a request a hub delivered over a tunnel, a linked
// deployment's included (linked deployments spec §6.2, #1348), whose
// RemoteAddr is the tunnel's and addr the client the hub observed; and a
// verified backhaul hop, whose RemoteAddr is the sending edge's and addr
// the client that edge observed.
func WithClientAddr(ctx context.Context, addr string) context.Context {
	return context.WithValue(ctx, clientAddrKey{}, addr)
}

// hostOnly drops the port, if there is one, so :443 and an implicit 443
// are the same origin here.
func hostOnly(h string) string {
	if x, _, err := net.SplitHostPort(h); err == nil {
		return x
	}
	return h
}

// SafeNext is the entire open-redirect surface: a path on this host, or
// "/". Exported because the edge sanitises the login POST's `next` with it
// before resolving the upstream (spec §4.2) — one sanitiser, so the path
// the edge routes a login POST by and the path it redirects to cannot
// differ.
func SafeNext(next string) string {
	// A control byte — a tab above all — survives net/http's header writer,
	// which rewrites only CR and LF, and browsers strip it before they
	// resolve the URL: "/\t/evil.example/" would leave here intact and land
	// as "//evil.example/". Refuse the lot before the shape is judged.
	if strings.IndexFunc(next, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "/"
	}
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	// Bouncing back to the login path lands on a page the app behind the
	// curtain does not serve; root is the honest destination.
	p, _, _ := strings.Cut(next, "?")
	p, _, _ = strings.Cut(p, "#")
	if p == LoginPath {
		return "/"
	}
	return next
}

// clientKey is the remote address without its port. A request carrying a
// visitor address (WithClientAddr) is keyed on that instead: the edge sets
// one for a verified backhaul hop, whose remote address is the sibling
// edge's (spec §4.2 once folded every hop from that edge into one bucket,
// which let one visitor spend every other visitor's attempts, hunt H5-M11),
// and for a linked deployment's request.
func clientKey(r *http.Request) string {
	if addr, ok := r.Context().Value(clientAddrKey{}).(string); ok && addr != "" {
		return addr
	}
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// stripCookie removes the gate cookie from the request so the app behind
// the curtain never sees it. Other cookies pass through in their order.
//
// It re-serialises from r.Cookies() rather than editing the header text,
// which has two consequences worth knowing: a cookie Go's parser drops as
// malformed does not reach the app either, and a quoted value arrives
// unquoted, because that is what Cookie.Value holds. Both are narrower
// than what the app would have received unproxied, and neither has ever
// mattered for a real client — but an app that hand-parses exotic cookies
// is looking at this function, not at a browser bug.
func stripCookie(r *http.Request) {
	stripNamed(r, CookieName)
}

// stripNamed rewrites r's Cookie header from r.Cookies() without the cookies
// called one of names (stripCookie's rules).
func stripNamed(r *http.Request, names ...string) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if !slices.Contains(names, c.Name) {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	if len(parts) > 0 {
		r.Header.Set("Cookie", strings.Join(parts, "; "))
	}
}

// StripCookie removes every gate cookie from r, for an edge handing a
// request to an app that is not the gate's (a prefix-selected target,
// #1722), and reports whether r may go on. A request with no gate cookie is
// left exactly as it came. One with a gate cookie is rewritten by
// stripCookie, as Admit rewrites every request it admits: the same parser
// (net/http's) decides what a gate cookie is here and at the gate.
//
// It reports false, and the caller refuses the request, when the header
// text names a gate cookie that net/http did not read (above its cookie
// count limit it reads none at all): nothing here can vouch that the
// credential is gone, so it is never handed on (Paul, 2026-12-06: refuse
// up front). A gated route refuses such a request at Admit for the same
// reason, finding no cookie it can verify.
func StripCookie(r *http.Request) bool {
	for _, c := range r.Cookies() {
		if c.Name == CookieName {
			stripCookie(r)
			return true
		}
	}
	return !namesGateCookie(r.Header.Values("Cookie"))
}

// SigninCookies is what one request's Cookie header, as it came, holds of the
// two sign-in cookies (SigninCookieName, SigninTxCookieName): JudgeSigninCookies
// makes it once per request, and Strip acts on it without judging again.
type SigninCookies struct {
	named int // pairs of either name in the header text
	read  int // of those, the ones net/http read
}

// signinScanned, when set (tests only), is called once per JudgeSigninCookies.
var signinScanned func(*http.Request)

// OnSigninCookieScan installs f, called with the request at each call of
// JudgeSigninCookies; nil removes it. For tests: it is not safe to
// call while requests are served.
func OnSigninCookieScan(f func(*http.Request)) { signinScanned = f }

// JudgeSigninCookies scans r's Cookie header once for the sign-in cookies,
// for an edge handing the request to tenant code, local or remote (sign-in
// gate spec §9): only a platform edge holding a sign-in target verifies them,
// and no app may see them. It changes nothing. A request whose header names
// neither costs that one scan and no more. A header that names one, say a
// cookie left over from a gate since turned off, is parsed again: here, to
// count the ones net/http read, and by Strip, to rebuild it.
//
// It is asked before any strip. Every strip rewrites the header from the
// cookies net/http read, so an unread sign-in cookie would be gone,
// unrefused, if it were judged after one.
func JudgeSigninCookies(r *http.Request) SigninCookies {
	if f := signinScanned; f != nil {
		f(r)
	}
	c := SigninCookies{named: countNamed(r.Header.Values("Cookie"), SigninCookieName, SigninTxCookieName)}
	if c.named == 0 {
		return c
	}
	for _, ck := range r.Cookies() {
		if ck.Name == SigninCookieName || ck.Name == SigninTxCookieName {
			c.read++
		}
	}
	return c
}

// Readable reports whether net/http read every sign-in cookie the header
// names. When it did not, the caller refuses the request (400,
// WriteUnreadableSigninCookie): nothing here can vouch that one is gone.
func (c SigninCookies) Readable() bool { return c.named <= c.read }

// Strip removes both sign-in cookies from r, the request c was judged on and
// found Readable. A request that named neither is left exactly as it came.
// carlos_gate is not touched: it follows its own rule (StripCookie, Admit).
func (c SigninCookies) Strip(r *http.Request) {
	if c.named > 0 {
		stripNamed(r, SigninCookieName, SigninTxCookieName)
	}
}

// namesGateCookie reports whether any pair in the Cookie header text is
// named CookieName, by net/http's own trimming (spaces and tabs around the
// pair and around the name).
func namesGateCookie(vals []string) bool {
	return namesCookie(vals, CookieName)
}

// namesCookie reports whether any pair in the Cookie header text is named
// one of names (namesGateCookie's trimming).
func namesCookie(vals []string, names ...string) bool {
	return countNamed(vals, names...) > 0
}

// countNamed counts the pairs in the Cookie header text named one of names,
// by net/http's own trimming (spaces and tabs around the pair and around
// the name).
func countNamed(vals []string, names ...string) int {
	n := 0
	for _, v := range vals {
		for _, part := range strings.Split(v, ";") {
			name, _, _ := strings.Cut(strings.Trim(part, " \t"), "=")
			if slices.Contains(names, strings.Trim(name, " \t")) {
				n++
			}
		}
	}
	return n
}
