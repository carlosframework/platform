package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// Turning a sign-in gate on and off (#852, spec §4, §4.3, §22). The doors are
// in signin_set_doors.go; what makes a change take effect is the finisher
// (signin_finish.go).
//
// Set commits one row, signin_gates state on, and nothing else: no record,
// no list. It runs in three steps, in this order, and its argument is that
// every fact it judged still holds when the row commits:
//
//  1. Holding no lock: every check once, a fast refusal, and last the
//     password-gate evidence, which makes a new touch when it is missing
//     (signinEvidence). Before it touches, the floor and the claims are
//     judged too, so nobody waits 65 minutes for a refusal known now.
//  2. signinFloorMu, held from here to the end: the channels, boxes, serving
//     set and cap, the change index's continuity and the claims, under one
//     deadline, for the record at one ETag. While it is
//     held no channel can be published below the floor.
//  3. The shape lock exclusive (TryLock, retried for a bounded time), under
//     which no door can change the app: the one record again, at step 2's
//     ETag; the claims again; and in one SQL transaction the pending work,
//     the removals, the app's row and the earlier change, then the write.
//     All of it under one signinSetHoldWithin deadline: past it nothing is
//     committed.
//
// Once the row commits it is protected, and from then on the doors and the
// channel judge keep what set judged.
//
// Clear is owner-only and reads no bucket: the exclusive side and one
// transaction. Neither one's hold function can reach the *Store, whose one
// connection the transaction already has.

var (
	// signinSetWithin is the one deadline of the whole of turning a gate on
	// (Paul's ruling R16), from the door's call to its answer: step 1 with
	// its touch, step 2, every restart and the hold. No step and no restart
	// starts a deadline of its own beyond it; the hold's and each call's are
	// shorter and run inside it.
	signinSetWithin = 20 * time.Second
	// signinSetHoldWithin is the one deadline of step 3's whole hold.
	signinSetHoldWithin = 8 * time.Second
	// signinAuditWithin bounds set's best-effort audit line, written after
	// the commit and the finisher's wake, inside what is left of
	// signinSetWithin.
	signinAuditWithin = 2 * time.Second
	// signinSQLHoldWithin is clear's and the finish's hold, SQL only.
	signinSQLHoldWithin = 5 * time.Second
)

// signinSetStage, when set (tests only), is called on set's goroutine at
// each point named: "reads" (signinFloorMu taken, before step 2's reads),
// "judged" (after them), "hold" (the shape lock taken), "tx" (before the
// transaction opens) and "commit" (every check passed, before the commit).
var signinSetStage func(stage string)

func signinSetAt(stage string) {
	if signinSetStage != nil {
		signinSetStage(stage)
	}
}

// Set's and clear's refusals.
const (
	signinHostMsg          = "a sign-in gate works only at the app's own address, %s. this instance is at %s"                                         // copy: set.host
	signinShapeMsg         = "a sign-in gate needs a single instance on the platform's own boxes, with no fixed address, fleet or copies"             // copy: set.shape
	signinBusyRecordMsg    = "the app's instance is moving, still being seeded or in maintenance. try again when it has finished"                     // copy: set.busy_record
	signinDomainsMsg       = "a domain or path map points at this app. a sign-in gate works only at the app's own address, so remove it first"        // copy: set.domains
	signinDomainsUnreadMsg = "the console could not read every domain. try again in a minute"                                                         // copy: set.domains_unread
	signinConsoleAppMsg    = "the console's own app cannot have a sign-in gate"                                                                       // copy: set.console_app
	signinNotConfiguredMsg = "this deployment is not set up for sign-in gates: the console must be on https and set CONSOLE_RESERVE_PLATFORM_DOMAINS" // copy: set.not_configured
	signinNoKeysMsg        = "the console has no signing key, deployment bucket or mesh key, so it cannot run a sign-in gate"                         // copy: set.no_keys
	signinFinishingMsg     = "the last change to this app's sign-in gate is still finishing. try again in a minute"                                   // copy: set.still_finishing
	signinDemoMsg          = "demo apps cannot have a sign-in gate"                                                                                   // copy: set.demo
	signinDeadlineMsg      = "the console could not finish the checks in time. try again"                                                             // copy: set.deadline
	signinOwnerOnlyMsg     = "only an account owner can turn off a sign-in gate"                                                                      // copy: clear.owner_only
	signinPendingWorkMsg   = "the app has an instance being created, removed or migrated. try again when it has finished"                             // copy: cause.pending
	signinTemporaryMsg     = "the app is temporary, in the trash or being restored. a sign-in gate needs a permanent app"                             // copy: cause.temporary
)

