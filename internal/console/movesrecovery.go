package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

// The console's move pass (moves Plan 5 Task 7, spec §7.5, §7.10, §7.11,
// §13; Paul's ruling M4). It is the moves body of claim Plan 10's
// Recovery.Moves hook: the recovery pass (ControlWriter.RecoveryPass) calls
// movesRecovery once per claim of a move kind, with a MoveRecoveryGrant bound
// to that claim, its move registration and the exact record it observed.
// ConfigureClaimRuntime binds it only with the moves switch on.
//
// Each call reads the claim and the record again through the console's store,
// gives up if either moved on since the grant's observation (the next pass
// observes afresh), decides at most one action (decideMoveRecovery) and takes
// it. The grant is spent by its first write, so one observation is never two
// writes. In the order the decision tries them:
//
//  1. An orphan: a claim of a move kind whose record carries neither the move
//     nor its outcome. A moving claim before the seal (the request door's
//     record write was lost) is left for ten minutes, then its start effect
//     is settled without the request's handle (ResolveStart, K3), and on a
//     later pass, with the start settled not applied, released
//     (release-not-applied). Any other orphan is paged, once, and left: an
//     operation past the seal with no record is an incident.
//  2. A source terminated before the flip (K13): Convert with the source's
//     termination fence, which writes the record's relocation decision on
//     one pass and converts the claim to relocating on the next.
//  3. The six-hour abort (K18): a move still preparing moves.AbortAfter
//     after its request is aborted through ConsoleMove(ConsoleMoveAbort);
//     the source's own abort (movesabort.go) takes it from there.
//  4. The claim half the record decided (§7.5, Review Focus 5): flip,
//     commit or rollback. Anything else is left alone.
//  5. The deadline: a landing past the earlier of its cut and landing
//     deadlines is rolled back by the record (J11, J9's recorded reason).
//  6. A lost target released with nothing of its box or region owed:
//     target_parked_at, through hostops.StampLostMoveTargetParked over the
//     conditional record store (stampLostMoveTarget), outside the grant
//     (p10 Task G).
//  7. A close whose stamps are in and whose op owes nothing: the record's
//     close (close, rolled-back-close or revert-close). The boxes close on
//     their own in the pass the close becomes due; the console writes it
//     only when it has been due for moveCloseGrace, and pages that it did.
//     An abort is never closed here (fix round 1, ruling 1): only the
//     source closes it, after it retired its own snapshots, receipts,
//     ledger and journal (movesabort.go), and nothing on the record shows
//     that it did. An abort due past the lane's horizon (the claim's
//     quiet_after for the target region) plus moveCloseGrace is paged
//     once, and left to the source.
//  8. The release: the record closed (LastMove names the op) and the claim
//     not yet released. This is the second half of every record-first close
//     (ruling M4); after a box crashed between the halves, only this pass
//     writes it, because no box visits a record without a move.
//
// Pages (§13) go through alerting.Page on the sinks cmd/console arms, best
// effort: a rollback waiting past its release deadline (an incident, again
// only a full hour after the last attempt), a move preparing for over an
// hour, an orphan past the seal (an incident), an overdue close the console
// wrote, and an overdue abort the console leaves to its source (each once).
// The rate limit is durable: the last attempt's time is kept per finding in
// the console's store (move_pages, fix round 1 ruling 3), written whether or
// not delivery worked, so a restarted console keeps the spacing.
//
// A relocating claim is region HA's, and the pass does nothing for it.

const (
	// moveOrphanAfter is how old, by Op.StartedAt, a moving claim with no
	// record move must be before the pass settles its start.
	moveOrphanAfter = 10 * time.Minute
	// movePreparingPage is how long a move may prepare before it pages
	// (§13: 60 minutes with no promotable round).
	movePreparingPage = time.Hour
	// moveCloseGrace is how long a close must have been due before the
	// console writes it instead of the boxes.
	moveCloseGrace = 10 * time.Minute
)

