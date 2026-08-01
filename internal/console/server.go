// The console's HTTP server: hand-written HTML from Go templates, no
// JavaScript, no build step, no external resources. Auth model: OAuth at
// Keymail is the ONE-TIME sign-up ceremony; returning sign-ins are a
// single-use confirmation link the console delivers into the user's Keymail
// Apps inbox with its stored grant.
package console

import (
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"embed"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

//go:embed templates/*.html
var tmplFS embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"fmtTime": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
}).ParseFS(tmplFS, "templates/*.html"))

const (
	sessionCookie = "carlos_console_session"
	authCookie    = "carlos_console_auth"
	welcomeCookie = "carlos_console_welcome"
	authFlowTTL   = 10 * time.Minute
)

// Config is everything the server reads its world through.
type Config struct {
	Origin     string            // the console's public origin — the OAuth client_id
	Keymail    string            // keymail base URL
	Registry   string            // path to the platform registry DB (read-only here)
	Releases   release.Store     // the deployment bucket
	ReleasePub ed25519.PublicKey // pinned channel-pointer verification key
	// Key signs channel pointers for promote/rollback (CARLOS_RELEASE_KEY).
	// nil is a legal deployment: the console runs read-only, the promotion
	// UI renders disabled, and the mutation handlers refuse with 503.
	Key ed25519.PrivateKey
}

// Server is the console's http.Handler.
type Server struct {
	cfg    Config
	store  *Store
	km     *Keymail
	mux    *http.ServeMux
	secure bool // Secure cookies iff the origin is https
}

// NewServer wires a server over an opened Store, loading (or minting) the
// console's Keymail signing key.
func NewServer(cfg Config, st *Store) (*Server, error) {
	cfg.Origin = strings.TrimSuffix(cfg.Origin, "/")
	km := NewKeymail(cfg.Keymail, cfg.Origin)
	key, err := st.SigningKey()
	if err != nil {
		return nil, err
	}
	km.SetSigningKey(key)
	s := &Server{
		cfg:    cfg,
		store:  st,
		km:     km,
		mux:    http.NewServeMux(),
		secure: strings.HasPrefix(cfg.Origin, "https://"),
	}
	s.mux.HandleFunc("GET /{$}", s.handleHome)
	s.mux.HandleFunc("POST /auth/continue", s.handleContinue)
	s.mux.HandleFunc("GET /auth/signin", s.handleSignin)
	s.mux.HandleFunc("GET /auth/callback", s.handleCallback)
	s.mux.HandleFunc("GET /auth/confirm", s.handleConfirm)
	s.mux.HandleFunc("POST /auth/signout", s.handleSignout)
	s.mux.HandleFunc("GET /apps", s.handleApps)
	s.mux.HandleFunc("POST /apps/new", s.handleNewApp)
	s.mux.HandleFunc("GET /apps/{app}", s.handleApp)
	s.mux.HandleFunc("POST /apps/{app}/promote", s.handlePromote)
	s.mux.HandleFunc("POST /apps/{app}/rollback", s.handleRollback)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// ---- pages ------------------------------------------------------------------

// page is the one bag every template reads from; unused fields are ignored.
type page struct {
	Title   string
	Address string // signed-in address, "" when signed out
	CSRF    string // the session token, double-submitted on the signout POST
	Error   string
	Welcome bool // one-shot "account created" banner

	SubmittedAddr string // interstitial: the address the user typed
	KeymailURL    string // interstitial: link to that address's keymail host

	Msg string // generic message page body

	Flash    string // one-shot success notice (cookie-carried across a redirect)
	FlashErr string // one-shot error notice

	Apps       []appRow      // /apps
	Detail     *AppView      // /apps/{app}
	Versions   []VersionView // /apps/{app}: shipped releases, newest first
	CanPromote bool          // a signing key is configured on this host
}

// appRow is one line of the "your apps" table.
type appRow struct {
	App       string
	Hosts     int
	Instances int
	Statuses  string
	Stable    string
	Canaries  string
}

func (s *Server) render(w http.ResponseWriter, status int, name string, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := templates.ExecuteTemplate(w, name, p); err != nil {
		log.Printf("console: render %s: %v", name, err)
	}
}

func (s *Server) renderMessage(w http.ResponseWriter, r *http.Request, status int, title, msg string) {
	p := s.basePage(r)
	p.Title = title
	p.Msg = msg
	s.render(w, status, "message", p)
}

// basePage fills the fields the layout chrome needs (signed-in address and
// the signout CSRF token).
func (s *Server) basePage(r *http.Request) page {
	addr, raw, ok := s.session(r)
	if !ok {
		return page{}
	}
	return page{Address: addr, CSRF: raw}
}

// ---- session plumbing -------------------------------------------------------

func (s *Server) session(r *http.Request) (address, rawToken string, ok bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return "", "", false
	}
	addr, ok := s.store.SessionAddress(c.Value, time.Now())
	if !ok {
		return "", "", false
	}
	return addr, c.Value, true
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/",
		MaxAge: maxAge, HttpOnly: true, Secure: s.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) {
	s.setCookie(w, name, "", -1)
}