func signinConflict(msg string) *signinRefusal {
	return &signinRefusal{Status: http.StatusConflict, Msg: msg}
}

func signinUnavailable(msg string) *signinRefusal {
	return &signinRefusal{Status: http.StatusServiceUnavailable, Msg: msg}
}

// signinUnread is the 503 for evidence that could not be read, its cause in
// the log and not in the answer.
func signinUnread(sqid, app, what string, err error) *signinRefusal {
	log.Printf("console: sign-in gate %s/%s: %s: %v", sqid, app, what, err) // copy: NEW
	return signinUnavailable(signinDoorUnreadMsg)
}

// signinInTime is ref, or the deadline's own refusal when ctx has ended: a
// read that failed because the time was up says so.
func signinInTime(ctx context.Context, ref *signinRefusal) *signinRefusal {
	if ref != nil && ctx.Err() != nil {
		return signinUnavailable(signinDeadlineMsg)
	}
	return ref
}

// ---- the row -------------------------------------------------------------------

// signinGate is an app's signin_gates row.
type signinGate struct {
	AccountID int64
	App       string
	Host      string // of the record the gate was set on
	State     string // signinOn or signinOff
	Gen       int64
	GID       string
	DoneGen   int64
	Announce  bool // announce_pending
	Cause     string
}

const (
	signinOn  = "on"
	signinOff = "off"
)

// pending reports whether the row's last change has not finished.
func (g signinGate) pending() bool { return g.DoneGen < g.Gen }

const signinGateCols = `account_id, app, host, state, gen, gid, done_gen, announce_pending, cause`

func scanSigninGate(sc interface{ Scan(...any) error }) (signinGate, error) {
	var g signinGate
	err := sc.Scan(&g.AccountID, &g.App, &g.Host, &g.State, &g.Gen, &g.GID, &g.DoneGen, &g.Announce, &g.Cause)
	return g, err
}

// signinGateRow is the app's row, nil when it has none.
func signinGateRow(ctx context.Context, q signinRowQuerier, accountID int64, app string) (*signinGate, error) {
	g, err := scanSigninGate(q.QueryRowContext(ctx, `SELECT `+signinGateCols+` FROM signin_gates WHERE account_id = ? AND app = ?`, accountID, app))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// signinGateLockedTx is signinGateRow as a hold's first statements: a write
// of nothing, which takes SQLite's write lock, then the read. A transaction
// that read first and wrote later would be refused at once, with no busy
// wait, whenever another process (console member) was writing; this one waits
// for it, within ctx and SQLite's 5-second busy wait, and everything it then
// reads stays true until it commits.
func signinGateLockedTx(ctx context.Context, tx *sql.Tx, accountID int64, app string) (*signinGate, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE signin_gates SET gen = gen WHERE account_id = ? AND app = ?`, accountID, app); err != nil {
		return nil, err
	}
	return signinGateRow(ctx, tx, accountID, app)
}

// signinPendingWork reports whether sqid/app has a pending allocation,
// retirement or migration (§4 item 3).
func signinPendingWork(ctx context.Context, q signinRowQuerier, sqid, app string) (bool, error) {
	var p bool
	err := q.QueryRowContext(ctx, `SELECT
  EXISTS (SELECT 1 FROM host_allocations WHERE account = ?1 AND app = ?2 AND state = ?3) OR
  EXISTS (SELECT 1 FROM record_retirements WHERE account = ?1 AND app = ?2 AND state = ?3) OR
  EXISTS (SELECT 1 FROM record_migrations WHERE account = ?1 AND app = ?2 AND state = ?3)`,
		sqid, app, lifetimePending).Scan(&p)
	return p, err
}

// signinPermanentApp reports whether the app's row is there, live, with no
// expiry and not being restored (§4 item 11).
func signinPermanentApp(ctx context.Context, q signinRowQuerier, accountID int64, app string) (bool, error) {
	var p bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE account_id = ? AND app = ?
AND expires_at = 0 AND deleted_at = 0 AND restoring = 0)`, accountID, app).Scan(&p)
	return p, err
}