type moveRecoveryAction string

const (
	moveActNone         moveRecoveryAction = ""
	moveActResolveStart moveRecoveryAction = "resolve-start"
	moveActConvert      moveRecoveryAction = "convert"
	moveActAbort        moveRecoveryAction = "abort"
	moveActClaim        moveRecoveryAction = "claim"
	moveActRecord       moveRecoveryAction = "record"
	moveActStampLost    moveRecoveryAction = "stamp-lost"
	moveActClose        moveRecoveryAction = "close"
	// moveActAbortOverdue writes nothing: an abort due to close, which only
	// its source may close, is checked for being overdue and paged.
	moveActAbortOverdue moveRecoveryAction = "abort-overdue"
)

type movePageKind string

const (
	movePageReleaseDeadline movePageKind = "release-deadline"
	movePagePreparing       movePageKind = "preparing"
	movePageOrphan          movePageKind = "orphan"
	movePageCloseOverdue    movePageKind = "close-overdue"
	movePageAbortOverdue    movePageKind = "abort-overdue"
)

// moveRecoveryInput is what one observation saw. Start is the op's move-start
// effect, read only for a moving claim with no record move; Fence is the
// source's termination fence, read only for a moving claim.
type moveRecoveryInput struct {
	Now   time.Time
	Claim *hostclaim.Claim
	Rec   provision.Record
	Start *hostops.Effect
	Fence *hostclaim.FenceRef
}

// moveRecoveryDecision is at most one action, with the grant action it
// names, and the pages the observation calls for.
type moveRecoveryDecision struct {
	Action moveRecoveryAction
	Claim  hostops.MoveRecoveryClaimAction
	Record hostops.MoveRecoveryRecordAction
	Pages  []movePageKind
}

