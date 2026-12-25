package console

// The session door's passkey gate (interactive passkey gate spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md §7.2):
// on an app whose policy asks for it, the door holds the CLI's connection
// until the session's approval is ready, re-checks the authority it was
// asked under, and spends the approval in the transaction that re-checks it.
// Only then does the existing admission run (admitSession).
//
// The invariants this file holds:
//
//   - the approval lives and dies with this one connection: its id never
//     leaves this goroutine, the CLI's going cancels it, and so does a CLI
//     that falls silent (the reader's KeepaliveLost deadline, refreshed on
//     every frame from the start of the wait to the end of the session);
//   - one reader for the connection's life: the reader started here is
//     handed to awaitBox and then the splice (sess.cliLeg);
//   - nothing reads a row as approved but ready, and a ready row admits a
//     session only through ConsumeApproval, in one transaction with the
//     re-read of the credential, the membership, the app's lifetime and the
//     policy (step 7);
//   - every wait ends with the wake registration dropped.

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// Activity actions of the door's approvals (spec §8). The cancelled action
// is the policy door's (auditActionApprovalCancelled).
const (
	auditActionApprovalRequested = "interactive-approval-requested"
	auditActionApprovalExpired   = "interactive-approval-expired"
)

// approvalPollEvery is the door's backstop re-read of its approval and the
// policy, beside the in-process wake (§7.2 step 6).
const approvalPollEvery = 2 * time.Second

// approvalPoll is how often this hub's doors re-read a waiting approval.
func (h *interactiveHub) approvalPoll() time.Duration {
	if h.approvalPollFor > 0 {
		return h.approvalPollFor
	}
	return approvalPollEvery
}

// doorPolicy is §7.2 step 2: the app's lifetime and the interactive policy
// in force for it now. A failed read is the End to refuse with.
func (s *Server) doorPolicy(ctx context.Context, d interactiveDoor) (string, InteractivePolicy, *interactive.End) {
	life, trashed, err := s.store.AppLifetime(ctx, d.acct.ID, d.app)
	if err == nil && trashed {
		err = errAppLifetimeNone
	}
	var pol InteractivePolicy
	if err == nil {
		pol, err = s.store.InteractivePolicyOf(ctx, life)
	}
	if err != nil {
		log.Printf("console: api interactive %s/%s: the session policy: %v", d.acct.Sqid, d.app, err)
		return "", InteractivePolicy{}, &interactive.End{Detail: interactiveFailedMsg}
	}
	return life, pol, nil
}

// approvalRefusal is a refusal End of the passkey gate: code, and the
// sentence the CLI prints.
func approvalRefusal(code, detail string) *interactive.End {
	return &interactive.End{Refused: code, Detail: detail}
}