// signinRecordHost is the one host an app's record must have for a gate to be
// set on it, under this console's apps domain as it is now. Only set asks it.
// For a gate that exists the host is its row's (signinGate.Host): the apps
// domain is configuration, and may have changed since.
func (s *Server) signinRecordHost(sqid, app string) string {
	return app + "." + sqid + "." + strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
}

// ---- set -----------------------------------------------------------------------

// signinSetEvidence is what step 2 judged, and the record it judged it for.
type signinSetEvidence struct {
	etag       string
	continuous bool // the change index since the record's touch
}

// signinSet turns acct/app's gate on for by, an admitted member. A row
// already on is answered as it stands, before anything else and without a
// write (spec §4, "A repeated set"). ctx carries no unit: set is admitted
// here, as one mutating lifetimes unit.
func (s *Server) signinSet(ctx context.Context, acct *Account, app, by string) (gate signinGate, ref *signinRefusal) {
	ctx, cancel := context.WithTimeout(ctx, signinSetWithin)
	defer cancel()
	defer func() { ref = signinInTime(ctx, ref) }()
	row, err := signinGateRow(ctx, s.store.db, acct.ID, app)
	if err != nil {
		return signinGate{}, signinUnread(acct.Sqid, app, "read the gate", err)
	}
	if row != nil && row.State == signinOn {
		return *row, nil
	}
	if s.signinReads() == nil {
		return signinGate{}, signinUnavailable(signinNoKeysMsg)
	}
	u, ok, why := s.lifetimesAdmit(ctx, true)
	if !ok {
		return signinGate{}, signinUnavailable(why)
	}
	defer u.done()
	if u.mode != cutoverOn {
		return signinGate{}, signinConflict(claimSigninUnsupportedMsg) // copy: set.mode
	}
	ctx = context.WithValue(s.recordCtx(ctx, u), admittedUnitKey{}, u)
	for range 2 {
		gate, changed, restart, ref := s.signinSetOnce(ctx, acct, app, by)
		if restart {
			continue
		}
		if changed {
			// The row is committed: wake the finisher first, then the audit
			// line, best-effort and bounded, so neither the answer nor the
			// wake waits on a busy connection past the deadline.
			s.wakeSigninFinish(acct.ID, app)
			signinSetAt("audit")
			s.auditWithin(ctx, acct, app, by, "gate", "set sign-in gate on "+app) // copy: audit.set
		}
		return gate, ref
	}
	return signinGate{}, signinUnavailable(signinChangedMsg)
}

// auditWithin is audit bounded by signinAuditWithin inside ctx: a line
// that cannot be written in time is logged and dropped, as audit's are.
func (s *Server) auditWithin(ctx context.Context, acct *Account, app, addr, action, detail string) {
	actx, cancel := context.WithTimeout(ctx, signinAuditWithin)
	defer cancel()
	if err := s.store.RecordEventContext(actx, acct.ID, app, addr, action, detail, time.Now()); err != nil {
		log.Printf("console: audit %s %s: %v", action, app, err)
	}
}

// signinSetOnce is one run of the three steps. restart says that what step 1
// or 2 judged has changed since, and that nothing was written.
func (s *Server) signinSetOnce(ctx context.Context, acct *Account, app, by string) (gate signinGate, changed, restart bool, ref *signinRefusal) {
	fail := func(ref *signinRefusal) (signinGate, bool, bool, *signinRefusal) {
		return signinGate{}, false, false, ref
	}
	rec, ref := s.signinSetCheck(ctx, acct, app)
	if ref != nil {
		return fail(ref)
	}
	wait, ref := s.signinEvidenceWait(ctx, rec)
	if ref != nil {
		return fail(ref)
	}
	if wait != signinWaitNone {
		ref := s.signinSetPrejudge(ctx, acct.Sqid, app)
		if ref == nil {
			ref = s.signinEvidence(ctx, rec)
		}
		if ref != nil {
			return fail(ref)
		}
	}

	floor := &s.signinShape().floorMu
	if !lockWithin(ctx, floor) {
		return fail(signinUnavailable(signinDeadlineMsg))
	}
	defer floor.Unlock()
	signinSetAt("reads")
	ev, ref := s.signinSetReads(ctx, acct.Sqid, app)
	if ref != nil {
		return fail(ref)
	}
	if !ev.continuous {
		return signinGate{}, false, true, nil // step 1 touches and says so
	}
	signinSetAt("judged")

	hold, unhold, ok := s.retrySigninShapeExclusive(ctx)
	if !ok {
		return fail(signinUnavailable(signinBusyMsg))
	}
	defer unhold()
	signinSetAt("hold")
	hctx, cancel := context.WithTimeout(ctx, signinSetHoldWithin)
	defer cancel()
	gate, changed, restart, ref = s.signinSetHold(hctx, hold, acct, app, by, ev)
	return gate, changed, restart, signinInTime(hctx, ref)
}