// decideMoveRecovery is the pass's whole policy, on values (see the file
// comment for the order).
func decideMoveRecovery(in moveRecoveryInput) moveRecoveryDecision {
	var d moveRecoveryDecision
	c := in.Claim
	if c == nil || c.Holder == nil || c.Op.ID == "" || c.Op.Kind == hostclaim.KindRelocating {
		return d
	}
	op, rec, m := c.Op, in.Rec, in.Rec.Move
	sealed := op.Kind == hostclaim.KindMoving && op.Phase == hostclaim.PhaseSealed
	if m == nil || m.Legacy() || m.ID != op.ID {
		if m != nil {
			return d // another move's record: not this op's to settle
		}
		if rec.LastMove != nil && rec.LastMove.ID == op.ID {
			d.Action, d.Claim = moveActClaim, hostops.RecoveryMoveRelease
			return d
		}
		if op.Kind != hostclaim.KindMoving || op.Phase != hostclaim.PhaseMoving {
			d.Pages = append(d.Pages, movePageOrphan)
			return d
		}
		if op.StartedAt.IsZero() || in.Now.Before(op.StartedAt.Add(moveOrphanAfter)) || in.Start == nil {
			return d
		}
		switch {
		case in.Start.State == "uncertain":
			d.Action = moveActResolveStart
		case in.Start.State == "complete" && in.Start.ResultReference == "not-applied":
			d.Action, d.Claim = moveActClaim, hostops.RecoveryMoveReleaseNotApplied
		}
		return d
	}
	if m.Incarnation != c.Holder.Incarnation {
		return d
	}
	rb := m.Rollback
	if m.State == provision.MoveRollingBack && rb != nil && rb.ReleaseDeadline != nil && in.Now.After(*rb.ReleaseDeadline) && rb.TargetPhase == provision.RbTargetReleasing {
		d.Pages = append(d.Pages, movePageReleaseDeadline)
	}
	if m.State == provision.MovePreparing && !m.RequestedAt.IsZero() && !in.Now.Before(preparingSince(m).Add(movePreparingPage)) {
		d.Pages = append(d.Pages, movePagePreparing)
	}
	owed := owedUnderOp(c, op.ID, nil)

	switch {
	case op.Kind == hostclaim.KindMoving && in.Fence != nil && (m.State == provision.MovePreparing || m.State == provision.MoveReady || m.State == provision.MoveCutting || m.State == provision.MoveRelocating):
		d.Action = moveActConvert
	case op.Kind == hostclaim.KindMoving && op.Phase == hostclaim.PhaseMoving && moves.AbortDue(rec, in.Now):
		d.Action = moveActAbort
	case m.State == provision.MoveLanding && m.FlippedAt != nil && rec.Region == m.To && sealed:
		d.Action, d.Claim = moveActClaim, hostops.RecoveryMoveFlip
	case m.State == provision.MoveCommitted && m.CommittedAt != nil && m.FlippedAt != nil && rec.Region == m.To && op.Kind == hostclaim.KindLanding && op.Phase == hostclaim.PhaseLandingProbed:
		d.Action, d.Claim = moveActClaim, hostops.RecoveryMoveCommit
	case m.State == provision.MoveRollingBack && rb != nil && rec.Region == m.From && (op.Kind == hostclaim.KindLanding && op.Phase != hostclaim.PhaseCommitted || sealed):
		d.Action, d.Claim = moveActClaim, hostops.RecoveryMoveRollback
	case m.State == provision.MoveLanding && op.Kind == hostclaim.KindLanding && op.Phase != hostclaim.PhaseCommitted && moveDeadlinePassed(m, in.Now):
		d.Action, d.Record = moveActRecord, hostops.RecoveryMoveDeadlineRollback
	case m.State == provision.MoveRollingBack && rb != nil && rb.TargetPhase == provision.RbTargetReleased && !rb.Dirty && rb.TargetParkedAt == nil &&
		(op.Kind == hostclaim.KindRestoring || op.Kind == hostclaim.KindLanding) && m.To != "" && op.Intent["target"] != "" && slices.Contains(c.Lost, op.Intent["target"]) &&
		owedUnderOp(c, op.ID, func(o hostclaim.Obligation) bool {
			t := op.Intent["target"]
			return o.Box == t || o.Owner == "box:"+t || o.Region == m.To || o.Owner == "region:"+m.To
		}) == 0:
		d.Action = moveActStampLost
	case owed > 0:
	case m.State == provision.MoveCommitted && m.OpenedAt != nil && m.SourceParkedAt != nil && rec.Region == m.To && op.Kind == hostclaim.KindLanding && op.Phase == hostclaim.PhaseCommitted:
		d.Action, d.Record = moveActClose, hostops.RecoveryMoveClose
	case m.State == provision.MoveRollingBack && rb != nil && rb.RecoveredAt != nil && rb.OpenedAt != nil && rb.TargetParkedAt != nil && rec.Region == m.From && op.Kind == hostclaim.KindRestoring && op.Phase == hostclaim.PhaseOpened:
		d.Action, d.Record = moveActClose, hostops.RecoveryMoveRolledBackClose
	case m.State == provision.MoveReverting && m.ReopenedAt != nil && rec.Region == m.From && op.Kind == hostclaim.KindReverting && op.Phase == hostclaim.PhaseOpened:
		d.Action, d.Record = moveActClose, hostops.RecoveryMoveRevertClose
	case m.State == provision.MoveAborting && op.Kind == hostclaim.KindMoving && op.Phase == hostclaim.PhaseAborting:
		d.Action = moveActAbortOverdue
	}
	return d
}

// preparingSince is where a preparing move's clocks run from: the later of
// its request and its readiness (moves.AbortDue's base, K18).
func preparingSince(m *provision.MoveState) time.Time {
	from := m.RequestedAt
	if m.ReadyAt != nil && m.ReadyAt.After(from) {
		from = *m.ReadyAt
	}
	return from
}