// gateSession is §7.2 steps 3 to 7 for a session on an app whose policy
// asks for a passkey approval (d.policy). sess has its id, argv, version and
// incarnation as the door resolved them. It returns the approval it spent
// (nil when the gate was turned off during the wait, so none was needed),
// the record as step 7 re-read it, and the policy in force at that re-read.
// A non-nil End means the session does not open: a refusal (Reason empty,
// for refuseSession), or the CLI gone (Reason EndCancelled: nothing to say,
// and no refused row). The CLI's one reader starts here and is left on
// sess.cliLeg for awaitBox; stop ends it.
func (s *Server) gateSession(ctx context.Context, ws *websocket.Conn, d interactiveDoor, sess *hubSession, stop <-chan struct{}) (*SessionApproval, *provision.Record, InteractivePolicy, *interactive.End) {
	h := s.interactive
	a, end := s.openApproval(ctx, ws, d, sess)
	if end != nil {
		return nil, nil, InteractivePolicy{}, end
	}
	w := &approvalWaiter{s: s, ws: ws, d: d, sess: sess, a: a, wake: h.wake.register(a.IDHash)}
	defer h.wake.drop(a.IDHash)
	// The one reader (§7.2 step 6), with the KeepaliveLost read deadline
	// from here to the end of the session.
	sess.cliLeg = readCLI(ws, h.aliveLost(), stop)
	w.leg = sess.cliLeg
	// The approval's authority dies with its connection, ready included:
	// the re-check runs under a context the reader's end cancels, the
	// consume's transaction checks the connection before it commits, and
	// the connection is checked again after it.
	lctx, cancelLeg := context.WithCancel(ctx)
	defer cancelLeg()
	go func() {
		select {
		case <-sess.cliLeg.gone:
			cancelLeg()
		case <-lctx.Done():
		}
	}()
	goneRefusal := func() *interactive.End {
		w.cancel(ctx, approvalCancelGone, auditSessionCancelGone)
		return &interactive.End{Reason: interactive.EndCancelled}
	}
	for {
		row, end := w.wait(ctx)
		if end != nil {
			return nil, nil, InteractivePolicy{}, end
		}
		if legGone(sess.cliLeg) {
			return nil, nil, InteractivePolicy{}, goneRefusal()
		}
		if h.beforeRecheck != nil {
			h.beforeRecheck(a.IDHash, sess.cliLeg)
		}
		// The re-check's reads are a read step of their own (PF-4), as the
		// door's were in the request's unit: its record read is judged,
		// and the wait before it held no unit.
		var rc recheck
		if err := s.lifetimesStep(lctx, false, func(sctx context.Context) error {
			rc = s.recheckApproval(sctx, d, sess, row)
			return nil
		}); err != nil {
			log.Printf("console: api interactive %s/%s/%s: re-check: %v", d.acct.Sqid, d.app, d.host, err)
			rc = recheck{end: &interactive.End{Detail: interactiveFailedMsg}}
		}
		if rc.gone || legGone(sess.cliLeg) {
			// The CLI went during the re-check: nothing is admitted. A
			// consume that committed before it went leaves the row used,
			// spent on a session that never opens; its activity row says
			// so, as cancelling a live one would.
			if rc.spent(row) {
				s.auditGoneAfterApproval(d, row)
				return nil, nil, InteractivePolicy{}, &interactive.End{Reason: interactive.EndCancelled}
			}
			return nil, nil, InteractivePolicy{}, goneRefusal()
		}
		switch {
		case rc.end != nil:
			if row != nil {
				w.cancel(ctx, approvalCancelRevoked, auditSessionCancelRevoked)
			}
			return nil, nil, InteractivePolicy{}, rc.end
		case rc.ownerStage:
			// Owner approval was turned on while it waited, and this
			// approval has no owner's yet: back to owner-pending (§7.2 step
			// 7), and the CLI is told again.
			if err := s.store.MoveApproval(ctx, a.IDHash, []string{approvalReady}, approvalOwnerPending, time.Now()); err != nil {
				log.Printf("console: api interactive %s/%s/%s: back to owner approval: %v", d.acct.Sqid, d.app, d.host, err)
				w.cancel(ctx, approvalCancelRevoked, auditSessionCancelRevoked)
				return nil, nil, InteractivePolicy{}, approvalRefusal(interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedSettings, d.app))
			}
			w.ownerSent = false
			continue
		case rc.moot:
			// The gate was turned off at the re-check: the approval is not
			// needed, and the session opens as a passkey-off one.
			w.cancel(ctx, approvalCancelMoot, auditSessionCancelMoot)
			return nil, rc.rec, rc.pol, nil
		}
		if row != nil {
			sess.approval = row
		}
		sess.argv, sess.version = rc.argv, rc.version
		if h.afterGate != nil {
			h.afterGate(a.IDHash, sess.cliLeg)
		}
		return row, rc.rec, rc.pol, nil
	}
}