// ---- flash notices ----------------------------------------------------------

const flashCookie = "carlos_console_flash"

// setFlash parks a one-shot notice ("ok" or "err") in a cookie for the page
// after the redirect — no query-string flashes an outsider could spoof into
// a link.
func (s *Server) setFlash(w http.ResponseWriter, kind, msg string) {
	s.setCookie(w, flashCookie, url.QueryEscape(kind+"|"+msg), 300)
}

// takeFlash reads and clears the notice.
func (s *Server) takeFlash(w http.ResponseWriter, r *http.Request) (flash, flashErr string) {
	c, err := r.Cookie(flashCookie)
	if err != nil || c.Value == "" {
		return "", ""
	}
	s.clearCookie(w, flashCookie)
	v, err := url.QueryUnescape(c.Value)
	if err != nil {
		return "", ""
	}
	kind, msg, _ := strings.Cut(v, "|")
	if kind == "err" {
		return "", msg
	}
	return msg, ""
}

// ---- auth handlers ----------------------------------------------------------

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.session(r); ok {
		http.Redirect(w, r, "/apps", http.StatusFound)
		return
	}
	p := page{Title: "Sign in"}
	s.render(w, http.StatusOK, "home", p)
}

// handleContinue is the one button: empty address → the OAuth sign-up
// ceremony; an address → a confirmation link into its Keymail Apps inbox.
// The interstitial renders identically whether or not the address is known,
// and whether or not the send succeeded — the console never confirms an
// account's existence (anti-enumeration).
func (s *Server) handleContinue(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	s.store.PurgeExpired(now) // housekeeping on the write path
	addr := strings.ToLower(strings.TrimSpace(r.FormValue("address")))
	if addr == "" {
		http.Redirect(w, r, "/auth/signin", http.StatusSeeOther)
		return
	}
	if !validAddress(addr) {
		p := page{Title: "Sign in", Error: "That doesn't look like a keymail address — expected something like you@keymail.dev."}
		s.render(w, http.StatusOK, "home", p)
		return
	}
	if tok, _ := s.store.GrantToken(addr); tok != "" {
		if raw, err := s.store.CreateConfirmation(addr, now); err == nil {
			link := s.cfg.Origin + "/auth/confirm?token=" + url.QueryEscape(raw)
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			defer cancel()
			_, err := s.km.SendApp(ctx, tok, addr,
				"Sign in to the CARLOS platform console",
				"Someone (hopefully you) asked to sign in to the CARLOS platform console as "+addr+".\n\n"+
					"This link works once and expires in 15 minutes:\n\n"+link+"\n\n"+
					"If this wasn't you, ignore this message — nothing happens without the link.")
			if err != nil {
				// Best-effort by design: the interstitial shows regardless, so a
				// dead grant (401) or a keymail hiccup reveals nothing here. The
				// interstitial's OAuth fallback is the road back.
				log.Printf("console: confirmation send to %s: %v", addr, err)
			}
		}
	}
	p := page{
		Title:         "Check your Keymail",
		SubmittedAddr: addr,
		KeymailURL:    "https://" + addr[strings.LastIndex(addr, "@")+1:] + "/",
	}
	s.render(w, http.StatusOK, "check", p)
}

