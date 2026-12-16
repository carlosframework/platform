package console

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/signin"
)

// The console half of signing in to a sign-in-gated app (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §3.3, §3.5):
//
//	GET /signin/begin      a signed-in person starts an attempt: the attempt
//	                       token T in the console's own __Host- cookie, then
//	                       to the app's key leg. Writes nothing.
//	GET /signin/authorize  the key leg sends the person back with its voucher;
//	                       a member of the app's account with an issuable gate
//	                       gets a pass, sealed to the key leg's key, at the
//	                       app's callback.
//
// Neither names an app in its path, and both run outside the lifetimes
// admission (signinRoute): they read and write no record, and each says
// for itself what a console still starting answers.
//
// What a visitor is told: the expired page for anything wrong with the
// attempt or the voucher (steps 2, 3 and 8), and after that one neutral page,
// the same bytes for every cause, so nobody learns whether an account or an
// app exists, or whether a gate is on it. The cause goes to the log.

// signinAttemptCookie holds T on the console origin (spec §3.3 step 5).
const signinAttemptCookie = "__Host-carlos_signin_attempt"

const (
	// The neutral refusal (spec §3.5): a 403, byte-identical for every cause.
	signinRefusalTitle = "Can’t open this site"                                       // copy: console.refusal.title
	signinRefusalMsg   = "You’re signed in as {address}, which can’t open this site." // copy: console.refusal
	// Steps 2, 3 and 8: a 400 with no link to the site.
	signinExpiredMsg = "This sign-in link has expired. Go back to the site and sign in again." // copy: console.expired
	// Begin's h is not an app's own address: a 400 with no link.
	signinBadHostMsg = "This sign-in link isn’t valid. Go back to the site and sign in again." // copy: console.begin_bad_host
	// The 400 pages' title. copy: NEW (reuses console.refusal.title's words
	// on the expired and invalid-link pages).
	signinLinkTitle = "Can’t open this site"
	// The audit line of a pass (spec §3.5 step 12), kind signin.
	signinAuditMsg = "signed in to {host} (console, sid {sid})" // copy: audit.signin
)

const (
	signinLegKeyPath      = signin.LegPrefix + "/key"
	signinLegCallbackPath = signin.LegPrefix + "/callback"
	// signinKeysWithin bounds the mesh key read of step 3.
	signinKeysWithin = 5 * time.Second
)

// signinFlowStage, when set (tests only), is called at a named point of a
// door: "authorize checked", after authorize's step 7 and before the
// transaction that spends the attempt; "watch checked", after the watch
// door's checks and before it reads iat.
var signinFlowStage func(stage string)

func signinFlowAt(stage string) {
	if signinFlowStage != nil {
		signinFlowStage(stage)
	}
}

// The three sign-in routes' patterns, as routeDecls registers them.
const (
	signinBeginPattern     = "GET /signin/begin"
	signinAuthorizePattern = "GET /signin/authorize"
)

// signinPassPattern is the watch door's (signin_watch.go). It names the
// instances path segment and writes nothing.
const signinPassPattern = "POST /api/cli/apps/{account}/{app}/instances/{host}/signin-pass"

// signinRoute is the sign-in route the console's mux sends r to, or "" for
// any other request. Every check made before the mux (ServeHTTP's sign-in
// step, the lifetimes admission's exemption, the perf skip) decides by it.
// It matches as http.ServeMux does, so none of them can disagree with the
// router: a path that is not clean routes as its cleaned form (the mux
// redirects it there), each segment is compared unescaped, so an escaped
// character in a literal segment still matches and %2F stays inside its
// segment, a GET pattern also takes HEAD, and a wildcard takes any one
// non-empty segment. TestSigninRouteMatchesTheMux holds it to a real
// ServeMux carrying every declared route. (The console's own mux is reached
// only through registerRoute, so it is not asked.)
func (s *Server) signinRoute(r *http.Request) string {
	return signinRouteOf(r.Method, r.URL.EscapedPath())
}