// openApproval is §7.2 steps 3 to 6 up to the wait: the old-CLI refusal,
// the owner count, the pending cap, the row, the CLI's Status and the
// requested row. The approval is returned as stored.
func (s *Server) openApproval(ctx context.Context, ws *websocket.Conn, d interactiveDoor, sess *hubSession) (*SessionApproval, *interactive.End) {
	if !d.approve {
		return nil, approvalRefusal(interactive.RefusedApprovalNeeded, fmt.Sprintf(copyIxApprovalNeeded, d.app, d.app))
	}
	if d.policy.OwnerApproval {
		owners, err := ownersQ(ctx, s.store.db, d.acct.ID)
		if err != nil {
			log.Printf("console: api interactive %s/%s: count owners: %v", d.acct.Sqid, d.app, err)
			return nil, &interactive.End{Detail: interactiveFailedMsg}
		}
		if owners < 2 {
			return nil, approvalRefusal(interactive.RefusedApprovalUnavailable, fmt.Sprintf(copyIxApprovalOneOwner, d.app))
		}
	}
	if s.km == nil {
		return nil, approvalRefusal(interactive.RefusedApprovalUnavailable, copyIxApprovalNoKeymail)
	}
	now := time.Now()
	id, code, err := s.store.NewSessionApproval(ctx, SessionApproval{Kind: approvalKindSession, AccountID: d.acct.ID,
		App: d.app, Lifetime: d.lifetime, Host: d.host, Process: sess.open.Process, Argv: sess.argv, Version: sess.version,
		Requester: d.by, CLITokenHash: hashToken(d.bearer), ClientIP: d.clientIP, ConsoleBoot: s.bootID}, now)
	switch {
	case errors.Is(err, errApprovalCap):
		return nil, approvalRefusal(interactive.RefusedApprovalLimit, copyIxApprovalLimit)
	case errors.Is(err, errApprovalAppGone):
		return nil, approvalRefusal(interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedInstance, d.host))
	case err != nil:
		log.Printf("console: api interactive %s/%s/%s: new approval: %v", d.acct.Sqid, d.app, d.host, err)
		return nil, &interactive.End{Detail: interactiveFailedMsg}
	}
	a, err := s.store.ApprovalByID(ctx, id)
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: read the new approval: %v", d.acct.Sqid, d.app, d.host, err)
		_ = s.store.CancelApproval(ctx, hashToken(id), approvalCancelGone, time.Now())
		return nil, &interactive.End{Detail: interactiveFailedMsg}
	}
	s.auditApproval(a, d.by, auditActionApprovalRequested, fmt.Sprintf(auditSessionRequested, d.host, strings.Join(sess.argv, " "), code))
	if err := sendSessionJSON(ws, interactive.KindStatus, approvalStatus(s, interactive.StateApproval, a)); err != nil {
		w := &approvalWaiter{s: s, d: d, sess: sess, a: a}
		w.cancel(ctx, approvalCancelGone, auditSessionCancelGone)
		return nil, &interactive.End{Reason: interactive.EndCancelled}
	}
	return a, nil
}

// approvalStatus is the Status frame of an approval wait: the approve
// page's link, the code and the expiry.
func approvalStatus(s *Server, state string, a *SessionApproval) interactive.Status {
	return interactive.Status{State: state, URL: s.approveURL(a.UserCode), Code: a.UserCode, Expires: a.ExpiresAt.UTC()}
}

// readCLI starts the CLI connection's one reader. gone closes when Receive
// fails (the connection is done), and stop ends it. lost, when not 0, is the
// read deadline from now, refreshed after every frame; at 0 the connection
// has no read deadline until the splice sets one (the passkey-off wait, as
// it always was).
//
// Until the box is spliced in (leg.spliced), the reader never blocks on a
// consumer: a keepalive is offered on alive (room for one; a second while
// one waits is dropped, and the waiter answers the one), and any other frame
// is dropped, as the waits always dropped it. So, whatever the door is doing
// (waiting, re-checking, consuming, admitting), the reader goes on reading
// and closes gone as soon as the connection closes or its deadline passes:
// an approval's authority dies with its connection, enforced here, in one
// place (passkey gate spec §7.2 step 6). Once spliced, each frame goes to
// in, synchronously, as the splice has always taken them.
func readCLI(ws *websocket.Conn, lost time.Duration, stop <-chan struct{}) *cliLeg {
	frames := make(chan ixFrame)
	alive := make(chan struct{}, 1)
	gone := make(chan struct{})
	leg := &cliLeg{in: frames, alive: alive, gone: gone, lost: new(atomic.Int64), spliced: new(atomic.Bool)}
	if lost > 0 {
		leg.lost.Store(int64(lost))
		_ = ws.SetReadDeadline(time.Now().Add(lost))
	}
	go func() {
		defer close(gone)
		for {
			kind, payload, err := interactive.Receive(ws)
			if err != nil {
				return
			}
			if d := leg.lost.Load(); d > 0 {
				_ = ws.SetReadDeadline(time.Now().Add(time.Duration(d)))
			}
			if !leg.spliced.Load() {
				if kind == interactive.KindAlive {
					select {
					case alive <- struct{}{}:
					default:
					}
				}
				continue
			}
			select {
			case frames <- ixFrame{kind: kind, payload: payload}:
			case <-stop:
				return
			}
		}
	}()
	return leg
}

