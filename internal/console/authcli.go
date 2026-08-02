// CLI identity, HTTP half: the endpoints `carlos auth login` speaks to, and
// the two pages a human uses — approve a terminal, and see (or kill) every
// terminal that speaks as them.
//
// WHY THE CONSOLE AND NOT A SECOND KEYMAIL CLIENT. The console is already a
// registered Keymail OAuth client and already the deployment's identity
// authority: it knows who you are, which accounts you belong to, and what
// role you hold in each. Minting a SECOND OAuth client for the CLI would mean
// a second consent screen, a second grant to revoke, a second client_id to
// register per self-hosted deployment — and a CLI that trusts keymail.dev
// directly rather than trusting the console the operator actually runs. So
// the CLI authenticates against the deployment's own console, and the console
// authenticates the human with the Keymail sign-in it already has. One OAuth
// client, one place to revoke, and a self-hoster's CLI trusts their own box.
//
// WHY A TYPED CODE AND NOT A LOCALHOST CALLBACK. The terminal that needs a
// credential is very often an SSH session on a box, a container, or a CI
// shell. A browser-redirect flow assumes the browser can reach a listener on
// the machine running the CLI, which in all three cases it cannot. The typed
// code crosses that gap by hand: it is short enough to retype from a phone,
// and the credential is delivered back over the CLI's own polling channel.
package console

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Rate limits. Deliberately generous for humans and tight for scripts: the
// numbers only have to make brute force and database-stuffing pointless, not
// police normal use.
const (
	cliRateWindow = time.Minute
	// cliStartBurst bounds unauthenticated login starts per client IP. Each
	// start writes a row, so this is the anti-stuffing limit.
	cliStartBurst = 10
	// cliPollBurst is per device code — a polite CLI polls every 2s, so 60 a
	// minute is twice what the honest client needs and nowhere near a spin.
	cliPollBurst = 60
	// cliGuessBurst bounds WRONG typed codes per session. The user code is
	// ~39 bits with a ten-minute life; at 10 guesses a minute it is not
	// findable in that window by any margin that matters.
	cliGuessBurst = 10
	// cliWriteBurst bounds authenticated mutations per address.
	cliWriteBurst = 30
	// cliPollInterval is the wait the console asks the CLI to keep, seconds.
	cliPollInterval = 2
)

// rateLimiter is a fixed-window counter, keyed by whatever the caller thinks
// identifies a client. In-memory and per-process on purpose: the console is
// one process on one box, and reaching for a shared store here would add a
// dependency to buy nothing.
type rateLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string]*rateWindow
}

type rateWindow struct {
	start time.Time
	n     int
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{max: max, window: window, hits: map[string]*rateWindow{}}
}

// allow records one hit and reports whether it is within the window's budget.
func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Cheap sweep so a long-running console does not accumulate a key per IP
	// that ever touched it. Bounded work: only when the map has grown.
	if len(l.hits) > 4096 {
		for k, w := range l.hits {
			if now.Sub(w.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w := l.hits[key]
	if w == nil || now.Sub(w.start) > l.window {
		l.hits[key] = &rateWindow{start: now, n: 1}
		return true
	}
	w.n++
	return w.n <= l.max
}

// cliLimits is the set of limiters the CLI endpoints share, hung off the
// Server so a test gets a fresh set per fixture.
type cliLimits struct {
	start, poll, guess, write *rateLimiter
}

func newCLILimits() *cliLimits {
	return &cliLimits{
		start: newRateLimiter(cliStartBurst, cliRateWindow),
		poll:  newRateLimiter(cliPollBurst, cliRateWindow),
		guess: newRateLimiter(cliGuessBurst, cliRateWindow),
		write: newRateLimiter(cliWriteBurst, cliRateWindow),
	}
}

// registerCLIRoutes wires the CLI-identity surface. Called from NewServer.
func (s *Server) registerCLIRoutes() {
	s.mux.HandleFunc("POST /auth/cli/start", s.handleCLIStart)
	s.mux.HandleFunc("POST /auth/cli/poll", s.handleCLIPoll)
	s.mux.HandleFunc("GET /auth/cli", s.handleCLIApprovePage)
	s.mux.HandleFunc("POST /auth/cli/approve", s.handleCLIApprove)
	s.mux.HandleFunc("GET /auth/cli/tokens", s.handleCLITokens)
	s.mux.HandleFunc("POST /auth/cli/tokens/revoke", s.handleCLITokenRevoke)
	s.mux.HandleFunc("GET /auth/cli/whoami", s.handleCLIWhoami)
	s.mux.HandleFunc("POST /auth/cli/revoke", s.handleCLIRevoke)
	s.mux.HandleFunc("POST /auth/cli/accounts", s.handleCLINewAccount)
}

// clientIP is who the rate limiter counts against. The console runs behind
// the edge, which sets X-Forwarded-For with SetXForwarded — appending the
// real client to whatever arrived — so the LAST element is the edge's own
// view of the peer and the only element not under the client's control.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ---- JSON plumbing ----------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("console: write json: %v", err)
	}
}

