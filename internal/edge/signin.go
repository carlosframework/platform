package edge

// The sign-in gate's admission and cookie rules (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §3.7, §3.8, §9).
// The legs themselves are in signin_legs.go.
//
// A sign-in target is a route row whose signin column is set. Only a platform
// edge holding the row verifies the two sign-in cookies
// (gate.SigninCookieName, gate.SigninTxCookieName); every dispatch to tenant
// code strips them first, and an unreadable one is refused 400.

import (
	"log"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/signin"
)

// signinLists is how admission reads the accounts' revocation lists (spec
// §6.3; pre-flight ruling F8). Admits reports whether a pass for sub, issued
// at iat, may be admitted for the account sqid: the account's list is
// current at this admission and voids neither sub nor every member at or
// after iat. Task 7's mirror, built in EnableStatic, implements it; tests
// install a fake (useSigninLists). With none installed, admission admits
// nobody.
type signinLists interface {
	Admits(sqid, sub string, iat time.Time) bool
}

type signinListsRef struct{ l signinLists }

// signinListsHolder is the Edge's slot for its signinLists.
type signinListsHolder struct {
	p atomic.Pointer[signinListsRef]
}

// useSigninLists installs l as the lists admission reads; nil admits nobody.
func (e *Edge) useSigninLists(l signinLists) {
	if l == nil {
		e.signinLists.p.Store(nil)
		return
	}
	e.signinLists.p.Store(&signinListsRef{l})
}

func (e *Edge) currentSigninLists() signinLists {
	if ref := e.signinLists.p.Load(); ref != nil {
		return ref.l
	}
	return nil
}

// hostOfRequest is r.Host without its port, as ServeHTTP selects by it.
func hostOfRequest(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		return h
	}
	return r.Host
}

// signinDirect is §9's Direct rule: the request came to the record host
// itself, selected by exact key on this box (directly, or through a verified
// backhaul or HA hop, which arrive here under the same name), and not as a
// linked request, a tunnel delivery, an alias, a path target or a demo.
// Only then is the Sign in link offered, a leg answered or a pass read.
func (e *Edge) signinDirect(r *http.Request, host string, up upstream) bool {
	if _, pinned := linkPinFrom(r.Context()); pinned || fromTunnel(r.Context()) {
		return false
	}
	return up.route.SignIn != "" && host == up.route.Host && !up.alias && !up.platformAlias && up.front == nil &&
		!up.viaTunnel && up.regional == regionalNone && !up.route.IsDemo() && e.servesExactly(host)
}

// signinStartLink is the Sign in button's link back to the start leg, with
// next the path the visitor was refused on (signin.Next: a /.carlos/ path
// becomes "/").
func signinStartLink(r *http.Request) string {
	return signin.LegPrefix + "/start?" + url.Values{"next": {signin.Next(r.URL.RequestURI())}}.Encode()
}

// writeSigninPage answers the Sign-in page at status, with the link only
// where direct offers it and the target's column can be followed. A 503 is
// writeSigninUnavailable's.
func writeSigninPage(w http.ResponseWriter, r *http.Request, status int, host string, up upstream, direct bool) {
	gate.WriteSigninPage(w, r, status, signinPage(r, host, up, direct))
}

// writeSigninUnavailable answers the Sign-in page's 503 variant, with the
// link. writeHeader is the caller's UnavailableHeader call, which names the
// site and sets Retry-After (#421).
func writeSigninUnavailable(w http.ResponseWriter, r *http.Request, host string, up upstream, writeHeader func()) {
	gate.WriteSigninUnavailable(w, r, signinPage(r, host, up, true), writeHeader)
}

func signinPage(r *http.Request, host string, up upstream, direct bool) gate.SigninPage {
	p := gate.SigninPage{Host: host}
	if _, _, ok := provision.ParseSignInColumn(up.route.SignIn); ok && direct {
		p.Start = signinStartLink(r)
	}
	return p
}

// signinNotFound is the plain reserved-path 404 a leg gets wherever it is
// not answered (§9): never the app, never cached.
func signinNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.NotFound(w, r)
}

