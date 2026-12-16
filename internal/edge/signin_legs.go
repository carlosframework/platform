package edge

// The sign-in gate's edge legs (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §3.2, §3.4, §3.6,
// §9): /.carlos/signin/start, /key and /callback, answered by the edge that
// holds the record host's row by exact key, never by tenant code. Every
// answer here is no-store and no-referrer, and nothing here logs a query.

import (
	"crypto/ecdh"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/signin"
)

const (
	signinStartPath    = signin.LegPrefix + "/start"
	signinKeyPath      = signin.LegPrefix + "/key"
	signinCallbackPath = signin.LegPrefix + "/callback"

	// signinTxLifetime is the tx cookie's life (§3.4): the attempt's.
	signinTxLifetime = signin.AttemptLifetime
	// maxSigninTxLen bounds a tx cookie value read before decoding; a real
	// one is about 250 bytes.
	maxSigninTxLen = 1024
)

// serveSignin is ServeHTTP's sign-in point, after route selection and before
// the demo branch, the regional gate, every hop and the ownership block. It
// acts only when this edge holds host by exact key (servesExactly) and the
// request is not a linked one; otherwise the request goes on, to the
// backhaul or the ownership block, and the box that holds the exact host
// answers it (§9: never a 404 from this box's own lack of a row).
//
// Here: a sign-in target's legs are answered (§3.2, §3.4, §3.6); a demo
// target gets signinDemoGuard (admits nobody); the namespace alias of a
// sign-in target is a closed name (§3): the Sign-in page naming the record
// host, no link, and its legs 404; a leg path on any other exact row is the
// plain 404. It reports whether it answered.
func (e *Edge) serveSignin(w http.ResponseWriter, r *http.Request, host string, up upstream, sel requestSelection) bool {
	if !sel.OK || !e.servesExactly(host) {
		return false
	}
	if _, pinned := linkPinFrom(r.Context()); pinned {
		return false
	}
	leg := signin.IsLegPath(r.URL.Path)
	switch {
	case up.route.SignIn == "":
		if leg {
			signinNotFound(w, r)
		}
		return leg
	case up.route.IsDemo():
		return e.signinDemoGuard(w, r, up, true)
	case up.alias && !up.platformAlias && host != up.route.Host:
		if leg {
			signinNotFound(w, r)
		} else {
			// copy: edge.closed.lede (rendered by gate.WriteSigninPage)
			gate.WriteSigninPage(w, r, http.StatusUnauthorized, gate.SigninPage{Host: host, RecordHost: up.route.Host})
		}
		return true
	case !leg:
		return false
	case !e.signinDirect(r, host, up) || r.Method != http.MethodGet:
		signinNotFound(w, r)
		return true
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	console, _, ok := provision.ParseSignInColumn(up.route.SignIn)
	if !ok {
		log.Printf("edge: signin: %s has an unreadable signin column; no sign-in offered", host)
		writeSigninPage(w, r, http.StatusUnauthorized, host, up, false)
		return true
	}
	switch r.URL.Path {
	case signinStartPath:
		signinRedirect(w, console+"/signin/begin?"+url.Values{"h": {host}, "next": {signin.Next(r.URL.Query().Get("next"))}}.Encode())
	case signinKeyPath:
		e.serveSigninKey(w, r, host, up, console)
	case signinCallbackPath:
		e.serveSigninCallback(w, r, host, up)
	default:
		signinNotFound(w, r)
	}
	return true
}

// signinRedirect answers 303 to loc with no body.
func signinRedirect(w http.ResponseWriter, loc string) {
	w.Header().Set("Location", loc)
	w.WriteHeader(http.StatusSeeOther)
}

// signinTx is the key leg's transaction cookie (§3.4): the visitor's own
// key and state for one attempt, read back only by the callback on the same
// host. It needs no MAC: its contents are the visitor's own.
type signinTx struct {
	SK      string `json:"sk"` // base64url of the P-256 private scalar
	State   string `json:"state"`
	Host    string `json:"h"`
	Attempt string `json:"attempt"`
	Exp     int64  `json:"exp"`
}

// serveSigninKey is the key leg (§3.4): a fresh P-256 pair and state, the
// voucher under the mesh signing key, the tx cookie, and 303 to the
// console's authorize.
func (e *Edge) serveSigninKey(w http.ResponseWriter, r *http.Request, host string, up upstream, console string) {
	attempt := r.URL.Query().Get("attempt")
	if !signin.ValidAttemptID(attempt) {
		writeSigninPage(w, r, http.StatusUnauthorized, host, up, true)
		return
	}
	meshKey := signingKey(e.homes.Load().meshKeys())
	if len(meshKey) == 0 {
		writeSigninUnavailable(w, r, host, up, func() { UnavailableHeader(w, "signin-no-mesh-key", 10) })
		return
	}
	sk, pk, err := signin.NewKeyPair()
	var state, v string
	if err == nil {
		state, err = signin.NewState()
	}
	if err == nil {
		v, err = signin.MakeVoucher(meshKey, attempt, host, pk, state)
	}
	var tx []byte
	if err == nil {
		tx, err = json.Marshal(signinTx{SK: base64.RawURLEncoding.EncodeToString(sk.Bytes()), State: state, Host: host,
			Attempt: attempt, Exp: e.signinNow().Add(signinTxLifetime).Unix()})
	}
	if err != nil {
		log.Printf("edge: signin: key leg on %s: %v", host, err)
		writeSigninUnavailable(w, r, host, up, func() { UnavailableHeader(w, "signin-key-failed", 10) })
		return
	}
	http.SetCookie(w, &http.Cookie{Name: gate.SigninTxCookieName, Value: base64.RawURLEncoding.EncodeToString(tx), Path: "/",
		MaxAge: int(signinTxLifetime / time.Second), HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	signinRedirect(w, console+"/signin/authorize?"+url.Values{"attempt": {attempt}, "h": {host}, "pk": {pk}, "state": {state}, "v": {v}}.Encode())
}

// readSigninTx decodes one tx cookie value, or reports false.
func readSigninTx(value string) (signinTx, *ecdh.PrivateKey, bool) {
	if len(value) > maxSigninTxLen {
		return signinTx{}, nil, false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(value)
	var tx signinTx
	if err != nil || json.Unmarshal(b, &tx) != nil {
		return signinTx{}, nil, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(tx.SK)
	if err != nil {
		return signinTx{}, nil, false
	}
	sk, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return signinTx{}, nil, false
	}
	return tx, sk, true
}

// serveSigninCallback is the callback leg (§3.6): a tx cookie for this host
// and state opens the sealed pass, the pass is verified as admission would
// verify it, and the pass cookie is set on the record host. Any failure gets
// the Sign-in page, 401, with a fresh start link.
func (e *Edge) serveSigninCallback(w http.ResponseWriter, r *http.Request, host string, up upstream) {
	q := r.URL.Query()
	state, sealed := q.Get("state"), q.Get("s")
	now := e.signinNow()
	if signin.ValidState(state) && sealed != "" {
		for _, c := range r.Cookies() {
			if c.Name != gate.SigninTxCookieName {
				continue
			}
			tx, sk, ok := readSigninTx(c.Value)
			if !ok || tx.Exp <= now.Unix() || tx.Host != host || subtle.ConstantTimeCompare([]byte(tx.State), []byte(state)) != 1 {
				continue
			}
			raw, next, err := signin.Open(sk, sealed, tx.Attempt, state, host)
			if err != nil {
				continue
			}
			p, ok := e.signinPass(raw, up, now)
			if !ok || p.EXP <= now.Unix() {
				continue
			}
			http.SetCookie(w, &http.Cookie{Name: gate.SigninCookieName, Value: raw, Path: "/",
				MaxAge: int(p.EXP - now.Unix()), HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			http.SetCookie(w, &http.Cookie{Name: gate.SigninTxCookieName, Value: "", Path: "/",
				MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			log.Printf("edge: signin: %s signed in (sid %s)", host, p.SID)
			signinRedirect(w, signin.Next(next))
			return
		}
	}
	log.Printf("edge: signin: %s refused a callback", host)
	writeSigninPage(w, r, http.StatusUnauthorized, host, up, true)
}