// approvalWaiter is one door's wait on its approval (§7.2 step 6).
type approvalWaiter struct {
	s    *Server
	ws   *websocket.Conn
	leg  *cliLeg
	d    interactiveDoor
	sess *hubSession
	a    *SessionApproval
	wake <-chan struct{}
	// ownerSent is whether the CLI has been sent this owner stage's Status.
	ownerSent bool
}

// wait holds the session until its approval is ready (the row, as read),
// the gate turns off (nil, nil: the approval was cancelled as moot), or it
// ends (the End). It wakes on the approve page's notify, every
// approvalPoll as the backstop, at the expiry, and on every CLI keepalive,
// which it answers (the reader drops any other frame). Only the first three
// re-read the approval: a keepalive says nothing about it, and a chatty CLI
// must not drive reads on the console's one database connection.
func (w *approvalWaiter) wait(ctx context.Context) (*SessionApproval, *interactive.End) {
	h := w.s.interactive
	expiry := time.NewTimer(time.Until(w.a.ExpiresAt))
	defer expiry.Stop()
	poll := time.NewTicker(h.approvalPoll())
	defer poll.Stop()
	read := true
	for {
		if read {
			row, done, end := w.check(ctx)
			if done || end != nil {
				return row, end
			}
		}
		read = true
		select {
		case <-w.wake:
		case <-poll.C:
		case <-expiry.C:
		case <-w.leg.alive:
			read = false
			if err := sendSession(w.ws, interactive.KindAlive, nil); err != nil {
				w.cancel(ctx, approvalCancelGone, auditSessionCancelGone)
				return nil, &interactive.End{Reason: interactive.EndCancelled}
			}
			continue
		case <-w.leg.gone:
			w.cancel(ctx, approvalCancelGone, auditSessionCancelGone)
			return nil, &interactive.End{Reason: interactive.EndCancelled}
		}
	}
}

// check reads the approval and the policy once (§7.2 step 6): done with the
// row when it is ready, done with nil when the gate was turned off (the row
// cancelled as moot), an End when the wait is over, else not done. An
// owner-pending row is released to ready when owner approval was turned
// off, and the CLI is told of the owner stage once.
func (w *approvalWaiter) check(ctx context.Context) (*SessionApproval, bool, *interactive.End) {
	s, d := w.s, w.d
	for tries := 0; tries < 3; tries++ {
		now := time.Now()
		row, err := s.store.ApprovalByHash(ctx, w.a.IDHash)
		var pol InteractivePolicy
		if err == nil {
			pol, err = s.store.InteractivePolicyOf(ctx, d.lifetime)
		}
		if err != nil {
			log.Printf("console: api interactive %s/%s/%s: read the approval: %v", d.acct.Sqid, d.app, d.host, err)
			w.cancel(ctx, approvalCancelRevoked, auditSessionCancelRevoked)
			return nil, false, &interactive.End{Detail: interactiveFailedMsg}
		}
		live := row.State == approvalPending || row.State == approvalOwnerPending || row.State == approvalReady
		if live && !now.Before(row.ExpiresAt) {
			// The expiry's activity row is the run sweep's
			// (AuditEndedApprovals), as for the sweep's own expiries, so
			// it is written once whoever expires the row.
			if err := s.store.MoveApproval(ctx, row.IDHash, []string{row.State}, approvalExpired, now); err != nil {
				continue // it moved meanwhile: read it again
			}
			row.State = approvalExpired
		}
		switch row.State {
		case approvalReady:
			return row, true, nil
		case approvalPending, approvalOwnerPending:
			if pol.PasskeyOff {
				// An owner's approved loosening landed: the approval is moot.
				if err := s.store.CancelApproval(ctx, row.IDHash, approvalCancelMoot, now); err != nil {
					continue
				}
				w.audit(auditSessionCancelMoot)
				return nil, true, nil
			}
			if row.State == approvalPending {
				return nil, false, nil
			}
			if !pol.OwnerApproval {
				// Owner approval was turned off: the requester's own
				// approval stands.
				if err := s.store.MoveApproval(ctx, row.IDHash, []string{approvalOwnerPending}, approvalReady, now); err != nil {
					continue
				}
				continue
			}
			if !w.ownerSent {
				if err := sendSessionJSON(w.ws, interactive.KindStatus, approvalStatus(s, interactive.StateOwnerApproval, row)); err != nil {
					w.cancel(ctx, approvalCancelGone, auditSessionCancelGone)
					return nil, false, &interactive.End{Reason: interactive.EndCancelled}
				}
				w.ownerSent = true
			}
			return nil, false, nil
		case approvalDenied:
			return nil, false, approvalRefusal(interactive.RefusedApprovalDenied, fmt.Sprintf(copyIxApprovalDenied, d.host))
		case approvalExpired:
			return nil, false, approvalRefusal(interactive.RefusedApprovalExpired, fmt.Sprintf(copyIxApprovalExpired, d.host))
		case approvalCancelled:
			// Cancelled behind the door's back: the app's lifecycle, or a
			// newer console process's start. The refusal names which.
			return nil, false, approvalRefusal(interactive.RefusedApprovalRevoked, cancelledRefusal(d, row.CancelReason))
		}
		log.Printf("console: api interactive %s/%s/%s: approval in state %q", d.acct.Sqid, d.app, d.host, row.State)
		return nil, false, &interactive.End{Detail: interactiveFailedMsg}
	}
	// The row kept moving under the door: read it again on the next wake.
	return nil, false, nil
}