func jsonError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// readJSON decodes a CLI request body, insisting on a JSON content type.
//
// That insistence IS the CSRF defence for the unauthenticated endpoints: a
// cross-site HTML form can only send urlencoded, multipart or plain text, so
// a body this accepts cannot have been sent by a page the user merely
// visited. Anything that can set application/json cross-origin has to pass a
// CORS preflight first, and this console answers none.
func readJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.TrimSpace(strings.ToLower(ct)) != "application/json" {
		jsonError(w, http.StatusUnsupportedMediaType, "send a JSON body with Content-Type: application/json")
		return false
	}
	// A login request is a handful of short strings; anything larger is not
	// one of ours.
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed JSON body")
		return false
	}
	return true
}

// bearer pulls the token out of the Authorization header.
func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) < 7 || !strings.EqualFold(h[:7], "bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

// cliUser authenticates a CLI request. Every failure is the same 401 with the
// same body: an expired token, a revoked one and a fabricated one are not
// distinguishable from outside.
func (s *Server) cliUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	addr, ok := s.store.CLITokenAddress(bearer(r), time.Now())
	if !ok {
		jsonError(w, http.StatusUnauthorized, "not signed in — run: carlos auth login -console "+s.cfg.Origin)
		return "", false
	}
	return addr, true
}

// ---- the flow ---------------------------------------------------------------

