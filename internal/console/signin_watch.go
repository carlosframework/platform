package console

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/signin"
)

// The deploy watch's pass door on a sign-in app (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §7):
// POST /api/cli/apps/{account}/{app}/instances/{host}/signin-pass. A member
// gets a 15-minute pass for the record host, over the CLI's TLS session, so
// `carlos deploy` can read the version it promoted. People only: the gate it
// opens lets in people only (R6), so the registration closes it to every
// service credential and the handler refuses one again.
//
// The order: a host-claim console (§22 item 5) and a service credential
// first; then a console still starting (503); then the family's membership
// and app 404; then the gate, issuable, in the lifetimes mode, on an atomic
// store (else 409 with the cause); then iat, then membership again, so a
// member removed after the first check gets nothing (§6.2's ordering).

// signinWatchLifetime is the watch pass's life: the legacy gate pass's.
const signinWatchLifetime = gatePassLifetime

const (
	signinWatchPendingMsg    = "the sign-in gate on {app} is still switching. try again in a minute"                 // copy: watch.pending
	signinWatchPeopleOnlyMsg = "a sign-in gate lets in people only, so a deploy credential cannot get a pass for it" // copy: watch.people_only
	signinWatchNoGateMsg     = "no sign-in gate is set on {host}"                                                    // copy: NEW (as the legacy door's "no password gate is set on <host>")
	signinWatchAuditMsg      = "issued a 15-minute sign-in pass for {host} to watch a deploy (cli)"                  // copy: audit.watch_pass
)

// handleAPISigninPass mints the watch pass. It answers the legacy gate-pass
// door's JSON shape (pre-flight ruling F12) under the sign-in cookie's name.
func (s *Server) handleAPISigninPass(w http.ResponseWriter, r *http.Request) {
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimSigninUnsupportedMsg)
		return
	}
	p, ok := principalFrom(r.Context())
	if !ok {
		s.cliNotSignedIn(w)
		return
	}
	if p.Kind != PrincipalUser {
		jsonError(w, http.StatusForbidden, signinWatchPeopleOnlyMsg)
		return
	}
	if s.signinStarting() {
		w.Header().Set("Retry-After", "60")
		jsonError(w, http.StatusServiceUnavailable, msgLifetimesStarting)
		return
	}
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	host := r.PathValue("host")
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	g, err := signinGateRow(ctx, s.store.db, acct.ID, app)
	if err != nil {
		log.Printf("console: sign-in pass %s/%s: read the gate: %v", acct.Sqid, app, err) // copy: NEW
		jsonError(w, http.StatusServiceUnavailable, signinDoorUnreadMsg)
		return
	}
	if s.signinWatchRefused(w, g, app, host) {
		return
	}
	signinFlowAt("watch checked")
	// iat, membership and the issuable gate with its stored host, in one
	// transaction holding the write lock: what it read is what is minted.
	// A member removed or a gate cleared before it is seen here; one
	// removed after it is stamped after iat (§6.2).
	iat, issuable, row, sub, err := s.signinWatchDecide(ctx, acct, app, p.Address)
	if err != nil {
		log.Printf("console: sign-in pass %s/%s: %v", acct.Sqid, app, err) // copy: NEW
		jsonError(w, http.StatusServiceUnavailable, signinDoorUnreadMsg)
		return
	}
	if sub == "" {
		http.NotFound(w, r) // the family's answer for a non-member
		return
	}
	if issuable == nil || issuable.Host != host {
		if !s.signinWatchRefused(w, row, app, host) {
			w.Header().Set("Retry-After", "60")
			jsonError(w, http.StatusConflict, strings.ReplaceAll(signinWatchPendingMsg, "{app}", app))
		}
		return
	}
	if s.signinWatchRefused(w, issuable, app, host) {
		return
	}
	g = issuable
	pass, err := s.signinWatchPass(acct, app, sub, *g, iat)
	if err != nil {
		log.Printf("console: sign-in pass %s/%s: %v", acct.Sqid, app, err) // copy: NEW
		jsonError(w, http.StatusServiceUnavailable, signinDoorUnreadMsg)
		return
	}
	s.audit(acct, app, p.Address, "gate-pass", strings.ReplaceAll(signinWatchAuditMsg, "{host}", g.Host))
	writeJSON(w, http.StatusOK, map[string]any{
		"name":    gate.SigninCookieName,
		"value":   pass,
		"expires": time.Unix(iat.Unix(), 0).Add(signinWatchLifetime).UTC().Format(time.RFC3339),
	})
}

// signinWatchRefused answers the 409 for a row that cannot issue, and
// reports whether it did: no gate at this host (none, finished off, or
// another host: the stored host, never rebuilt from the apps domain); then a
// recorded cause, which wins over "still switching"; then still switching;
// then the console's mode and store.
func (s *Server) signinWatchRefused(w http.ResponseWriter, g *signinGate, app, host string) bool {
	switch {
	case g == nil || g.Host != host || g.State == signinOff && !g.pending():
		jsonError(w, http.StatusConflict, strings.ReplaceAll(signinWatchNoGateMsg, "{host}", host))
	case g.Cause != "":
		jsonError(w, http.StatusConflict, g.Cause)
	case g.pending():
		w.Header().Set("Retry-After", "60")
		jsonError(w, http.StatusConflict, strings.ReplaceAll(signinWatchPendingMsg, "{app}", app))
	case !s.lifetimesOn():
		jsonError(w, http.StatusConflict, signinCauseMode)
	case !s.signinStoreAtomic():
		jsonError(w, http.StatusConflict, signinStoreMsg)
	default:
		return false
	}
	return true
}

// signinWatchDecide is the watch door's issuance decision, the pattern of
// authorize's spend: a transaction whose first statement takes the write
// lock, then iat, membership, the gate through the one issuable predicate
// (nil when it cannot issue; row is the row as read, to say why) and the
// subject key. sub is "" for a non-member.
func (s *Server) signinWatchDecide(ctx context.Context, acct *Account, app, address string) (iat time.Time, issuable, row *signinGate, sub string, err error) {
	fail := func(err error) (time.Time, *signinGate, *signinGate, string, error) {
		return time.Time{}, nil, nil, "", err
	}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	if row, err = signinGateLockedTx(ctx, tx, acct.ID, app); err != nil {
		return fail(err)
	}
	iat = signinWallNow()
	role, err := signinRoleTx(ctx, tx, acct.ID, address)
	if err != nil {
		return fail(err)
	}
	if issuable, err = signinIssuableGate(ctx, tx, acct.ID, app); err != nil {
		return fail(err)
	}
	key, err := signinSubjectKeyTx(ctx, tx)
	if err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	if role == "" {
		return iat, issuable, row, "", nil
	}
	if sub, err = signin.Subject(key, acct.Sqid, address); err != nil {
		return fail(err)
	}
	return iat, issuable, row, sub, nil
}

// signinWatchPass mints the pass: the stored record host, the row's gid and
// the subject, all as signinWatchDecide read them, issued at iat for
// signinWatchLifetime.
func (s *Server) signinWatchPass(acct *Account, app, sub string, g signinGate, iat time.Time) (string, error) {
	p, err := signin.NewPass(acct.Sqid, app, g.Host, sub, g.GID, iat)
	if err != nil {
		return "", err
	}
	p.EXP = p.IAT + int64(signinWatchLifetime/time.Second)
	return signin.SignPass(s.cfg.Key, p)
}
