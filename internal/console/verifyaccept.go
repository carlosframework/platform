package console

import (
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/provision"
)

// The acceptance rule (member backups slice 2b, Task 3; spec §3): which of
// the restore-test verdicts the reader holds for a host may be shown as the
// instance's test. Every surface (the instance page, its door, the CLI and
// the operator view) picks through acceptedTest and nothing else (R2-4).

// verifyFutureSlack is how far ahead of the console's clock a verdict's
// VerifiedAt may be: a box's clock a little ahead is fine, a verdict from
// the future is not.
const verifyFutureSlack = 5 * time.Minute

// verifyIdentityOf is rec's identity as the drill's bracket captures it
// (dbreads.CaptureIdentity, ops.captureDrillIdentity): name, region and
// incarnation. False when the account, app or host is empty or the
// incarnation cannot be computed. Region may be "": the home region's
// records, console and drill all name it so (R2-1).
func verifyIdentityOf(rec provision.Record) (dbverify.Identity, bool) {
	if rec.Account == "" || rec.App == "" || rec.Host == "" {
		return dbverify.Identity{}, false
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil || inc == "" {
		return dbverify.Identity{}, false
	}
	return dbverify.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Region: rec.Region, Incarnation: inc}, true
}

// copySince is when the instance's current copy began (B-1): the later of
// its last move's close (LastMove.At: done, rolled back or aborted) and its
// last re-home outside a guarded move (RegionChangedAt: the legacy move's
// cut and placement's SetRecordRegion), or zero when neither happened.
// Every other start of a new copy changes the identity instead: a restore
// or recreate writes a new record with a new CreatedAt, so a new
// incarnation. TestCopySincePathInventory pins every write of these
// fields; a new kind of copy change extends this function.
func copySince(rec provision.Record) time.Time {
	since := rec.RegionChangedAt
	if rec.LastMove != nil && rec.LastMove.At.After(since) {
		since = rec.LastMove.At
	}
	return since
}

// acceptVerdict reports whether bv may be shown as rec's test. ownPrefix is
// the replica prefix this console's data bucket config gives rec's host,
// "" for an instance in another region or when there is no data bucket;
// "" skips the prefix check. A retired record (a tombstone) has no test: it
// keeps no CreatedAt, so a legacy record's tombstone would otherwise keep
// its identity. prefixOnly is true when the prefix check is
// the only rule that refused it (R3-4), so the caller can report it.
func acceptVerdict(rec provision.Record, ownRegion, ownPrefix string, bv boxVerdict, now time.Time) (ok, prefixOnly bool) {
	v := bv.V
	id, idOK := verifyIdentityOf(rec)
	since := copySince(rec)
	others := (v.Result == dbverify.ResultPassed || v.Result == dbverify.ResultFailed) &&
		idOK && v.Identity == id &&
		!v.BracketOpenedAt.IsZero() && v.BracketOpenedAt.After(since) &&
		rec.Move == nil && !rec.Retired &&
		!bv.LastSeen.IsZero() && now.Sub(bv.LastSeen) <= verifyRosterGone &&
		!v.VerifiedAt.IsZero() && v.VerifiedAt.Sub(now) <= verifyFutureSlack
	prefix := ownPrefix == "" || rec.Region != ownRegion || v.Prefix == ownPrefix
	return others && prefix, others && !prefix
}

// pickTest is the instance's test among cands: the accepted verdict with
// the newest VerifiedAt, failed on a tie (then the lowest box ref, so the
// pick never depends on order). prefixRefused is true when none was
// accepted and some candidate was refused by the prefix check alone.
func pickTest(rec provision.Record, ownRegion, ownPrefix string, cands []boxVerdict, now time.Time) (v dbverify.Verdict, box string, ok, prefixRefused bool) {
	v, box, ok, refusedBoxes := pickTestBoxes(rec, ownRegion, ownPrefix, cands, now)
	return v, box, ok, !ok && len(refusedBoxes) > 0
}

// pickTestBoxes is pickTest with the boxes whose verdict the prefix check
// alone refused.
func pickTestBoxes(rec provision.Record, ownRegion, ownPrefix string, cands []boxVerdict, now time.Time) (v dbverify.Verdict, box string, ok bool, prefixRefused []string) {
	for _, bv := range cands {
		accepted, prefixOnly := acceptVerdict(rec, ownRegion, ownPrefix, bv, now)
		if prefixOnly {
			prefixRefused = append(prefixRefused, bv.Box)
		}
		if !accepted {
			continue
		}
		if !ok || newerTest(bv, box, v) {
			v, box, ok = bv.V, bv.Box, true
		}
	}
	return v, box, ok, prefixRefused
}