// cleanLabel bounds and de-fangs what a terminal calls itself. It is rendered
// on the approval page (auto-escaped there) and stored; control characters
// would let a caller scribble on an operator's terminal when it is echoed
// back by the CLI.
func cleanLabel(in string) string {
	var b strings.Builder
	for _, r := range in {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// handleCLIStart opens a login attempt. Unauthenticated by necessity — the
// terminal has no credential yet — which is why it is rate-limited per IP,
// mints nothing but a ten-minute row, and grants nothing until a signed-in
// human approves it.
func (s *Server) handleCLIStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label string `json:"label"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ip := clientIP(r)
	if !s.cli.start.allow(ip, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many login attempts from here — wait a minute and try again")
		return
	}
	userCode, deviceCode, err := s.store.NewCLIAuth(cleanLabel(req.Label), ip, time.Now())
	if err != nil {
		log.Printf("console: cli auth start: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not start the login — try again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_code":                 userCode,
		"device_code":               deviceCode,
		"verification_uri":          s.cfg.Origin + "/auth/cli",
		"verification_uri_complete": s.cfg.Origin + "/auth/cli?code=" + url.QueryEscape(userCode),
		"interval":                  cliPollInterval,
		"expires_in":                int(CLIAuthTTL.Seconds()),
	})
}

// handleCLIPoll is the CLI's waiting room. Every answer is 200 with a status
// word — the CLI is a program, and a status it can switch on beats an HTTP
// code it has to interpret.
func (s *Server) handleCLIPoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// Keyed on the device code, not the IP: two terminals behind one NAT must
	// not throttle each other, and a device code is exactly one flow.
	if !s.cli.poll.allow(hashToken(req.DeviceCode), time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "polling too fast")
		return
	}
	status, token, err := s.store.PollCLIAuth(req.DeviceCode, time.Now())
	if err != nil {
		log.Printf("console: cli auth poll: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not check the login — try again")
		return
	}
	out := map[string]any{"status": status, "interval": cliPollInterval}
	if status == CLIAuthApproved {
		addr, _ := s.store.CLITokenAddress(token, time.Now())
		out["token"] = token
		out["address"] = addr
		out["expires_at"] = time.Now().Add(CLITokenTTL).UTC().Format(time.RFC3339)
		out["console"] = s.cfg.Origin
	}
	writeJSON(w, http.StatusOK, out)
}

// cliPage is the approval and tokens pages' data. It embeds page so the
// shared chrome ("top"/"bottom") keeps working unchanged.
type cliPage struct {
	page
	Code    string
	Console string // this deployment's origin — the -console the CLI needs
	Request *CLIAuthRequest
	Tokens  []CLIToken
	Days    int
}

func (s *Server) renderCLI(w http.ResponseWriter, status int, name string, p cliPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := templates.ExecuteTemplate(w, name, p); err != nil {
		log.Printf("console: render %s: %v", name, err)
	}
}

// handleCLIApprovePage is where the printed link lands. A signed-out visitor
// goes to the front page to sign in and re-opens the link — the code is in
// their terminal, so nothing is lost, and the console never carries a pending
// approval through an authentication it has not finished.
func (s *Server) handleCLIApprovePage(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	p := cliPage{page: page{Title: "Approve a terminal", Address: addr, CSRF: raw},
		Days: int(CLITokenTTL / (24 * time.Hour))}
	p.Code = NormalizeUserCode(r.URL.Query().Get("code"))
	if p.Code != "" {
		req, err := s.store.CLIAuthByUserCode(p.Code, time.Now())
		if err != nil {
			p.Error = "That code has expired or was already used. Run `carlos auth login` again for a fresh one."
		} else {
			p.Request = req
		}
	}
	s.renderCLI(w, http.StatusOK, "cli_approve", p)
}

// handleCLIApprove is the decision. Session-gated and CSRF-checked with the
// double-submitted session token, exactly like every other mutation here: a
// cross-site POST that could approve a terminal would be the whole attack.
func (s *Server) handleCLIApprove(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	code := NormalizeUserCode(r.FormValue("code"))
	deny := r.FormValue("action") == "deny"
	p := cliPage{page: page{Title: "Approve a terminal", Address: addr, CSRF: raw},
		Code: code, Days: int(CLITokenTTL / (24 * time.Hour))}
	now := time.Now()
	var err error
	if deny {
		err = s.store.DenyCLIAuth(code, now)
	} else {
		err = s.store.ApproveCLIAuth(code, addr, now)
	}
	if err != nil {
		// Only WRONG codes are counted: a human who mistypes twice and then
		// gets it right is not an attacker, but a script working through the
		// code space only ever lands here.
		if !s.cli.guess.allow(hashToken(raw), now) {
			s.renderMessage(w, r, http.StatusTooManyRequests, "Too many attempts",
				"Too many bad login codes. Wait a minute, then try again.")
			return
		}
		p.Error = "That code has expired or was already used. Run `carlos auth login` again for a fresh one."
		s.renderCLI(w, http.StatusOK, "cli_approve", p)
		return
	}
	p.Title = "Approved"
	if deny {
		p.Title = "Denied"
	}
	s.renderCLI(w, http.StatusOK, "cli_decided", p)
}

// handleCLITokens lists the signed-in user's own CLI credentials. Per USER,
// not per account: a token is an identity, and it carries whatever accounts
// that identity belongs to — so the person who can kill it is the person it
// speaks as.
func (s *Server) handleCLITokens(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	toks, err := s.store.CLITokens(addr)
	if err != nil {
		log.Printf("console: cli tokens: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read your terminals. Please try again.")
		return
	}
	p := cliPage{page: page{Title: "Command-line access", Address: addr, CSRF: raw},
		Tokens: toks, Console: s.cfg.Origin, Days: int(CLITokenTTL / (24 * time.Hour))}
	p.Flash, p.FlashErr = s.takeFlash(w, r)
	s.renderCLI(w, http.StatusOK, "cli_tokens", p)
}

func (s *Server) handleCLITokenRevoke(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	// Scoped to the signed-in address inside the store call: an id belonging
	// to somebody else simply is not found.
	if err := s.store.RevokeCLIToken(addr, r.FormValue("id")); err != nil {
		s.setFlash(w, "err", "That terminal is already gone.")
	} else {
		s.setFlash(w, "ok", "Revoked — that terminal can no longer act as you.")
	}
	http.Redirect(w, r, "/auth/cli/tokens", http.StatusSeeOther)
}

// handleCLIWhoami answers `carlos auth whoami`: who this token speaks as, and
// until when. It is also the liveness check every verb that acts on the
// token's identity makes before acting.
func (s *Server) handleCLIWhoami(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	out := map[string]any{"address": addr, "console": s.cfg.Origin}
	if toks, err := s.store.CLITokens(addr); err == nil {
		hash := hashToken(bearer(r))
		for _, t := range toks {
			if t.ID == hash {
				out["label"] = t.Label
				out["expires_at"] = t.ExpiresAt.Format(time.RFC3339)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleCLIRevoke is `carlos auth logout`: retire this credential rather than
// merely forgetting it locally.
func (s *Server) handleCLIRevoke(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.cliUser(w, r); !ok {
		return
	}
	if err := s.store.RevokeCLITokenValue(bearer(r)); err != nil {
		log.Printf("console: cli revoke: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not revoke the token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
}

// handleCLINewAccount is the point of the whole feature: `carlos accounts
// create` from a logged-in CLI mints the account THROUGH the console, so the
// human who ran it is its owner from the first instant.
//
// The alternative — the CLI minting straight into the bucket and hoping
// something later notices who owns it — is exactly what produced accounts
// nobody could open in the console. The console already has mintAccount: the
// bucket manifest and the owner membership in one path.
func (s *Server) handleCLINewAccount(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 64 {
		jsonError(w, http.StatusBadRequest, "an account needs a name (up to 64 characters)")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	a, err := s.mintAccount(ctx, name, addr)
	if err != nil {
		log.Printf("console: cli mint account for %s: %v", addr, err)
		jsonError(w, http.StatusBadGateway, "could not create the account: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": a.ID, "sqid": a.Sqid, "name": a.Name, "owner": addr,
		"url": s.cfg.Origin + "/a/" + url.PathEscape(a.Sqid) + "/",
	})
}