func signinRouteOf(method, escaped string) string {
	segs, ok := signinPathSegments(escaped)
	if !ok {
		return ""
	}
	switch method {
	case http.MethodGet, http.MethodHead:
		if len(segs) == 2 && segs[0] == "signin" {
			switch segs[1] {
			case "begin":
				return signinBeginPattern
			case "authorize":
				return signinAuthorizePattern
			}
		}
	case http.MethodPost:
		// api cli apps {account} {app} instances {host} signin-pass
		if len(segs) == 8 && segs[0] == "api" && segs[1] == "cli" && segs[2] == "apps" && segs[5] == "instances" &&
			segs[7] == "signin-pass" && signinWild(segs[3]) && signinWild(segs[4]) && signinWild(segs[6]) {
			return signinPassPattern
		}
		// a {sqid} apps {app} signin-gate: the settings form
		if len(segs) == 5 && segs[0] == "a" && segs[2] == "apps" && segs[4] == "signin-gate" && signinWild(segs[1]) && signinWild(segs[3]) {
			return signinFormPattern
		}
	case http.MethodPut, http.MethodDelete:
		// api cli apps {account} {app} signin-gate: set and clear
		if len(segs) == 6 && segs[0] == "api" && segs[1] == "cli" && segs[2] == "apps" && segs[5] == "signin-gate" &&
			signinWild(segs[3]) && signinWild(segs[4]) {
			if method == http.MethodPut {
				return signinSetPattern
			}
			return signinClearPattern
		}
	}
	return ""
}

// signinWild reports whether a decoded segment fills a single wildcard as
// the mux allows: nonempty and not a lone escaped slash.
func signinWild(seg string) bool {
	return seg != "" && seg != "/"
}

// signinPathSegments is escaped as the mux reads it: cleaned (dot segments
// and repeated slashes resolved, a trailing slash kept), split on "/", each
// segment unescaped. ok is false for a path that is not rooted or does not
// unescape.
func signinPathSegments(escaped string) ([]string, bool) {
	if !strings.HasPrefix(escaped, "/") {
		return nil, false
	}
	clean := path.Clean(escaped)
	if strings.HasSuffix(escaped, "/") && clean != "/" {
		clean += "/"
	}
	segs := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	for i, seg := range segs {
		u, err := url.PathUnescape(seg)
		if err != nil {
			return nil, false
		}
		segs[i] = u
	}
	return segs, true
}

// signinLegRoute reports whether r is for begin or authorize, whose every
// answer is no-store and no-referrer, a retired-host redirect included, and
// carries no Server-Timing.
func (s *Server) signinLegRoute(r *http.Request) bool {
	p := s.signinRoute(r)
	return p == signinBeginPattern || p == signinAuthorizePattern
}

// signinFront is ServeHTTP's sign-in step, before the retired-host redirect:
// begin and authorize get their leg headers, and on a host-claim console
// every sign-in route (the legs, the watch, set, clear and the settings form)
// answers 409 (spec §22 item 5) before that redirect and before any door's
// credential dispatch, so a missing bearer and a service credential get the
// same 409 as a person. It reports whether it
// answered.
func (s *Server) signinFront(w http.ResponseWriter, r *http.Request) bool {
	route := s.signinRoute(r)
	if route == signinBeginPattern || route == signinAuthorizePattern {
		signinLegHeaders(w)
	}
	switch {
	case !s.cfg.HostClaim || route == "":
		return false
	case route == signinPassPattern || route == signinSetPattern || route == signinClearPattern:
		jsonError(w, http.StatusConflict, claimSigninUnsupportedMsg)
	default:
		s.renderMessage(w, r, http.StatusConflict, "Refused", claimSigninUnsupportedMsg)
	}
	return true
}

// signinPerfSkip is the console's perf skip: consolePerfSkip's, and the two
// sign-in legs, whose refusals are one page for every cause and whose
// timing must not tell them apart either.
func (s *Server) signinPerfSkip(r *http.Request) bool {
	return consolePerfSkip(r) || s.signinLegRoute(r)
}

// signinStarting reports whether the lifetimes gate governs this console and
// is still starting (unknown or draining): the 503 of spec §3.5 step 1 and §7.
func (s *Server) signinStarting() bool {
	if !s.lifetimesGoverned() {
		return false
	}
	st := s.cutover.current()
	return st == cutoverUnknown || st == cutoverDraining
}

// signinLegHeaders are on every answer of begin and authorize (spec §3).
func signinLegHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
}

// signinToConsoleSignin sends a person with no session to the console's
// sign-in, which brings them back to this exact path and query.
func signinToConsoleSignin(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
}

// signinHostParts is the syntactic check of spec §3.5 step 4(a), which begin
// also makes (§3.3 step 2): h is a normalised DNS host (lower case, no port,
// no trailing dot, no userinfo) that splits under this console's apps domain
// into exactly one label that is a valid app name, and a label shaped as a
// sqid. It reads nothing.
func (s *Server) signinHostParts(h string) (app, label string, ok bool) {
	if !provision.ValidHostShape(h) {
		return "", "", false
	}
	prefix, label, ok := domains.SplitUnderApps(h, strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain)))
	if !ok || strings.Contains(prefix, ".") || !controlname.ValidApp(prefix) || !domains.ValidSqid(label) {
		return "", "", false
	}
	return prefix, label, true
}