// signinSetPrejudge is step 2's judgement made early, under a hold of
// signinFloorMu of its own that ends before any touch.
func (s *Server) signinSetPrejudge(ctx context.Context, sqid, app string) *signinRefusal {
	floor := &s.signinShape().floorMu
	if !lockWithin(ctx, floor) {
		return signinUnavailable(signinDeadlineMsg)
	}
	defer floor.Unlock()
	_, ref := s.signinSetReads(ctx, sqid, app)
	return ref
}

// signinSetCheck is step 1's checks but the evidence, the floor and the
// claims: §4 items 1 to 3, 5 to 7, 11, 13 and 14 and the demo marks. It
// answers the app's one record.
func (s *Server) signinSetCheck(ctx context.Context, acct *Account, app string) (provision.Record, *signinRefusal) {
	none := provision.Record{}
	if len(s.cfg.Key) == 0 {
		return none, signinUnavailable(signinNoKeysMsg)
	}
	if !s.signinStoreAtomic() {
		return none, signinConflict(signinStoreMsg)
	}
	probe := provision.Record{SignIn: s.signinProbe()}
	if _, _, ok := provision.ParseSignInColumn(probe.SignInColumn()); !ok || !s.cfg.ReservePlatformDomains || strings.TrimSpace(s.cfg.AppsDomain) == "" {
		return none, signinConflict(signinNotConfiguredMsg)
	}
	mesh, next, err := edgeproof.LoadKeysStrict(ctx, s.signinReads())
	if err != nil || len(mesh) == 0 {
		log.Printf("console: sign-in gate %s/%s: no readable mesh key: %v", acct.Sqid, app, err) // copy: NEW
		return none, signinUnavailable(signinNoKeysMsg)
	}
	// The key the edge signs vouchers with (the rotation key while one is in
	// flight) must be one MakeVoucher accepts, or every sign-in answers 503.
	if !signin.UsableKey(edgeproof.SigningKey(mesh, next)) {
		log.Printf("console: sign-in gate %s/%s: the mesh signing key is too short to sign vouchers", acct.Sqid, app) // copy: NEW
		return none, signinUnavailable(signinNoKeysMsg)
	}
	control, _, err := s.store.AppFlagsContext(ctx, acct.ID, app)
	if err != nil {
		return none, signinUnread(acct.Sqid, app, "read the app's flags", err)
	}
	if control || slices.Contains(s.consoleHosts(), s.signinRecordHost(acct.Sqid, app)) {
		return none, signinConflict(signinConsoleAppMsg)
	}
	row, err := signinGateRow(ctx, s.store.db, acct.ID, app)
	if err != nil {
		return none, signinUnread(acct.Sqid, app, "read the gate", err)
	}
	if row != nil && row.pending() {
		return none, signinConflict(signinFinishingMsg)
	}
	if ref := s.signinAppRefusal(ctx, acct, app); ref != nil {
		return none, ref
	}
	rec, _, ref := s.signinOneRecord(ctx, acct.Sqid, app)
	if ref != nil {
		return none, ref
	}
	if ref := s.signinRecordRefusal(ctx, rec); ref != nil {
		return none, ref
	}
	return rec, nil
}

// signinAppRefusal is step 1's items 11 and 3: the app permanent, with no
// trash marker in the bucket either, and with no pending work.
func (s *Server) signinAppRefusal(ctx context.Context, acct *Account, app string) *signinRefusal {
	permanent, err := signinPermanentApp(ctx, s.store.db, acct.ID, app)
	if err != nil {
		return signinUnread(acct.Sqid, app, "read the app", err)
	}
	marked, err := release.AppTombstoneExists(ctx, s.signinReads(), acct.Sqid, app)
	if err != nil {
		return signinUnread(acct.Sqid, app, "read the trash marker", err)
	}
	if !permanent || marked {
		return signinConflict(signinTemporaryMsg)
	}
	pending, err := signinPendingWork(ctx, s.store.db, acct.Sqid, app)
	if err != nil {
		return signinUnread(acct.Sqid, app, "read the pending work", err)
	}
	if pending {
		return signinConflict(signinPendingWorkMsg)
	}
	return nil
}

