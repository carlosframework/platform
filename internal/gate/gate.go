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
package gate

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// CookieName is the browser cookie a passed gate sets; stripped from
	// the request before it reaches the app.
	CookieName = "carlos_gate"
	// LoginPath is the form's action on a gated host. Ordinary on every
	// other host and for every other method.
	LoginPath = "/.carlos/gate"
	// Lifetime is how long a cookie stays valid; the expiry is inside the
	// value, so a stolen cookie is bounded even if the browser keeps it.
	Lifetime = 7 * 24 * time.Hour

	bcryptCost  = 10
	minPassword = 8
	maxPassword = 72 // bcrypt's input limit; longer is refused, never truncated
	maxFormBody = 4 << 10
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
// successful POST (303), or the too-many-attempts page (429).
func (g *Gate) Admit(w http.ResponseWriter, r *http.Request, host, hash string) bool {
	if r.Method == http.MethodPost && r.URL.Path == LoginPath {
		g.login(w, r, host, hash)
		return false
	}
	if c, err := r.Cookie(CookieName); err == nil && Verify(c.Value, host, hash, g.now()) {
		stripCookie(r)
		return true
	}
	writePage(w, r, host, http.StatusUnauthorized, "", safeNext(r.URL.RequestURI()))
	return false
}

func (g *Gate) login(w http.ResponseWriter, r *http.Request, host, hash string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBody)
	if err := r.ParseForm(); err != nil {
		writePage(w, r, host, http.StatusUnauthorized, msgWrong, "/")
		return
	}
	next := safeNext(r.PostForm.Get("next"))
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
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// safeNext is the entire open-redirect surface: a path on this host, or "/".
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}

// clientKey is the remote address without its port. A backhauled request's
// address is the sibling edge's, which folds every hop from that edge into
// one bucket — stricter, never looser, and named in the spec (§4.2).
func clientKey(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// stripCookie removes the gate cookie from the request so the app behind
// the curtain never sees it. Other cookies pass through in their order.
func stripCookie(r *http.Request) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c.Name != CookieName {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	if len(parts) > 0 {
		r.Header.Set("Cookie", strings.Join(parts, "; "))
	}
}