// newerTest reports whether bv beats the verdict cur from box curBox.
func newerTest(bv boxVerdict, curBox string, cur dbverify.Verdict) bool {
	switch {
	case !bv.V.VerifiedAt.Equal(cur.VerifiedAt):
		return bv.V.VerifiedAt.After(cur.VerifiedAt)
	case bv.V.Result != cur.Result:
		return bv.V.Result == dbverify.ResultFailed
	}
	return bv.Box < curBox
}

// acceptPlain reports whether bv's plain outcome may be counted as rec's
// (plain-backup slice 1, astra R1 P2a). It is apart from acceptVerdict:
// the drill's merge keeps a host's outcome through a later failed or
// unverified restore, so the result is not checked. Every check that
// binds the outcome to this instance still is: the identity, no move in
// progress and no tombstone, and the box seen within the roster. The
// replica and the copy are checked on the outcome's own Prefix and
// BracketOpenedAt, the pass that made the attempt, never on the verdict
// it rides on (astra R2 P2.1): the merge carries an outcome onto later
// verdicts. Its prefix must be the verdict's (a carried outcome from
// another replica is refused) and, as acceptVerdict checks, this
// console's when it can say; its bracket must have opened after the
// instance's current copy began, and its attempt must not be from the
// future.
func acceptPlain(rec provision.Record, ownRegion, ownPrefix string, bv boxVerdict, now time.Time) bool {
	v := bv.V
	p := v.Plain
	if p == nil || p.LastAttempt == "" {
		return false
	}
	id, idOK := verifyIdentityOf(rec)
	since := copySince(rec)
	return idOK && v.Identity == id &&
		rec.Move == nil && !rec.Retired &&
		!bv.LastSeen.IsZero() && now.Sub(bv.LastSeen) <= verifyRosterGone &&
		p.Prefix == v.Prefix &&
		(ownPrefix == "" || rec.Region != ownRegion || p.Prefix == ownPrefix) &&
		!p.BracketOpenedAt.IsZero() && p.BracketOpenedAt.After(since) &&
		p.LastAttemptAt.After(since) && p.LastAttemptAt.Sub(now) <= verifyFutureSlack
}

// pickPlain is rec's plain outcome among cands: the accepted one with the
// newest attempt (then the lowest box ref), or nil.
func pickPlain(rec provision.Record, ownRegion, ownPrefix string, cands []boxVerdict, now time.Time) *dbverify.PlainOutcome {
	var best *dbverify.PlainOutcome
	bestBox := ""
	for _, bv := range cands {
		if !acceptPlain(rec, ownRegion, ownPrefix, bv, now) {
			continue
		}
		p := bv.V.Plain
		if best == nil || p.LastAttemptAt.After(best.LastAttemptAt) ||
			(p.LastAttemptAt.Equal(best.LastAttemptAt) && bv.Box < bestBox) {
			best, bestBox = p, bv.Box
		}
	}
	return best
}

// acceptedPlain is rec's plain outcome as /fleet/backups counts it:
// pickPlain over the reader's candidates for the host, with the prefix
// check acceptedTest applies. Nil when the reader is missing or has not
// loaded.
func (s *Server) acceptedPlain(rec provision.Record, now time.Time) *dbverify.PlainOutcome {
	r := s.verify.Load()
	if r == nil || !r.Loaded() {
		return nil
	}
	var ownPrefix string
	if rec.Region == s.cfg.Region && s.cfg.HibernateBucket != "" {
		ownPrefix = activator.HibernatePrefix(s.cfg.HibernatePrefix, rec.Host)
	}
	return pickPlain(rec, s.cfg.Region, ownPrefix, r.For(rec.Host), now)
}

// verifyPrefixLogged is the box refs whose verdict the prefix check alone
// has refused, logged once each per process (R3-4).
var verifyPrefixLogged sync.Map

// acceptedTest is rec's restore test as every surface shows it: pickTest
// over the reader's candidates for the host. False when the reader is
// missing or has not loaded. The prefix check applies only to an instance
// in this console's region with a data bucket configured; a refusal by it
// alone is logged once per box ref and reported as prefixRefused.
func (s *Server) acceptedTest(rec provision.Record, now time.Time) (v dbverify.Verdict, ok, prefixRefused bool) {
	r := s.verify.Load()
	if r == nil || !r.Loaded() {
		return dbverify.Verdict{}, false, false
	}
	var ownPrefix string
	if rec.Region == s.cfg.Region && s.cfg.HibernateBucket != "" {
		ownPrefix = activator.HibernatePrefix(s.cfg.HibernatePrefix, rec.Host)
	}
	v, _, ok, refused := pickTestBoxes(rec, s.cfg.Region, ownPrefix, r.For(rec.Host), now)
	for _, box := range refused {
		if _, logged := verifyPrefixLogged.LoadOrStore(box, true); !logged {
			log.Printf("console: restore tests: box %s tested %s from a replica prefix other than %s; its verdict is not shown",
				box, rec.Host, ownPrefix)
		}
	}
	return v, ok, !ok && len(refused) > 0
}