// signinProbe is the signin field this console would write, with a
// generation and gid that only stand in for the real ones: its origin and the
// record's shape are judged with it.
func (s *Server) signinProbe() *provision.SignInGate {
	return &provision.SignInGate{Console: s.cfg.Origin, Gen: 1, GID: strings.Repeat("0", 32)}
}

// signinOneRecord is §4 item 1: the app's one record, at
// <app>.<sqid>.<apps domain>, with its etag, and no other record of either
// family (a tombstone counts as gone). The listing is live.
func (s *Server) signinOneRecord(ctx context.Context, sqid, app string) (provision.Record, string, *signinRefusal) {
	none := provision.Record{}
	host := s.signinRecordHost(sqid, app)
	err := s.signinOnlyRecord(ctx, sqid, app, provision.RecordKey(sqid, app, host))
	alone := !errors.Is(err, errSigninTouchOther)
	if err != nil && alone {
		return none, "", signinUnread(sqid, app, "list the records", err)
	}
	st := s.signinReads()
	obs := observeRecordIn(ctx, st, sqid, app, host)
	switch {
	case obs.Verdict == provision.LifetimeUnreadable || obs.Verdict == provision.LifetimeCorrupt:
		return none, "", signinUnread(sqid, app, "read the record", obs.Err)
	case obs.Present && obs.Verdict == provision.LifetimeValid && obs.Rec != nil && !obs.Rec.Retired:
		if !alone {
			return none, "", signinConflict(signinOneRecordMsg)
		}
		return *obs.Rec, obs.ETag, nil
	case alone:
		return none, "", signinConflict(signinOneRecordMsg) // no record at all
	}
	// Nothing at the app's own address: when its one instance is elsewhere,
	// say where.
	recs, _, skipped, err := listRecordsCompleteIn(ctx, st, sqid, app, 2)
	if err != nil {
		return none, "", signinUnread(sqid, app, "list the records", err)
	}
	if len(recs) == 1 && len(skipped) == 0 && recs[0].Host != host {
		return none, "", signinConflict(fmt.Sprintf(signinHostMsg, host, recs[0].Host))
	}
	return none, "", signinConflict(signinOneRecordMsg)
}

// signinRecordRefusal is what the record itself can refuse: a demo mark, on
// it or on this console's route for its host (§22 item 1), work in flight on
// it, no password, or a shape a sign-in record cannot have (§4 item 2, §4.1).
func (s *Server) signinRecordRefusal(ctx context.Context, rec provision.Record) *signinRefusal {
	demo := rec.Demo != nil
	if !demo {
		var err error
		if demo, err = s.signinDemoRoute(ctx, rec.Host); err != nil {
			return signinUnread(rec.Account, rec.App, "read the route", err)
		}
	}
	switch {
	case demo:
		return signinConflict(signinDemoMsg)
	case rec.Move != nil || rec.Seed.Unfinished() || len(rec.Maintenance) != 0:
		return signinConflict(signinBusyRecordMsg)
	case rec.Gate == "":
		return signinConflict(signinNoPasswordGateMsg)
	}
	rec.SignIn = s.signinProbe()
	if err := provision.CheckSignInShape(rec); err != nil {
		return signinConflict(signinShapeMsg)
	}
	return nil
}