func validAddress(a string) bool {
	i := strings.LastIndex(a, "@")
	return i > 0 && i < len(a)-1 && !strings.ContainsAny(a, " \t\r\n")
}

// handleSignin starts the one-time OAuth ceremony: state + PKCE verifier in
// a short-lived cookie, browser off to Keymail's consent page.
func (s *Server) handleSignin(w http.ResponseWriter, r *http.Request) {
	state, err := NewVerifier()
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not start the sign-in flow. Please try again.")
		return
	}
	verifier, err := NewVerifier()
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not start the sign-in flow. Please try again.")
		return
	}
	s.setCookie(w, authCookie, state+"."+verifier, int(authFlowTTL.Seconds()))
	http.Redirect(w, r, s.km.AuthorizeURL(state, ChallengeS256(verifier)), http.StatusSeeOther)
}

// handleCallback finishes the ceremony: verify state, exchange the code
// (with PKCE verifier and the console's sign_pub), and either sign the user
// up (new address) or in. The grant token is stored per user — it is the
// instrument of future confirmation-link sign-ins.
func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		p := page{Title: "Sign in", Error: "Sign-in was cancelled at Keymail (" + e + ")."}
		s.render(w, http.StatusOK, "home", p)
		return
	}
	c, err := r.Cookie(authCookie)
	if err != nil || c.Value == "" {
		s.renderMessage(w, r, http.StatusBadRequest, "Sign-in flow expired",
			"This sign-in attempt is stale or was started elsewhere. Please start again.")
		return
	}
	state, verifier, ok := strings.Cut(c.Value, ".")
	if !ok || state == "" ||
		subtle.ConstantTimeCompare([]byte(state), []byte(q.Get("state"))) != 1 {
		s.renderMessage(w, r, http.StatusBadRequest, "Sign-in flow mismatch",
			"The sign-in response didn't match this browser's sign-in attempt. Please start again.")
		return
	}
	code := q.Get("code")
	if code == "" {
		s.renderMessage(w, r, http.StatusBadRequest, "Sign-in failed", "Keymail sent no authorization code. Please start again.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	address, token, err := s.km.Exchange(ctx, code, verifier)
	if err != nil {
		log.Printf("console: token exchange: %v", err)
		s.renderMessage(w, r, http.StatusBadGateway, "Sign-in failed",
			"Keymail did not accept the sign-in. Please start again.")
		return
	}
	now := time.Now()
	created, err := s.store.EnsureUser(address, now)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not record your account. Please try again.")
		return
	}
	if err := s.store.SetGrantToken(address, token, now); err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not store your sign-in grant. Please try again.")
		return
	}
	raw, err := s.store.CreateSession(address, token, now)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not create your session. Please try again.")
		return
	}
	s.clearCookie(w, authCookie)
	s.setCookie(w, sessionCookie, raw, int(SessionTTL.Seconds()))
	if created {
		s.setCookie(w, welcomeCookie, "1", 300)
	}
	http.Redirect(w, r, "/apps", http.StatusSeeOther)
}

// handleConfirm consumes a returning-sign-in confirmation link. The token is
// burned before the expiry verdict (store.TakeConfirmation), so a link works
// exactly once.
func (s *Server) handleConfirm(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.store.TakeConfirmation(r.URL.Query().Get("token"), time.Now())
	if !ok {
		s.renderMessage(w, r, http.StatusGone, "Link expired",
			"That sign-in link has expired or was already used. Ask for a fresh one from the front page.")
		return
	}
	now := time.Now()
	s.store.EnsureUser(addr, now) // belt and braces; confirmations only exist for known users
	tok, _ := s.store.GrantToken(addr)
	raw, err := s.store.CreateSession(addr, tok, now)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not create your session. Please try again.")
		return
	}
	s.setCookie(w, sessionCookie, raw, int(SessionTTL.Seconds()))
	http.Redirect(w, r, "/apps", http.StatusSeeOther)
}