// signinAttemptKey reads k_a; nil with no error when the console has none.
func (st *Store) signinAttemptKey(ctx context.Context) ([]byte, error) {
	var key []byte
	err := st.db.QueryRowContext(ctx, `SELECT attempt_key FROM signin_secret WHERE id = 1`).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return key, err
}

// signinSubjectKey reads the subject key, which must exist: a console
// serves only after InitSigninSecret made it.
func (st *Store) signinSubjectKey(ctx context.Context) ([]byte, error) {
	var key []byte
	if err := st.db.QueryRowContext(ctx, `SELECT subject_key FROM signin_secret WHERE id = 1`).Scan(&key); err != nil {
		return nil, err
	}
	return key, nil
}

// signinMemberAccount is the live account whose sqid is sqid, when address
// is a member of it, in one query: nil for no such account and for a
// non-member alike (spec §3.5 steps 4(b) and 5).
func (st *Store) signinMemberAccount(ctx context.Context, sqid, address string) (*Account, error) {
	var a Account
	var created int64
	err := st.db.QueryRowContext(ctx, `SELECT a.id, a.sqid, a.name, a.created_at FROM accounts a
JOIN memberships m ON m.account_id = a.id
WHERE a.sqid = ? AND a.deleted_at = 0 AND m.address = ?`, sqid, address).Scan(&a.ID, &a.Sqid, &a.Name, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	return &a, nil
}

// handleSigninBegin is spec §3.3. It reads no tenant data and writes nothing
// (the session lookup's own last-seen stamp aside).
func (s *Server) handleSigninBegin(w http.ResponseWriter, r *http.Request) {
	signinLegHeaders(w)
	if s.cfg.HostClaim {
		s.renderMessage(w, r, http.StatusConflict, "Refused", claimSigninUnsupportedMsg)
		return
	}
	if _, _, ok := s.session(r); !ok {
		signinToConsoleSignin(w, r)
		return
	}
	q := r.URL.Query()
	h := q.Get("h")
	app, label, ok := s.signinHostParts(h)
	if !ok {
		s.renderMessage(w, r, http.StatusBadRequest, signinLinkTitle, signinBadHostMsg)
		return
	}
	key, err := s.store.signinAttemptKey(r.Context())
	if err != nil || len(key) == 0 {
		log.Printf("console: sign-in begin: no attempt key: %v", err) // copy: NEW
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", signinDoorUnreadMsg)
		return
	}
	a, err := signin.NewAttemptID()
	var tok string
	if err == nil {
		exp := signinWallNow().Add(signin.AttemptLifetime)
		tok, err = signin.SignAttempt(key, signin.Attempt{A: a, Host: h, Next: signin.Next(q.Get("next")), Exp: exp.Unix()})
	}
	if err != nil {
		log.Printf("console: sign-in begin for %s: %v", h, err) // copy: NEW
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", signinDoorUnreadMsg)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: signinAttemptCookie, Value: tok, Path: "/", MaxAge: int(signin.AttemptLifetime / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	// From the parsed components of h, which are h; nothing secret, and no
	// next, in this URL.
	host := app + "." + label + "." + strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	http.Redirect(w, r, (&url.URL{Scheme: "https", Host: host, Path: signinLegKeyPath,
		RawQuery: url.Values{"attempt": {a}}.Encode()}).String(), http.StatusSeeOther)
}

// signinAttemptFrom is step 2: some attempt cookie on the request that
// verifies under k_a, unexpired, for exactly this attempt and h.
func (s *Server) signinAttemptFrom(ctx context.Context, r *http.Request, attempt, h string, now time.Time) (signin.Attempt, bool) {
	key, err := s.store.signinAttemptKey(ctx)
	if err != nil || len(key) == 0 {
		log.Printf("console: sign-in authorize: no attempt key: %v", err) // copy: NEW
		return signin.Attempt{}, false
	}
	for _, c := range r.Cookies() {
		if c.Name != signinAttemptCookie {
			continue
		}
		t, err := signin.OpenAttempt(key, c.Value, now)
		if err != nil || !signinSame(t.A, attempt) || !signinSame(t.Host, h) {
			continue
		}
		return t, true
	}
	return signin.Attempt{}, false
}

// signinVoucherOK is step 3: v verifies over (attempt, h, pk, state) under
// the mesh key, current or next, pk is a P-256 point and state 16 bytes hex.
func (s *Server) signinVoucherOK(ctx context.Context, attempt, h, pk, state, v string) bool {
	if s.cfg.Releases == nil || !signin.ValidState(state) {
		return false
	}
	if _, err := signin.ParsePublicKey(pk); err != nil {
		return false
	}
	kctx, cancel := context.WithTimeout(ctx, signinKeysWithin)
	defer cancel()
	cur, next, err := edgeproof.LoadKeys(kctx, s.cfg.Releases)
	if err != nil {
		log.Printf("console: sign-in authorize: read the mesh key: %v", err) // copy: NEW
		return false
	}
	return signin.VerifyVoucher(cur, next, attempt, h, pk, state, v)
}

// signinIssuableGate is the app's row when it is issuable (spec §5.2, the one
// predicate, signinIssuableSQL), nil otherwise.
func signinIssuableGate(ctx context.Context, q signinRowQuerier, accountID int64, app string) (*signinGate, error) {
	g, err := scanSigninGate(q.QueryRowContext(ctx, `SELECT `+signinGateCols+` FROM signin_gates
WHERE account_id = ? AND app = ? AND `+signinIssuableSQL, accountID, app))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// signinPolicy is step 6's second half: the console runs the lifetimes mode
// now and its store promises atomic conditional writes. "" when both hold.
func (s *Server) signinPolicy() string {
	switch {
	case !s.lifetimesOn():
		return "the console is not in the lifetimes mode"
	case !s.signinStoreAtomic():
		return "the store promises no atomic conditional write"
	}
	return ""
}

// signinNeutral is the one refusal page for addr (spec §3.5), its cause logged.
func (s *Server) signinNeutral(w http.ResponseWriter, r *http.Request, addr, h, why string) {
	log.Printf("console: sign-in to %s refused for %s: %s", h, addr, why) // copy: NEW
	s.renderMessage(w, r, http.StatusForbidden, signinRefusalTitle, strings.ReplaceAll(signinRefusalMsg, "{address}", addr))
}

func (s *Server) signinExpired(w http.ResponseWriter, r *http.Request) {
	s.renderMessage(w, r, http.StatusBadRequest, signinLinkTitle, signinExpiredMsg)
}

// handleSigninAuthorize is spec §3.5, steps in order.
func (s *Server) handleSigninAuthorize(w http.ResponseWriter, r *http.Request) {
	signinLegHeaders(w)
	if s.cfg.HostClaim {
		s.renderMessage(w, r, http.StatusConflict, "Refused", claimSigninUnsupportedMsg)
		return
	}
	// 1. Session, then a console still starting: before anything about the
	// app, and before the attempt is spent.
	addr, _, ok := s.session(r)
	if !ok {
		signinToConsoleSignin(w, r)
		return
	}
	if s.signinStarting() {
		w.Header().Set("Retry-After", "60")
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", msgLifetimesStarting)
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	attempt, h, pk, state, v := q.Get("attempt"), q.Get("h"), q.Get("pk"), q.Get("state"), q.Get("v")
	// 2. The attempt, and 3. the voucher and key.
	t, ok := s.signinAttemptFrom(ctx, r, attempt, h, signinWallNow())
	if !ok || !s.signinVoucherOK(ctx, attempt, h, pk, state, v) {
		s.signinExpired(w, r)
		return
	}
	refuse := func(why string) { s.signinNeutral(w, r, addr, h, why) }
	// 4. Destination, part 1: the syntax, then the account by its sqid,
	// read directly; no namespace name is resolved.
	app, sqid, ok := s.signinHostParts(h)
	if !ok {
		refuse("not an app's own address")
		return
	}
	// 5. Membership, in the same one query: a missing account and a
	// non-member do the same work and get the same page. Operators and
	// delegations do not count.
	acct, err := s.store.signinMemberAccount(ctx, sqid, addr)
	if err != nil || acct == nil {
		refuse("not a member of a live account " + sqid + signinErrSuffix(err))
		return
	}
	// 6. Policy, and 7. destination, part 2: h is the host the gate was set
	// on, as stored, never rebuilt from the apps domain.
	g, err := signinIssuableGate(ctx, s.store.db, acct.ID, app)
	if err != nil || g == nil {
		refuse("the gate on " + sqid + "/" + app + " is not issuable" + signinErrSuffix(err))
		return
	}
	if why := s.signinPolicy(); why != "" {
		refuse(why)
		return
	}
	if g.Host != h {
		refuse("the gate is at " + g.Host)
		return
	}
	signinFlowAt("authorize checked")
	// 8 and 9, one transaction: the attempt spent, then iat, then the final
	// membership check, with the gate read again.
	iat, gid, sub, why, err := s.signinSpend(ctx, attempt, t.Exp, acct, app, addr, g.Host)
	switch {
	case errors.Is(err, errSigninAttemptSpent):
		s.signinExpired(w, r)
		return
	case err != nil:
		log.Printf("console: sign-in to %s for %s: %v", h, addr, err) // copy: NEW
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", signinDoorUnreadMsg)
		return
	case why != "":
		refuse(why)
		return
	}
	// 10. Mint, for the stored record host and the row's gid; 11. seal it,
	// with T's next, to the key leg's pk, bound to this attempt, state and
	// host.
	p, err := signin.NewPass(acct.Sqid, app, g.Host, sub, gid, iat)
	var raw, sealed string
	if err == nil {
		raw, err = signin.SignPass(s.cfg.Key, p)
	}
	if err == nil {
		sealed, err = signin.Seal(pk, attempt, state, g.Host, raw, t.Next)
	}
	if err != nil {
		log.Printf("console: sign-in to %s for %s: mint: %v", h, addr, err) // copy: NEW
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", signinDoorUnreadMsg)
		return
	}
	// 12. Audit, best effort.
	s.audit(acct, app, addr, "signin", strings.NewReplacer("{host}", g.Host, "{sid}", p.SID).Replace(signinAuditMsg))
	// 13. The callback, from the stored host and the verified state only.
	http.Redirect(w, r, (&url.URL{Scheme: "https", Host: g.Host, Path: signinLegCallbackPath,
		RawQuery: url.Values{"s": {sealed}, "state": {state}}.Encode()}).String(), http.StatusSeeOther)
}

func signinErrSuffix(err error) string {
	if err == nil {
		return ""
	}
	return " (" + err.Error() + ")"
}

// errSigninAttemptSpent is step 8's primary-key conflict, or an attempt that
// expired before its spend: the expired 400 either way.
var errSigninAttemptSpent = errors.New("console: sign-in attempt already spent")

// signinSpend is spec §3.5 steps 8 and 9 in one transaction whose first
// statement is the write, so it holds SQLite's write lock from the start: a
// membership delete cannot commit between the iat read and the final check,
// and one that commits after it is stamped after it (§6.2). The attempt is
// spent from the INSERT, whatever follows: a refusal after it still commits.
// why is the neutral refusal's cause; gid and sub are the pass's.
func (s *Server) signinSpend(ctx context.Context, attempt string, exp int64, acct *Account, app, addr, host string) (iat time.Time, gid, sub, why string, err error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, "", "", "", err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO signin_attempts_used (attempt, expires) VALUES (?, ?) ON CONFLICT (attempt) DO NOTHING`, attempt, exp)
	if err != nil {
		return time.Time{}, "", "", "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		if err == nil {
			err = errSigninAttemptSpent
		}
		return time.Time{}, "", "", "", err
	}
	iat = signinWallNow()
	// T's expiry again, under the write lock: a replay that passed step 2
	// while the attempt was live can reach here after the sweep deleted the
	// spent row, and its INSERT then succeeds. Rolled back, it spends
	// nothing, and it mints nothing.
	if iat.Unix() >= exp {
		return time.Time{}, "", "", "", errSigninAttemptSpent
	}
	role, err := signinRoleTx(ctx, tx, acct.ID, addr)
	if err != nil {
		return time.Time{}, "", "", "", err
	}
	g, err := signinIssuableGate(ctx, tx, acct.ID, app)
	if err != nil {
		return time.Time{}, "", "", "", err
	}
	key, err := signinSubjectKeyTx(ctx, tx)
	if err != nil {
		return time.Time{}, "", "", "", err
	}
	switch {
	case role == "":
		why = "no longer a member of " + acct.Sqid
	case g == nil || g.Host != host:
		why = "the gate on " + acct.Sqid + "/" + app + " changed"
	case len(key) == 0:
		why = "the console has no subject key"
	default:
		// The address exactly as the memberships row stores it: the query
		// matched it byte for byte.
		sub, err = signin.Subject(key, acct.Sqid, addr)
		if err != nil {
			return time.Time{}, "", "", "", err
		}
		gid = g.GID
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, "", "", "", err
	}
	return iat, gid, sub, why, nil
}

// signinSame compares two strings in constant time.
func signinSame(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