// cancelledRefusal is the sentence of the approval-revoked refusal for a
// session approval found cancelled for reason (approvalCancel*), naming what
// actually changed (spec §3: a refusal says why). A reason with no sentence
// of its own reads as the instance changing, as every one did before.
func cancelledRefusal(d interactiveDoor, reason string) string {
	switch reason {
	case approvalCancelTrashed:
		return fmt.Sprintf(copyIxRevokedTrashed, d.app)
	case approvalCancelRenamed:
		return fmt.Sprintf(copyIxRevokedRenamed, d.app)
	case approvalCancelMoved:
		return fmt.Sprintf(copyIxRevokedMoved, d.app)
	case approvalCancelRemoved:
		return fmt.Sprintf(copyIxRevokedRemoved, d.app)
	case approvalCancelRestart:
		return copyIxRevokedRestart
	case approvalCancelInteractiveOff:
		return fmt.Sprintf(interactiveOffMsg, d.app, d.app)
	case approvalCancelRules, approvalCancelMoot:
		return fmt.Sprintf(copyIxRevokedSettings, d.app)
	case approvalCancelRevoked:
		return fmt.Sprintf(copyIxRevokedAccess, d.app)
	}
	return fmt.Sprintf(copyIxRevokedInstance, d.host)
}

// cancel cancels the door's approval for reason, with its activity row (why
// in words), if it is still live.
func (w *approvalWaiter) cancel(ctx context.Context, reason, why string) {
	err := w.s.store.CancelApproval(ctx, w.a.IDHash, reason, time.Now())
	switch {
	case err == nil:
		w.audit(why)
	case !errors.Is(err, errApprovalNotPending) && !errors.Is(err, errApprovalNotFound):
		log.Printf("console: api interactive %s/%s/%s: cancel the approval (%s): %v", w.d.acct.Sqid, w.d.app, w.d.host, reason, err)
	}
}

func (w *approvalWaiter) audit(why string) {
	w.s.auditApproval(w.a, w.d.by, auditActionApprovalCancelled, fmt.Sprintf(auditSessionRequestCancelled, w.d.host, why))
}

// auditGoneAfterApproval writes the interactive-approval-cancelled row of
// approval a, spent on a session whose CLI went before it opened (§8: every
// approval's end is in the log). The row stays used: nothing can spend it
// again, and no state edge leads out of used.
func (s *Server) auditGoneAfterApproval(d interactiveDoor, a *SessionApproval) {
	s.auditApproval(a, d.by, auditActionApprovalCancelled, fmt.Sprintf(auditSessionRequestCancelled, d.host, auditSessionCancelGoneApproved))
}

// recheck is step 7's verdict: the re-read record, the command and release
// the console process resolves to now, and the policy, when the session may
// open; or ownerStage (back to owner-pending), moot (the gate is off now),
// or the End to refuse with.
type recheck struct {
	rec        *provision.Record
	argv       []string
	version    string
	pol        InteractivePolicy
	ownerStage bool
	moot       bool
	// gone: the CLI's connection ended before the consume committed.
	gone bool
	end  *interactive.End
}