// moveDeadlinePassed is the grant's deadline rule: the earlier of the cut and
// landing deadlines (J11) is behind now.
func moveDeadlinePassed(m *provision.MoveState, now time.Time) bool {
	deadline := m.CutDeadline
	if l := m.LandingDeadline; l != nil && (deadline == nil || l.Before(*deadline)) {
		deadline = l
	}
	return deadline != nil && now.After(*deadline)
}

// owedUnderOp counts the claim's obligations under op id, those match
// accepts when it is set.
func owedUnderOp(c *hostclaim.Claim, id string, match func(hostclaim.Obligation) bool) int {
	n := 0
	for _, o := range c.Obligations {
		if o.Op == id && (match == nil || match(o)) {
			n++
		}
	}
	return n
}

func (s *Server) movesNow() time.Time {
	if s.movesClock != nil {
		return s.movesClock().UTC()
	}
	return time.Now().UTC()
}

// movesRecovery is the Recovery.Moves hook (see the file comment).
func (s *Server) movesRecovery(ctx context.Context, g *hostops.MoveRecoveryGrant) error {
	a := s.cfg.ClaimAuthority
	store := s.cfg.Releases
	if a == nil || a.Control == nil || store == nil || g == nil {
		return hostops.ErrContract
	}
	o := g.Observation()
	obs, err := hostclaim.Read(ctx, store, o.Host)
	if err != nil {
		return err
	}
	if obs.Absent || obs.Claim == nil || obs.Claim.Holder == nil || obs.ETag != o.ClaimETag || obs.Claim.Op.ID != o.OpID {
		return nil // moved on since the observation: the next pass observes again
	}
	c := obs.Claim
	r, err := hostops.ReadRecord(ctx, store, c.Holder.Key)
	if err != nil {
		return err
	}
	if r.ETag != o.RecordETag {
		return nil
	}
	rec, err := provision.DecodeRecord(r.Body)
	if err != nil {
		return err
	}
	now := s.movesNow()
	in := moveRecoveryInput{Now: now, Claim: c, Rec: rec}
	ours := rec.Move != nil && rec.Move.ID == o.OpID
	if c.Op.Kind == hostclaim.KindMoving && c.Op.Phase == hostclaim.PhaseMoving && !ours {
		adm, err := hostops.ReadAdmission(ctx, store, o.Account, o.App, o.AppID)
		if err != nil {
			return err
		}
		if e, ok := adm.Value.Effects[o.OpID]; ok {
			in.Start = &e
		}
	}
	if c.Op.Kind == hostclaim.KindMoving && ours {
		if in.Fence, err = s.sourceFence(ctx, c); err != nil {
			return err
		}
	}
	d := decideMoveRecovery(in)
	for _, kind := range d.Pages {
		s.pageMove(ctx, kind, o, c, rec, now)
	}
	switch d.Action {
	case moveActResolveStart:
		out, err := g.ResolveStart(ctx)
		if errors.Is(err, hostops.ErrMoveStartFenceUnproven) {
			log.Printf("console: moves: %s: the start of move %s is uncertain and its record has not advanced past it; left", o.Host, o.OpID)
			return nil
		}
		if err == nil {
			log.Printf("console: moves: %s: the start of move %s settled %s", o.Host, o.OpID, out)
		}
		return err
	case moveActConvert:
		return g.Convert(ctx, *in.Fence)
	case moveActAbort:
		co, err := hostops.ObserveConsoleMove(ctx, store, o.Account, o.App, o.Host)
		if err != nil {
			return err
		}
		if co != o {
			return nil
		}
		if _, err := a.Control.ConsoleMove(ctx, co, hostops.ConsoleMoveAbort); err != nil {
			return err
		}
		log.Printf("console: moves: %s: move %s is still preparing after %s; aborted", o.Host, o.OpID, moves.AbortAfter)
		return nil
	case moveActClaim:
		return g.Claim(ctx, d.Claim)
	case moveActRecord:
		return g.Record(ctx, d.Record)
	case moveActStampLost:
		if s.stampLostMoveTarget == nil {
			return hostops.ErrContract
		}
		return s.stampLostMoveTarget(ctx, o.Host, now)
	case moveActClose:
		if !s.moveCloseOverdue(o, d.Record, now) {
			return nil
		}
		if err := g.Record(ctx, d.Record); err != nil {
			return err
		}
		log.Printf("console: moves: %s: move %s closed by the console (%s); the release follows", o.Host, o.OpID, d.Record)
		s.pageMove(ctx, movePageCloseOverdue, o, c, rec, now)
		return nil
	case moveActAbortOverdue:
		if s.moveAbortOverdue(o, c.QuietAfter[rec.Move.To], now) {
			s.pageMove(ctx, movePageAbortOverdue, o, c, rec, now)
		}
		return nil
	}
	return nil
}