// signinDemoRoute reports whether this console's registry has a demo-marked
// route for host. The registry's read takes no context, so it runs on its
// own goroutine and the wait for it ends with ctx.
func (s *Server) signinDemoRoute(ctx context.Context, host string) (bool, error) {
	if s.cfg.Registry == "" {
		return false, nil
	}
	type answer struct {
		demo bool
		err  error
	}
	out := make(chan answer, 1)
	go func() {
		defer func() { // on its own goroutine, where nothing else would recover it
			if p := recover(); p != nil {
				out <- answer{err: fmt.Errorf("the registry read panicked: %v", p)}
			}
		}()
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			out <- answer{err: err}
			return
		}
		rt, err := reg.Get(host)
		out <- answer{demo: rt != nil && rt.IsDemo(), err: err}
	}()
	select {
	case a := <-out:
		return a.demo, a.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// signinSetReads is step 2's reads under signinFloorMu, which the caller
// holds: the record and its etag, the floor, serving set and cap judged for
// it (§8), the change index's continuity (§4.2) and the claims (item 4), all
// within what is left of signinSetWithin, and each call within signinCallWithin (the
// wrapper, signin_calls.go). A claim read cut short keeps the claims it read,
// so the next set gets further.
func (s *Server) signinSetReads(ctx context.Context, sqid, app string) (signinSetEvidence, *signinRefusal) {
	rec, etag, ref := s.signinOneRecord(ctx, sqid, app)
	if ref != nil {
		return signinSetEvidence{}, signinInTime(ctx, ref)
	}
	if _, ref := s.signinFloorReads(ctx, rec, etag); ref != nil {
		return signinSetEvidence{}, signinInTime(ctx, ref)
	}
	continuous := s.signinIndexContinuous(ctx, rec)
	if ref := s.signinClaimsRefusal(ctx, sqid, app, rec.Host); ref != nil {
		return signinSetEvidence{}, signinInTime(ctx, ref)
	}
	if ctx.Err() != nil {
		return signinSetEvidence{}, signinUnavailable(signinDeadlineMsg)
	}
	return signinSetEvidence{etag: etag, continuous: continuous}, nil
}

// signinClaimsRefusal is §4 item 4, through set's own claim cache, which
// only a holder of signinFloorMu uses, so its mutex is always free: never the
// console's shared one, whose mutex a page can hold across its reads.
func (s *Server) signinClaimsRefusal(ctx context.Context, sqid, app, host string) *signinRefusal {
	claims, unread, err := s.signinShape().claims.ListWithUnread(ctx, s.signinReads())
	if err != nil || len(unread) > 0 {
		log.Printf("console: sign-in gate %s/%s: read the domain claims: unread %v, error %v", sqid, app, unread, err) // copy: NEW
		return signinUnavailable(signinDomainsUnreadMsg)
	}
	for _, c := range claims {
		if signinClaimPointsAt(c, sqid, app, host) {
			return signinConflict(signinDomainsMsg)
		}
	}
	return nil
}

// signinClaimPointsAt reports whether a claim names the app, or whether any
// account's claim routes to its host.
func signinClaimPointsAt(c domains.Claim, sqid, app, host string) bool {
	if c.Account == sqid && c.App == app || normalizeHost(c.Route) == host {
		return true
	}
	for _, to := range c.Paths {
		if normalizeHost(to) == host {
			return true
		}
	}
	return false
}

// signinSetHold is step 3, under the exclusive shape lock and ctx's
// deadline: the record, shape, demo marks and claims again, then what is in
// memory, then the transaction. It makes no touch.
func (s *Server) signinSetHold(ctx context.Context, hold signinHold, acct *Account, app, by string, ev signinSetEvidence) (gate signinGate, changed, restart bool, ref *signinRefusal) {
	fail := func(ref *signinRefusal) (signinGate, bool, bool, *signinRefusal) {
		return signinGate{}, false, false, ref
	}
	if !hold.held() || !hold.exclusive {
		return fail(signinUnread(acct.Sqid, app, "hold the shape lock", errSigninNoHold))
	}
	rec, etag, ref := s.signinOneRecord(ctx, acct.Sqid, app)
	if ref != nil {
		return fail(ref)
	}
	if etag != ev.etag {
		return signinGate{}, false, true, nil
	}
	if ref := s.signinRecordRefusal(ctx, rec); ref != nil {
		return fail(ref)
	}
	if ref := s.signinClaimsRefusal(ctx, acct.Sqid, app, rec.Host); ref != nil {
		return fail(ref)
	}
	gid, err := newSigninGID()
	if err != nil {
		return fail(signinUnread(acct.Sqid, app, "make the gate's id", err))
	}
	in := signinSetTx{accountID: acct.ID, sqid: acct.Sqid, app: app, host: rec.Host, since: rec.GateSince,
		note: s.signinShape().lastRemoval(acct.Sqid, app), onAt: s.lifetimesOnAt(), gid: gid, by: by, now: lifetimesNow()}
	signinSetAt("tx")
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fail(signinUnread(acct.Sqid, app, "open the transaction", err))
	}
	defer tx.Rollback()
	gate, changed, ref, err = signinSetHoldTx(ctx, tx, in)
	if err != nil {
		return fail(signinUnread(acct.Sqid, app, "judge and set the gate", err))
	}
	if ref != nil || !changed {
		return gate, false, false, ref
	}
	signinSetAt("commit")
	if err := tx.Commit(); err != nil {
		return fail(signinUnread(acct.Sqid, app, "commit the gate", err))
	}
	return gate, true, false, nil
}

