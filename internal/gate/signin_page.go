package gate

import (
	_ "embed"
	"html/template"
	"log"
	"net/http"
)

// The sign-in gate's pages (spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §3.8, §9): the
// Sign-in page in its variants and the 400 for an unreadable sign-in cookie.
// The login.html family: no product name, no logo. The edge decides which
// variant a request gets; this file only renders it.

//go:embed signin.html
var signinHTML string

var signinTmpl = template.Must(template.New("signin").Funcs(cardFuncs).Parse(signinHTML))

// SigninPage is one Sign-in page. Host is the request host the page names.
// Start, when set, is the Sign in link (/.carlos/signin/start?next=...),
// given only where the edge's Direct rule offers it (§9). RecordHost, on a
// closed name (§3), is the record host the page names as plain text, never
// as a link; Start is then ignored. Unavailable is the 503 variant (the key
// leg on an edge with no mesh key, §3.4).
type SigninPage struct {
	Host        string
	RecordHost  string
	Start       string
	Unavailable bool
}

type signinData struct {
	SigninPage
	Unreadable bool
}

// WriteSigninPage renders p at status: no-store, no-referrer, noindex. HEAD
// gets the headers and no body.
func WriteSigninPage(w http.ResponseWriter, r *http.Request, status int, p SigninPage) {
	if p.RecordHost != "" {
		p.Start = ""
	}
	writeSignin(w, r, status, signinData{SigninPage: p})
}

// WriteSigninUnavailable renders the 503 variant of p under the same
// headers. writeHeader writes the status line: the edge's one 503 helper,
// which adds Retry-After and names the answering site.
func WriteSigninUnavailable(w http.ResponseWriter, r *http.Request, p SigninPage, writeHeader func()) {
	p.Unavailable = true
	signinHeaders(w)
	writeHeader()
	renderSignin(w, r, signinData{SigninPage: p})
}

// WriteUnreadableSigninCookie is the 400 for a request whose Cookie header
// names a sign-in cookie net/http could not read (SigninCookies.Readable false).
// No link.
func WriteUnreadableSigninCookie(w http.ResponseWriter, r *http.Request) {
	writeSignin(w, r, http.StatusBadRequest, signinData{Unreadable: true})
}

func writeSignin(w http.ResponseWriter, r *http.Request, status int, d signinData) {
	signinHeaders(w)
	w.WriteHeader(status)
	renderSignin(w, r, d)
}

func signinHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Content-Type", "text/html; charset=utf-8")
}

func renderSignin(w http.ResponseWriter, r *http.Request, d signinData) {
	if r.Method == http.MethodHead {
		return
	}
	if err := signinTmpl.Execute(w, d); err != nil {
		log.Printf("gate: render sign-in page for %s: %v", d.Host, err)
	}
}
