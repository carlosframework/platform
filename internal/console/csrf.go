package console

// The console's CSRF token is double-submitted: every signed-in form carries
// it as a hidden "csrf" field and every state-changing POST checks it against
// the browser's own session. It is derived from the session one way, so the
// token on a page is never the 30-day session itself: a page that leaks (a
// saved copy, a screenshot, a proxy logging HTML) leaks a value that can only
// be checked against the session, never used as one. It is also never the
// sessions table's key, hashToken(raw), so a database read does not yield a
// page's token either way round.
//
// csrfFormOK is the one door every handler checks through, and
// TestNoRawSessionAsCSRF (csrf_scan_test.go) holds the package to that.

import (
	"crypto/subtle"
	"net/http"
)

// csrfDomain separates the CSRF derivation from every other hash of the
// session (hashToken(raw) is the sessions table key).
const csrfDomain = "carlos-console-csrf-v1:"

// csrfToken is the CSRF token for a session. No session, no token: a
// signed-out page renders an empty field, as it always has.
func csrfToken(rawSession string) string {
	if rawSession == "" {
		return ""
	}
	return hashToken(csrfDomain + rawSession)
}

// csrfOK reports whether got is the CSRF token for rawSession, in constant
// time. An empty session or an empty token never matches.
func csrfOK(got, rawSession string) bool {
	if rawSession == "" || got == "" {
		return false
	}
	ok := subtle.ConstantTimeCompare([]byte(got), []byte(csrfToken(rawSession)))
	// TRANSITION(csrf-v1): remove one release after the release that ships
	// the derived token. A form rendered before that deploy carries the raw
	// session; it stays accepted for one release, then this branch goes.
	ok |= subtle.ConstantTimeCompare([]byte(got), []byte(rawSession))
	return ok == 1
}

// csrfFormOK reports whether the request body carries exactly one csrf value
// and it is good for rawSession. The body is parsed the way the handlers'
// own r.FormValue("csrf") checks always parsed it (a no-op when the handler
// already parsed it); a token only in the query string does not count.
func csrfFormOK(r *http.Request, rawSession string) bool {
	_ = r.FormValue("csrf")
	v := r.PostForm["csrf"]
	return len(v) == 1 && csrfOK(v[0], rawSession)
}