// signinSetTx is what set's hold judged outside SQL.
type signinSetTx struct {
	accountID       int64
	sqid, app, host string
	since           int64 // the record's gate_since
	note, onAt      time.Time
	gid, by         string
	now             time.Time
}

// signinSetHoldTx is the hold's SQL (spec §4, R13.3): items 3, 9, 10, 11 and
// 13 read, then the conditional write, in the caller's transaction. It takes
// the transaction and no store, so nothing here can wait for the connection
// the transaction holds. changed is false for a refusal and for a row
// another set turned on first; the caller commits only a change.
func signinSetHoldTx(ctx context.Context, tx *sql.Tx, in signinSetTx) (gate signinGate, changed bool, ref *signinRefusal, err error) {
	row, err := signinGateLockedTx(ctx, tx, in.accountID, in.app)
	if err != nil {
		return signinGate{}, false, nil, err
	}
	role, err := signinRoleTx(ctx, tx, in.accountID, in.by)
	if err != nil {
		return signinGate{}, false, nil, err
	}
	if role == "" {
		return signinGate{}, false, signinNotFound, nil
	}
	switch {
	case row != nil && row.State == signinOn:
		return *row, false, nil, nil
	case row != nil && row.pending():
		return signinGate{}, false, signinConflict(signinFinishingMsg), nil
	}
	pending, err := signinPendingWork(ctx, tx, in.sqid, in.app)
	if err != nil {
		return signinGate{}, false, nil, err
	}
	if pending {
		return signinGate{}, false, signinConflict(signinPendingWorkMsg), nil
	}
	permanent, err := signinPermanentApp(ctx, tx, in.accountID, in.app)
	if err != nil {
		return signinGate{}, false, nil, err
	}
	if !permanent {
		return signinGate{}, false, signinConflict(signinTemporaryMsg), nil
	}
	settled, err := signinLatestSettled(ctx, tx, in.sqid, in.app, in.host)
	if err != nil {
		return signinGate{}, false, nil, err
	}
	if wait := signinItem9(in.now, in.since, settled, in.note, in.onAt); wait != signinWaitNone {
		return signinGate{}, false, signinHoldWaitRefusal(wait, in, settled), nil
	}
	gate = signinGate{AccountID: in.accountID, App: in.app, Host: in.host, State: signinOn, Gen: 1, GID: in.gid, Announce: true}
	if row == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, announce_pending, cause, set_by, set_at)
VALUES (?, ?, ?, ?, 1, ?, 0, 1, '', ?, ?)`, in.accountID, in.app, in.host, signinOn, in.gid, in.by, in.now.Unix())
		return gate, err == nil, nil, err
	}
	gate.Gen, gate.DoneGen = row.Gen+1, row.DoneGen
	err = signinMoveGateTx(ctx, tx, *row, gate, in.by, in.now)
	return gate, err == nil, nil, err
}

// signinNotFound is what a person who is no longer a member is told: the
// doors' own 404 (signinGateReply, handleAppSigninGate), which says nothing
// of the app.
var signinNotFound = &signinRefusal{Status: http.StatusNotFound}

// signinRoleTx is by's role in the account inside a hold, "" for none. The
// doors asked before the request's other reads and waits; a member removed or
// demoted meanwhile changes nothing.
func signinRoleTx(ctx context.Context, tx *sql.Tx, accountID int64, by string) (role string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT role FROM memberships WHERE account_id = ? AND address = ?`, accountID, by).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// signinMoveGateTx moves a row from what the transaction read to to: a new
// generation and gid, unannounced and with no cause.
func signinMoveGateTx(ctx context.Context, tx *sql.Tx, from, to signinGate, by string, now time.Time) error {
	res, err := tx.ExecContext(ctx, `UPDATE signin_gates
SET host = ?, state = ?, gen = ?, gid = ?, announce_pending = 1, cause = '', set_by = ?, set_at = ?
WHERE account_id = ? AND app = ? AND gen = ?`, to.Host, to.State, to.Gen, to.GID, by, now.Unix(), from.AccountID, from.App, from.Gen)
	return oneRow(res, err, "signin_gates", fmt.Sprintf("%d/%s", from.AccountID, from.App))
}