// spent reports whether the re-check of approval a consumed it: a was
// ready, and the re-check neither refused, nor sent it back to the owner,
// nor found it moot, nor saw the CLI go before the commit.
func (rc recheck) spent(a *SessionApproval) bool {
	return a != nil && rc.end == nil && !rc.gone && !rc.ownerStage && !rc.moot
}

// recheckApproval is §7.2 step 7: authority re-checked from current state
// before the approval a is spent (a nil when the wait found the gate off,
// and the session must now be a passkey-off one). The record and manifest
// reads come first; then the credential, the membership, the app's
// lifetime and the policy are read, and a consumed (ready → used, for
// sess.id), in one console DB transaction.
func (s *Server) recheckApproval(ctx context.Context, d interactiveDoor, sess *hubSession, a *SessionApproval) recheck {
	failed := recheck{end: &interactive.End{Detail: interactiveFailedMsg}}
	revoked := func(format, arg string) recheck {
		return recheck{end: approvalRefusal(interactive.RefusedApprovalRevoked, fmt.Sprintf(format, arg))}
	}
	rc, ok := s.recheckRecord(ctx, d, sess)
	if !ok {
		return rc
	}
	now := time.Now()
	// The auth layer's own lookup of the bearer, as a request makes it.
	if p, ok := s.store.CLIPrincipalContext(ctx, d.bearer, now); !ok || p.Kind != PrincipalUser || p.Address != d.by {
		return revoked(copyIxRevokedAccess, d.app)
	}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: re-check: %v", d.acct.Sqid, d.app, d.host, err)
		return failed
	}
	defer tx.Rollback()
	live, err := personCredentialLiveQ(ctx, tx, d.bearer, d.by, now)
	var role string
	if err == nil && live {
		role, err = roleQ(ctx, tx, d.acct.ID, d.by)
	}
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: re-check access: %v", d.acct.Sqid, d.app, d.host, err)
		return failed
	}
	if !live || role == "" {
		return revoked(copyIxRevokedAccess, d.app)
	}
	life, trashed, err := appLifetimeQ(ctx, tx, d.acct.ID, d.app)
	switch {
	case errors.Is(err, errAppLifetimeNone) || err == nil && (trashed || life != d.lifetime):
		return revoked(copyIxRevokedInstance, d.host)
	case err != nil:
		log.Printf("console: api interactive %s/%s/%s: re-check the app: %v", d.acct.Sqid, d.app, d.host, err)
		return failed
	}
	if rc.pol, err = interactivePolicyTx(ctx, tx, d.lifetime); err != nil {
		log.Printf("console: api interactive %s/%s/%s: re-check the policy: %v", d.acct.Sqid, d.app, d.host, err)
		return failed
	}
	switch {
	case a == nil && !rc.pol.PasskeyOff:
		// Moot in the wait, gated again now (an interactive PUT reset it).
		return revoked(copyIxRevokedSettings, d.app)
	case a == nil:
		return rc
	case rc.pol.PasskeyOff:
		rc.moot = true
		return rc
	case rc.pol.OwnerApproval && a.OwnerBy == "":
		owners, err := ownersQ(ctx, tx, d.acct.ID)
		if err != nil {
			log.Printf("console: api interactive %s/%s: count owners: %v", d.acct.Sqid, d.app, err)
			return failed
		}
		if owners < 2 {
			return recheck{end: approvalRefusal(interactive.RefusedApprovalUnavailable, fmt.Sprintf(copyIxApprovalOneOwner, d.app))}
		}
		return recheck{ownerStage: true}
	}
	if err := s.store.ConsumeApproval(ctx, tx, a.IDHash, sess.id, now); err != nil {
		if errors.Is(err, errApprovalAppGone) {
			return revoked(copyIxRevokedInstance, d.host)
		}
		if errors.Is(err, errApprovalNotPending) && !now.Before(a.ExpiresAt) {
			return recheck{end: approvalRefusal(interactive.RefusedApprovalExpired, fmt.Sprintf(copyIxApprovalExpired, d.host))}
		}
		log.Printf("console: api interactive %s/%s/%s: consume the approval: %v", d.acct.Sqid, d.app, d.host, err)
		return revoked(copyIxRevokedSettings, d.app)
	}
	if legGone(sess.cliLeg) {
		// The CLI went: the consume is rolled back, and the door cancels.
		return recheck{gone: true}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("console: api interactive %s/%s/%s: consume the approval: %v", d.acct.Sqid, d.app, d.host, err)
		return failed
	}
	if h := s.interactive; h.afterConsume != nil {
		h.afterConsume(a.IDHash, sess.cliLeg)
	}
	return rc
}