// sourceFence is the moving source's termination fence, when one exists:
// the reference to control/box-fences/<source enrollment>.json and its exact
// bytes. Convert verifies it; nothing here trusts it.
func (s *Server) sourceFence(ctx context.Context, c *hostclaim.Claim) (*hostclaim.FenceRef, error) {
	enrollment := c.Op.Intent["source_enrollment"]
	if enrollment == "" {
		return nil, nil
	}
	key := hostfence.FenceKey(enrollment)
	body, _, err := s.cfg.Releases.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	return &hostclaim.FenceRef{Enrollment: enrollment, Key: key, SHA256: hex.EncodeToString(sum[:])}, nil
}

// moveDueSince is when the pass first saw this close due, remembering now
// if it had not. The memory is the process's: a restarted console waits the
// grace again, which only delays the console's close or page. Entries a day
// old are dropped.
func (s *Server) moveDueSince(key string, now time.Time) time.Time {
	s.moveCloseMu.Lock()
	defer s.moveCloseMu.Unlock()
	if s.moveCloseSeen == nil {
		s.moveCloseSeen = map[string]time.Time{}
	}
	for k, at := range s.moveCloseSeen {
		if now.Sub(at) > 24*time.Hour {
			delete(s.moveCloseSeen, k)
		}
	}
	first, ok := s.moveCloseSeen[key]
	if !ok {
		s.moveCloseSeen[key] = now
		return now
	}
	return first
}

// moveCloseOverdue reports whether this close has been due for
// moveCloseGrace; when it has, the memory is cleared for the close.
func (s *Server) moveCloseOverdue(o hostops.ConsoleMoveObservation, action hostops.MoveRecoveryRecordAction, now time.Time) bool {
	key := o.Host + "|" + o.OpID + "|" + string(action)
	if now.Sub(s.moveDueSince(key, now)) < moveCloseGrace {
		return false
	}
	s.moveCloseMu.Lock()
	delete(s.moveCloseSeen, key)
	s.moveCloseMu.Unlock()
	return true
}

// moveAbortOverdue reports whether an abort with nothing owed has stayed
// unclosed past its lane's horizon (quiet, the claim's quiet_after for the
// target region, when the claim has one) plus moveCloseGrace, and has been
// seen due for moveCloseGrace itself. The page it leads to is once per move
// (pageMove), so the memory is kept.
func (s *Server) moveAbortOverdue(o hostops.ConsoleMoveObservation, quiet, now time.Time) bool {
	since := s.moveDueSince(o.Host+"|"+o.OpID+"|abort", now)
	if now.Sub(since) < moveCloseGrace {
		return false
	}
	return quiet.IsZero() || !now.Before(quiet.Add(moveCloseGrace))
}