// handleSignout deletes the console session. The Keymail grant deliberately
// survives — it is how the next sign-in reaches the user; revoking it lives
// in Keymail's own Connected-apps settings.
func (s *Server) handleSignout(w http.ResponseWriter, r *http.Request) {
	_, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	// CSRF: the session token double-submitted as a hidden form field.
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	s.store.DeleteSession(raw)
	s.clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---- app pages --------------------------------------------------------------

func (s *Server) handleApps(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	p := page{Title: "Your apps", Address: addr, CSRF: raw}
	if c, err := r.Cookie(welcomeCookie); err == nil && c.Value == "1" {
		p.Welcome = true
		s.clearCookie(w, welcomeCookie)
	}
	p.Flash, p.FlashErr = s.takeFlash(w, r)
	apps, err := s.store.AppsFor(addr)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read your apps. Please try again.")
		return
	}
	if len(apps) > 0 {
		views, err := Assemble(s.cfg.Registry, s.cfg.Releases, s.cfg.ReleasePub, apps)
		if err != nil {
			log.Printf("console: assemble: %v", err)
			s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read platform state. Please try again.")
			return
		}
		for _, v := range views {
			p.Apps = append(p.Apps, summarize(v))
		}
	}
	s.render(w, http.StatusOK, "apps", p)
}

// ownedApp gates the per-app pages and mutations: session required, and the
// path's app must be owned by the signed-in address — not owned and
// nonexistent look identical (404) on purpose.
func (s *Server) ownedApp(w http.ResponseWriter, r *http.Request) (addr, raw, app string, ok bool) {
	addr, raw, sok := s.session(r)
	if !sok {
		http.Redirect(w, r, "/", http.StatusFound)
		return "", "", "", false
	}
	app = r.PathValue("app")
	apps, err := s.store.AppsFor(addr)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read your apps. Please try again.")
		return "", "", "", false
	}
	for _, a := range apps {
		if a == app {
			return addr, raw, app, true
		}
	}
	s.renderMessage(w, r, http.StatusNotFound, "Not found", "No such app here.")
	return "", "", "", false
}