// legGone reports whether the CLI connection leg's reader has ended (the
// connection closed, or its read deadline passed). A nil leg (no reader
// yet) has not gone.
func legGone(leg *cliLeg) bool {
	if leg == nil {
		return false
	}
	select {
	case <-leg.gone:
		return true
	default:
		return false
	}
}

// recheckRecord is step 7's reads outside the console DB: the record
// (its class, a move, an import, and the incarnation the door saw), the
// app's interactive setting, and for the console process its command,
// re-resolved on the re-read record's channel, which must equal what the
// approve page showed. ok is false with the End to refuse with.
func (s *Server) recheckRecord(ctx context.Context, d interactiveDoor, sess *hubSession) (recheck, bool) {
	refuse := func(e *interactive.End) (recheck, bool) { return recheck{end: e}, false }
	failed := &interactive.End{Detail: interactiveFailedMsg}
	rec, _, err := s.readRecord(ctx, d.acct.Sqid, d.app, d.host)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return refuse(&interactive.End{Detail: fmt.Sprintf("%s is not an instance of %s", d.host, d.app)})
	case err != nil:
		log.Printf("console: api interactive %s/%s/%s: re-read the record: %v", d.acct.Sqid, d.app, d.host, err)
		return refuse(failed)
	}
	if msg := instanceClassRefusal(*rec); msg != "" {
		return refuse(&interactive.End{Detail: msg})
	}
	if rec.Move != nil {
		return refuse(&interactive.End{Detail: runMovingMsg(d.host)})
	}
	if rec.ImportUncommitted() {
		return refuse(&interactive.End{Refused: runs.RefusedImport, Detail: runImportMsg(d.host)})
	}
	if inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt); err != nil || inc != sess.incarnation {
		return refuse(approvalRefusal(interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedInstance, d.host)))
	}
	on, err := appconfig.GetInteractive(ctx, s.cfg.Releases, d.acct.Sqid, d.app)
	if err != nil {
		log.Printf("console: api interactive %s/%s: re-read the setting: %v", d.acct.Sqid, d.app, err)
		return refuse(failed)
	}
	if !on {
		return refuse(approvalRefusal(interactive.RefusedApprovalRevoked, fmt.Sprintf(interactiveOffMsg, d.app, d.app)))
	}
	rc := recheck{rec: rec, argv: sess.argv, version: sess.version}
	if sess.open.Process == release.ProcessConsole {
		now := d
		now.rec = rec
		argv, version, refusal := s.resolveConsole(ctx, now)
		if refusal != nil || !slices.Equal(argv, sess.argv) || version != sess.version {
			return refuse(approvalRefusal(interactive.RefusedApprovalRevoked, fmt.Sprintf(copyIxRevokedConsole, d.app)))
		}
		rc.argv, rc.version = argv, version
	}
	return rc, true
}

// personCredentialLiveQ is, through q, whether rawToken is a person's live
// CLI credential of address: the person rules of CLIPrincipalContext (not
// revoked, not past its expiry), read inside the re-check's transaction.
func personCredentialLiveQ(ctx context.Context, q rowQuerier, rawToken, address string, now time.Time) (bool, error) {
	if rawToken == "" {
		return false, nil
	}
	hash := hashToken(rawToken)
	var stored, addr, kind string
	var expires, revoked int64
	err := q.QueryRowContext(ctx, `SELECT token_hash, address, kind, expires_at, revoked_at FROM cli_tokens WHERE token_hash = ? AND `+personOpenSQL,
		hash).Scan(&stored, &addr, &kind, &expires, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(hash)) == 1 && kind == cliKindUser && revoked == 0 &&
		now.Unix() <= expires && addr == address, nil
}