// stripSigninCookies removes both sign-in cookies from r before it goes on
// to tenant code, and reports whether it may: an unreadable one is refused
// here with the 400 page.
func stripSigninCookies(w http.ResponseWriter, r *http.Request) bool {
	c, ok := judgeSigninCookies(w, r)
	if ok {
		c.Strip(r)
	}
	return ok
}

// judgeSigninCookies is the request's one judgment of the sign-in cookies (one
// scan of the header when it names neither; gate.JudgeSigninCookies), and
// answers the 400 page when one cannot be read (ok false). A step that
// strips carlos_gate as well asks it first, on the header as it came, and
// strips by its answer afterwards: either strip rewrites the header without
// the cookies net/http could not read.
func judgeSigninCookies(w http.ResponseWriter, r *http.Request) (c gate.SigninCookies, ok bool) {
	if c = gate.JudgeSigninCookies(r); c.Readable() {
		return c, true
	}
	gate.WriteUnreadableSigninCookie(w, r)
	return c, false
}

// signinDemoGuard is the demo entries' sign-in rule (plan Task 6; spec §22
// item 1), run before a demo entry can serve app traffic: a leg path is the
// plain 404; a selected route carrying signin gets the Sign-in page with no
// link and admits nobody (set refuses a demo app, so this is defence in
// depth); otherwise the sign-in cookies are stripped. It reports whether it
// answered.
func (e *Edge) signinDemoGuard(w http.ResponseWriter, r *http.Request, up upstream, ok bool) bool {
	if signin.IsLegPath(r.URL.Path) {
		signinNotFound(w, r)
		return true
	}
	if ok && up.route.SignIn != "" {
		gate.WriteSigninPage(w, r, http.StatusUnauthorized, gate.SigninPage{Host: hostOfRequest(r)})
		return true
	}
	return !stripSigninCookies(w, r)
}

// signinPass verifies one pass cookie value against up's row (§3.7): the
// signature under the release key, its shape and times, its account, app,
// host and gate id, and the account's revocation list. It fails closed with
// no release key, no deployment store, no lists or an unreadable column.
func (e *Edge) signinPass(raw string, up upstream, now time.Time) (signin.Pass, bool) {
	_, gid, ok := provision.ParseSignInColumn(up.route.SignIn)
	lists := e.currentSigninLists()
	if !ok || len(e.staticPub) == 0 || e.staticStore == nil || lists == nil {
		return signin.Pass{}, false
	}
	t := signin.Target{Account: up.route.Account, App: up.route.App, Host: up.route.Host, GID: gid}
	p, err := signin.VerifyPass(e.staticPub, raw, t, now)
	if err != nil {
		return signin.Pass{}, false
	}
	if !lists.Admits(p.Account, p.Sub, time.Unix(p.IAT, 0)) {
		log.Printf("edge: signin: %s refused a revoked or unlisted pass (sid %s)", up.route.Host, p.SID)
		return signin.Pass{}, false
	}
	return p, true
}

// admitSignin is admitGate's step on a sign-in target (§3.7): a pass that
// verifies admits, on a request the Direct rule covers; then every platform
// cookie is stripped and the response is marked private, no-store. Anything
// else gets the Sign-in page, 401. POST /.carlos/gate gets the page too,
// with no bcrypt compare and no limiter token: carlos_gate never opens a
// sign-in target, whatever its Gate holds.
func (e *Edge) admitSignin(w http.ResponseWriter, r *http.Request, up upstream) bool {
	host := hostOfRequest(r)
	direct := e.signinDirect(r, host, up)
	ob, counted := w.(*countingWriter)
	if direct && counted && !(r.Method == http.MethodPost && r.URL.Path == gate.LoginPath) {
		now := e.signinNow()
		for _, c := range r.Cookies() {
			if c.Name != gate.SigninCookieName {
				continue
			}
			if _, ok := e.signinPass(c.Value, up, now); !ok {
				continue
			}
			cookies, ok := judgeSigninCookies(w, r)
			if !ok {
				return false
			}
			if !gate.StripCookie(r) {
				http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
				return false
			}
			cookies.Strip(r)
			ob.privateNoStore = true
			return true
		}
	}
	writeSigninPage(w, r, http.StatusUnauthorized, host, up, direct)
	return false
}