func (s *Server) handleApp(w http.ResponseWriter, r *http.Request) {
	addr, raw, app, ok := s.ownedApp(w, r)
	if !ok {
		return
	}
	views, err := Assemble(s.cfg.Registry, s.cfg.Releases, s.cfg.ReleasePub, []string{app})
	if err != nil || len(views) != 1 {
		log.Printf("console: assemble %s: %v", app, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read platform state. Please try again.")
		return
	}
	p := page{Title: app, Address: addr, CSRF: raw, Detail: &views[0], CanPromote: s.cfg.Key != nil}
	p.Flash, p.FlashErr = s.takeFlash(w, r)
	versions, err := Versions(s.cfg.Releases, app)
	if err != nil {
		log.Printf("console: versions %s: %v", app, err)
		p.FlashErr = "Could not list this app's releases."
	}
	p.Versions = versions
	s.render(w, http.StatusOK, "app", p)
}

// handleNewApp claims an app name — once, ever. A name is refused when the
// apps table has it, when ANY owner exists for it (CLI-granted apps stay
// claim-proof), or when the release store already holds anything under
// apps/<name>/.
func (s *Server) handleNewApp(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	fail := func(msg string) {
		s.setFlash(w, "err", msg)
		http.Redirect(w, r, "/apps", http.StatusSeeOther)
	}
	name := strings.ToLower(strings.TrimSpace(r.FormValue("name")))
	if !release.ValidApp(name) {
		fail("Invalid app name — lowercase letters, digits, and dashes, starting with a letter.")
		return
	}
	if has, err := s.store.HasApp(name); err != nil {
		fail("Could not check that name. Please try again.")
		return
	} else if has {
		fail("That name is taken.")
		return
	}
	if has, err := s.store.HasOwners(name); err != nil {
		fail("Could not check that name. Please try again.")
		return
	} else if has {
		fail("That name is taken.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if keys, err := s.cfg.Releases.List(ctx, "apps/"+name+"/"); err != nil {
		fail("Could not check the release store. Please try again.")
		return
	} else if len(keys) > 0 {
		fail("That name is taken.")
		return
	}
	created, err := s.store.CreateApp(name, addr, time.Now())
	if err != nil {
		fail("Could not create the app. Please try again.")
		return
	}
	if !created { // lost a claim race after the checks
		fail("That name is taken.")
		return
	}
	if err := s.store.Grant(addr, name); err != nil {
		fail("Created the app, but granting you ownership failed — ask an operator.")
		return
	}
	s.setFlash(w, "ok", "Created app "+name+" — it's yours.")
	http.Redirect(w, r, "/apps/"+url.PathEscape(name), http.StatusSeeOther)
}

// handlePromote points a channel at a shipped version, from the app page.
func (s *Server) handlePromote(w http.ResponseWriter, r *http.Request) {
	_, raw, app, ok := s.ownedApp(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if s.cfg.Key == nil {
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Promotions disabled",
			"No signing key on this host — the console is running read-only.")
		return
	}
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/apps/"+url.PathEscape(app), http.StatusSeeOther)
	}
	channel := strings.TrimSpace(r.FormValue("new_channel"))
	if channel == "" {
		channel = strings.TrimSpace(r.FormValue("channel"))
	}
	if !release.ValidChannel(channel) {
		back("err", "Invalid channel name.")
		return
	}
	version := strings.TrimSpace(r.FormValue("version"))
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if !release.ValidVersion(version) {
		back("err", "Invalid version.")
		return
	}
	if _, err := release.GetManifest(ctx, s.cfg.Releases, app, version); err != nil {
		back("err", "Version "+version+" is not a shipped release of "+app+".")
		return
	}
	if err := release.Promote(ctx, s.cfg.Releases, s.cfg.Key, app, channel, version); err != nil {
		log.Printf("console: promote %s %s -> %s: %v", app, version, channel, err)
		back("err", "Promote failed: "+err.Error())
		return
	}
	msg := "Promoted " + version + " to " + channel + "."
	if release.HoldFor(release.DefaultHolds, channel) > 0 {
		msg += " Adopts after the bake window on each host — rollback never bakes."
	}
	back("ok", msg)
}

// handleRollback swaps a channel back to its previous version.
func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	_, raw, app, ok := s.ownedApp(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if s.cfg.Key == nil {
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Promotions disabled",
			"No signing key on this host — the console is running read-only.")
		return
	}
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/apps/"+url.PathEscape(app), http.StatusSeeOther)
	}
	channel := strings.TrimSpace(r.FormValue("channel"))
	if !release.ValidChannel(channel) {
		back("err", "Invalid channel name.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	cur, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, app, channel)
	if err != nil {
		back("err", "Could not read channel "+channel+".")
		return
	}
	if len(cur.History) == 0 {
		back("err", "Channel "+channel+" has no previous version to roll back to.")
		return
	}
	target := cur.History[0]
	if err := release.Rollback(ctx, s.cfg.Releases, s.cfg.Key, app, channel); err != nil {
		log.Printf("console: rollback %s %s: %v", app, channel, err)
		back("err", "Rollback failed: "+err.Error())
		return
	}
	back("ok", "Rolled back "+channel+" to "+target+".")
}

// summarize folds one AppView into its "your apps" table row.
func summarize(v AppView) appRow {
	row := appRow{App: v.App, Hosts: len(v.Routes)}
	counts := map[string]int{}
	for _, rt := range v.Routes {
		if rt.Kind == "instance" {
			row.Instances++
		}
		counts[rt.Status]++
	}
	statuses := make([]string, 0, len(counts))
	for st := range counts {
		statuses = append(statuses, st)
	}
	sort.Strings(statuses)
	parts := make([]string, 0, len(statuses))
	for _, st := range statuses {
		parts = append(parts, fmt.Sprintf("%d %s", counts[st], st))
	}
	row.Statuses = strings.Join(parts, ", ")
	var canaries []string
	for _, ch := range v.Channels {
		if ch.Err != "" {
			continue
		}
		if ch.Name == "stable" {
			row.Stable = ch.Version
		}
		if strings.HasPrefix(ch.Name, "canary/") {
			canaries = append(canaries, ch.Name+" "+ch.Version)
		}
	}
	row.Canaries = strings.Join(canaries, ", ")
	return row
}