// pageMove sends one page for a finding (its kind, host and move) unless
// the finding was paged before: ever, for a once-per-move page, or within
// the last full hour, for the release deadline. The attempt's time is
// recorded whether or not delivery worked (pages are best effort).
func (s *Server) pageMove(ctx context.Context, kind movePageKind, o hostops.ConsoleMoveObservation, c *hostclaim.Claim, rec provision.Record, now time.Time) {
	rule := string(kind) + " " + o.Host + " " + o.OpID
	level := alerting.LevelWarning
	every := time.Duration(0) // once per move
	var subject, body string
	switch kind {
	case movePageReleaseDeadline:
		level, every = alerting.LevelIncident, time.Hour
		subject, body = moveWaitingPage(o.Host, o.OpID, rec.Move.To)
	case movePagePreparing:
		subject, body = movePreparingPageText(o.Host, o.OpID, rec.Move.To)
	case movePageOrphan:
		level = alerting.LevelIncident
		subject, body = moveOrphanPage(o.Host, o.OpID)
	case movePageCloseOverdue:
		subject, body = moveCloseOverduePage(o.Host, o.OpID)
	case movePageAbortOverdue:
		subject, body = moveAbortOverduePage(o.Host, o.OpID, rec.Move.To, c.Op.Intent["source"])
	default:
		return
	}
	if s.store == nil {
		return
	}
	last, paged, err := s.store.MovePageAttempt(rule)
	if err != nil {
		log.Printf("console: moves: %s: the page record for %s: %v", o.Host, rule, err)
		return
	}
	if paged && (every == 0 || now.Sub(last) < every) {
		return
	}
	if err := s.store.SetMovePageAttempt(rule, now); err != nil {
		log.Printf("console: moves: %s: record the page %s: %v", o.Host, rule, err)
		return
	}
	if err := alerting.Page(ctx, level, subject, body); err != nil {
		log.Printf("console: moves: %s: page %s: %v", o.Host, kind, err)
	}
}

// moveWaitingPage is a rollback waiting past its release deadline (§7.8
// waiting): the subject (MV-N325) and the body (MV-N326).
func moveWaitingPage(host, id, to string) (subject, body string) {
	subject = fmt.Sprintf("carlos move waiting for %s to release: %s", to, host)
	body = fmt.Sprintf("The move %s of %s is rolling back, and %s has not released it by its deadline. %s stays offline until a box in %s confirms it has stopped, or that box is declared lost.",
		id, host, to, host, to)
	return subject, body
}

// movePreparingPageText is a move preparing for over an hour (§13): the
// subject (MV-N327) and the body (MV-N328).
func movePreparingPageText(host, id, to string) (subject, body string) {
	subject = fmt.Sprintf("carlos move preparing for over an hour: %s", host)
	body = fmt.Sprintf("The move %s of %s to %s has been preparing for over an hour. It aborts itself six hours after the request if %s is still not ready.",
		id, host, to, to)
	return subject, body
}

// moveOrphanPage is a claim held by a move the record does not carry (K3):
// the subject (MV-N329) and the body (MV-N330).
func moveOrphanPage(host, id string) (subject, body string) {
	subject = fmt.Sprintf("carlos move without a record: %s", host)
	body = fmt.Sprintf("The host claim of %s is held by the move %s, and the instance record carries no move. Nothing releases it on its own. An operator must check the record.",
		host, id)
	return subject, body
}

// moveCloseOverduePage is a close the console wrote because no box did: the
// subject (MV-N331) and the body (MV-N332).
func moveCloseOverduePage(host, id string) (subject, body string) {
	subject = fmt.Sprintf("carlos move close overdue: %s", host)
	body = fmt.Sprintf("The move %s of %s was ready to close for more than 10 minutes and no box closed it. The console has closed it.", id, host)
	return subject, body
}

// moveAbortOverduePage is an abort that owes nothing and that its source has
// not closed (fix round 1, ruling 1): the subject (MV-N333) and the body
// (MV-N334).
func moveAbortOverduePage(host, id, to, box string) (subject, body string) {
	subject = fmt.Sprintf("carlos move abort not closed: %s", host)
	body = fmt.Sprintf("The abort of the move %s of %s has nothing left to park in %s, and %s has not closed it. %s closes it once it has removed the move's snapshots from its own bucket. Check %s.",
		id, host, to, box, box, box)
	return subject, body
}