// signinHoldWaitRefusal is item 9 failing in the hold: something was removed,
// or the wait broke otherwise, since step 1 passed. No touch is made here (it
// needs the shape lock shared), so a removal moments ago is told when the
// next set can make one, and any other break the wait that set will start.
func signinHoldWaitRefusal(wait signinWait, in signinSetTx, settled int64) *signinRefusal {
	switch wait {
	case signinWaitMode:
		return signinConflict(claimSigninUnsupportedMsg) // copy: set.mode
	case signinWaitPending:
		return signinConflict(signinWaitMsg(signinWaitPendingMsg, in.since))
	}
	if latest, recent := signinTooRecent(in.now, settled, in.note, in.onAt); recent {
		return signinTooRecentRefusal(signinRetryAfter(latest, in.now))
	}
	return signinConflict(signinWaitMsg(signinWaitTemplate(wait), in.now.Unix()))
}

// ---- clear ---------------------------------------------------------------------

// signinClear turns acct/app's gate off for by, whom the door has proved an
// owner. A row already off, or none, is answered as off without a write.
func (s *Server) signinClear(ctx context.Context, acct *Account, app, by string) (signinGate, *signinRefusal) {
	row, err := signinGateRow(ctx, s.store.db, acct.ID, app)
	if err != nil {
		return signinGate{}, signinUnread(acct.Sqid, app, "read the gate", err)
	}
	if row == nil {
		return signinGate{AccountID: acct.ID, App: app, State: signinOff}, nil
	}
	if row.State == signinOff {
		return *row, nil
	}
	gid, err := newSigninGID()
	if err != nil {
		return signinGate{}, signinUnread(acct.Sqid, app, "make the gate's id", err)
	}
	gate, changed, ref := s.signinClearHold(ctx, acct, app, by, gid)
	if changed {
		s.audit(acct, app, by, "gate", "cleared sign-in gate on "+app) // copy: audit.clear
		s.wakeSigninFinish(acct.ID, app)
	}
	return gate, ref
}

// signinClearHold is clear's exclusive hold: one transaction under
// signinSQLHoldWithin.
func (s *Server) signinClearHold(ctx context.Context, acct *Account, app, by, gid string) (gate signinGate, changed bool, ref *signinRefusal) {
	_, unhold, ok := s.retrySigninShapeExclusive(ctx)
	if !ok {
		return signinGate{}, false, signinUnavailable(signinBusyMsg)
	}
	defer unhold()
	hctx, cancel := context.WithTimeout(ctx, signinSQLHoldWithin)
	defer cancel()
	fail := func(what string, err error) (signinGate, bool, *signinRefusal) {
		return signinGate{}, false, signinInTime(hctx, signinUnread(acct.Sqid, app, what, err))
	}
	tx, err := s.store.db.BeginTx(hctx, nil)
	if err != nil {
		return fail("open the transaction", err)
	}
	defer tx.Rollback()
	gate, changed, ref, err = signinClearHoldTx(hctx, tx, acct.ID, app, by, gid, lifetimesNow())
	if err != nil {
		return fail("clear the gate", err)
	}
	if ref != nil || !changed {
		return gate, false, ref
	}
	if err := tx.Commit(); err != nil {
		return fail("commit the clear", err)
	}
	return gate, true, nil
}

// signinClearHoldTx is clear's SQL: by is still an owner, and the row, when
// on, moves to off with a new generation, protected until its finisher is
// done. Like set's, it takes the transaction and no store.
func signinClearHoldTx(ctx context.Context, tx *sql.Tx, accountID int64, app, by, gid string, now time.Time) (gate signinGate, changed bool, ref *signinRefusal, err error) {
	row, err := signinGateLockedTx(ctx, tx, accountID, app)
	if err != nil {
		return signinGate{}, false, nil, err
	}
	role, err := signinRoleTx(ctx, tx, accountID, by)
	switch {
	case err != nil:
		return signinGate{}, false, nil, err
	case role == "":
		return signinGate{}, false, signinNotFound, nil
	case role != RoleOwner:
		return signinGate{}, false, &signinRefusal{Status: http.StatusForbidden, Msg: signinOwnerOnlyMsg}, nil
	case row == nil:
		return signinGate{AccountID: accountID, App: app, State: signinOff}, false, nil, nil
	case row.State == signinOff:
		return *row, false, nil, nil
	}
	gate = *row
	gate.State, gate.Gen, gate.GID, gate.Announce, gate.Cause = signinOff, row.Gen+1, gid, true, ""
	err = signinMoveGateTx(ctx, tx, *row, gate, by, now)
	return gate, err == nil, nil, err
}
