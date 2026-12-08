package console

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
)

// Process sizes on the re-sign pass and the policy GET (#1743, spec
// 2026-12-06-process-formation-design.md §6.2). Both compare the console's
// table with the recorded policy and with the verified bucket content they
// have just read (processSizeObservation), and put what they saw through
// nextProcessSizePublication. The pass then does what the matrix asks: it
// publishes the recorded revision again, or signs the table's set at the
// next revision with an audit row. The GET only stores a detection (a
// drop, a removal, an absence): it never settles a state and never marks a
// row synced (ruling F1); settling is the pass's and the writers', under
// the policy lock.
//
// Three rules hold in this file and the two doors (apiprocesssize.go,
// apipolicy.go):
//
//   - only nextProcessSizePublication decides a state;
//   - only confirmPublished applies psPublished;
//   - every state write is a compare-and-set on a state read from the store.
//     The pass applies its event again to the state it finds after a lost
//     swap; the GET never does, and answers the stored state.
//
// A console under host claims, or on a gated store, leaves the rows of the
// process-size tables alone (processSizesIgnored): it re-signs the recorded
// policy as it is and stores no state.

// processSizeRepairActor is the address of a repair's audit row: the pass
// makes the change, no operator does.
const processSizeRepairActor = "console" // PZ-61

// processSizesIgnored reports a console that does not act on process sizes:
// one under host claims, or one whose store has the claim SQL gate armed.
// No worker runs under host claims and the door refuses there
// (processSizeConsoleRefusal), so rows left from before claims were armed
// are not published, repaired or given a state.
func (s *Server) processSizesIgnored() bool {
	return s.cfg.HostClaim || (s.store != nil && s.store.claimGated())
}

// psDiff compares the wanted sizes with the ones a policy carries: missing
// is the wanted workers the policy lacks or has at another size, extra the
// entries (worker=size) the policy carries and the table does not. Both are
// sorted; nil and empty maps are equal.
func psDiff(wanted, have map[string]string) (missing, extra []string) {
	for worker, size := range wanted {
		if have[worker] != size {
			missing = append(missing, worker)
		}
	}
	for worker, size := range have {
		if wanted[worker] != size {
			extra = append(extra, worker+"="+size)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	return missing, extra
}

// processSizeObservation is what one read saw, as the event the matrix
// takes: wanted is the console's table, recorded the policy the console
// builds on, bucket the bucket's verified policy, and objectPresent whether
// the bucket has an object at all. The kinds, by precedence:
//
//   - no object: psSeenAbsent;
//   - the recorded policy carries an entry the table lacks:
//     psSeenRecordedExtra (with the wanted entries it lacks, if any);
//   - the recorded policy lacks a wanted entry: psSeenRecordedMissing;
//   - the recorded policy carries the table's set and the bucket's does
//     not: psSeenBucketDiffers;
//   - all three agree, and the bucket carries the recorded revision itself
//     (landed, policyLanded): psSeenMatch.
//
// An object that exists and does not verify (bucket nil), or a read with
// nothing recorded to compare, is no event: the zero psEvent, which leaves
// every state as it is and asks for nothing (ruling C10). So are sizes that
// agree in a bucket that does not carry the recorded revision (Review C
// P1-2, Review D P1-3): a revision recorded and never published can keep
// its predecessor's sizes, and settling on the sizes alone would confirm a
// revision the bucket never got. The state stays as it is, and the pass's
// own publication of the recorded revision settles it (confirmPublished).
func processSizeObservation(wanted map[string]string, recorded, bucket *apppolicy.Policy, objectPresent, landed bool, now time.Time) psEvent {
	if !objectPresent {
		return psEvent{Kind: psSeenAbsent, WantedEmpty: len(wanted) == 0, Now: now}
	}
	if recorded == nil || bucket == nil {
		return psEvent{}
	}
	missing, extra := psDiff(wanted, recorded.ProcessSizes)
	switch {
	case len(extra) > 0:
		return psEvent{Kind: psSeenRecordedExtra, Missing: missing, Extra: extra, Now: now}
	case len(missing) > 0:
		return psEvent{Kind: psSeenRecordedMissing, Missing: missing, Now: now}
	}
	if missing, extra = psDiff(wanted, bucket.ProcessSizes); len(missing)+len(extra) > 0 {
		return psEvent{Kind: psSeenBucketDiffers, Missing: missing, Extra: extra, Now: now}
	}
	if !landed {
		return psEvent{}
	}
	return psEvent{Kind: psSeenMatch, Now: now}
}

// policyLanded reports verified evidence that the bucket carries the
// revision r's row records: an object that verifies, at the row's revision,
// with the row's payload. Only then may an observation settle a state
// (psSeenMatch).
func policyLanded(r policyBaseRead) bool {
	return r.bucket != nil && r.row.Revision != 0 && r.bucket.Revision == r.row.Revision && samePolicyPayload(r.wire, r.row.Wire)
}

// processSizeSettleMark is the synced mark the re-sign pass makes, under
// the policy lock, before an observation of its own settles a state
// (psSeenMatch, policyLanded); the GET never makes it (ruling F1).
// Published is the object put AND the row marked synced
// (confirmPublished), so a row still pending for the revision the bucket
// carries, or marked with another ETag, is marked with the bucket's before
// the state moves. An error leaves the state as it is.
func (s *Server) processSizeSettleMark(ctx context.Context, acct *Account, app string, r policyBaseRead) error {
	if !r.row.Pending && r.row.SyncedETag == r.etag {
		return nil
	}
	if err := s.store.SyncedAppPolicyContext(ctx, acct.ID, app, r.row.Revision, r.etag); err != nil {
		return fmt.Errorf("mark revision %d published: %w", r.row.Revision, err)
	}
	return nil
}

// policyRecorded is the policy r's console builds on, nil when the read
// chose none: the recorded content, or the bucket's record where the base
// rules adopt it (readPolicyBase). The pass has then recorded it; the GET
// sees what a write would record.
func policyRecorded(r policyBaseRead) *apppolicy.Policy {
	if r.base.Revision == 0 {
		return nil
	}
	return &r.base
}

// applyProcessSizeEvent puts ev through nextProcessSizePublication and
// stores the result: it reads the stored state, applies ev, and writes by
// compare-and-set on the state it read. After a lost swap it reads again
// and applies ev to what it finds, up to psConfirmAttempts. It returns the
// state it left and what the matrix asks of the caller. A result equal to
// the stored state writes nothing.
func (s *Server) applyProcessSizeEvent(ctx context.Context, lifetime string, ev psEvent) (psPublication, []psAction, error) {
	for attempt := 0; attempt < psConfirmAttempts; attempt++ {
		was, err := s.store.ProcessSizePublication(ctx, lifetime)
		if err != nil {
			return psPublication{}, nil, err
		}
		next, actions := nextProcessSizePublication(was, ev)
		if psSame(was, next) {
			return was, actions, nil
		}
		swapped, err := s.store.CompareAndSetProcessSizePublication(ctx, lifetime, was, next)
		if err != nil {
			return was, nil, err
		}
		if swapped {
			return next, actions, nil
		}
	}
	return psPublication{}, nil, errProcessSizePublicationMoved
}

// ---- the policy GET ---------------------------------------------------------

// processSizeSeen is what a policy GET read of the app's process sizes
// before it read the bucket: the table and the stored state its
// compare-and-set is on. lifetime is "" when there is nothing to observe.
// tracked is the app's marker (ruling F2), which decides whether the reply
// shows the process-size fields at all.
type processSizeSeen struct {
	lifetime string
	wanted   map[string]string
	was      psPublication
	tracked  bool
}

// processSizeSeenBefore reads, for a GET and BEFORE the GET reads the
// bucket, the app's lifetime with its tracked marker, and for a tracked
// app its publication state and then its table (processSizeStateThenTable):
// a write that lands after the state read moves the stored state, so the
// GET's compare-and-set loses and its older view of the table or the bucket
// changes nothing. An untracked app reads neither table (ruling F2), and
// an app with no lifetime observes nothing. A marker read that fails is
// logged and returned, as a tracked app's read that fails is: the GET
// refuses rather than show a state it could not read as none (Review C R3
// P2-2), since an app it could not tell untracked may owe a clear (Review
// C R4 #2).
func (s *Server) processSizeSeenBefore(ctx context.Context, acct *Account, app string) (processSizeSeen, error) {
	_, trashed, tracked, err := s.store.AppLifetimeTracked(ctx, acct.ID, app)
	switch {
	case errors.Is(err, errAppLifetimeNone):
		return processSizeSeen{}, nil
	case err != nil:
		s.policyLogf("console: app policy %s/%s: process sizes: %v", acct.Sqid, app, err)
		return processSizeSeen{}, err
	case !tracked || trashed:
		return processSizeSeen{}, nil
	}
	lifetime, was, sizes, err := s.processSizeStateThenTable(ctx, acct, app, s.processSizeHooks.getStateRead)
	if err != nil {
		s.policyLogf("console: app policy %s/%s: process sizes: %v", acct.Sqid, app, err)
		return processSizeSeen{}, err
	}
	return processSizeSeen{lifetime: lifetime, wanted: sizes, was: was, tracked: true}, nil
}

// processSizesTracked reports whether an app is tracked (Paul's ruling F2,
// 2026-12-08), given its lifetime's marker as read with its policy row
// (marked: a size was set or adopted, and never unset) and the process
// sizes of the policy it builds on (base): marked, or base carries a size, which the table must then be the authority over (a
// record adopted where the marker was not written, or a recreated app's
// predecessor's policy). An untracked app is written and re-signed
// exactly as before #1743, reading neither the wanted table nor the
// publication state, so neither can stop its renewal. A console that
// ignores process sizes tracks nothing.
func (s *Server) processSizesTracked(marked bool, base map[string]string) bool {
	return !s.processSizesIgnored() && (marked || len(base) > 0)
}

// processSizeStateThenTable reads what an observer of a tracked app
// compares, in the order that makes its compare-and-set whole: the app's
// lifetime, the stored publication state, and only then the table. Every
// write of the table moves the state's revision in the same transaction
// (the door's), so a table write that lands after the state read is caught
// by the compare-and-set on that state; read the other way round, a clear
// could commit between the two and the observer would hold a wanted set
// the state it compares no longer belongs to. between is a test seam,
// called after the state read. lifetime is "" with a nil error when there
// is nothing to observe: no live app, an app replaced between the reads,
// or a console that ignores process sizes.
func (s *Server) processSizeStateThenTable(ctx context.Context, acct *Account, app string, between func(sqid, app string)) (lifetime string, was psPublication, sizes map[string]string, err error) {
	if s.processSizesIgnored() {
		return "", psPublication{}, nil, nil
	}
	lifetime, trashed, err := s.store.AppLifetime(ctx, acct.ID, app)
	if errors.Is(err, errAppLifetimeNone) || (err == nil && trashed) {
		return "", psPublication{}, nil, nil
	}
	if err != nil {
		return "", psPublication{}, nil, err
	}
	if was, err = s.store.ProcessSizePublication(ctx, lifetime); err != nil {
		return "", psPublication{}, nil, fmt.Errorf("publication state: %w", err)
	}
	if between != nil {
		between(acct.Sqid, app)
	}
	sizes, now, err := s.policyProcessSizes(ctx, acct, app)
	if err != nil {
		return "", psPublication{}, nil, err
	}
	if now != lifetime {
		return "", psPublication{}, nil, nil
	}
	return lifetime, was, sizes, nil
}

// processSizeObserveRead stores what a GET saw: the observation of r
// applied to the state read before it, written by compare-and-set on that
// state. The GET only detects (Paul's ruling F1, 2026-12-08): it stores a
// drop, a removal or an absence, and never settles a state or marks a row
// synced, since it holds no policy lock and its evidence can be overtaken
// by a re-sign of the same revision (Review C R2). A matching observation
// is therefore no event here; the re-sign pass and the writers settle,
// under the policy lock. The GET repairs nothing, so the matrix's actions
// are not looked at. On a lost swap it writes nothing and does not try
// again: a writer got there first, and the reply shows the stored state.
// An app with no process size in its table, its state or its policy is not
// observed at all.
func (s *Server) processSizeObserveRead(ctx context.Context, acct *Account, app string, seen processSizeSeen, r policyBaseRead) {
	if seen.lifetime == "" || (len(seen.wanted) == 0 && seen.was.State == psStateNone && len(r.base.ProcessSizes) == 0) {
		return
	}
	if f := s.processSizeHooks.getObserve; f != nil {
		f(acct.Sqid, app)
	}
	ev := processSizeObservation(seen.wanted, policyRecorded(r), r.bucket, r.etag != "", policyLanded(r), s.now())
	if ev.Kind == psSeenMatch {
		return
	}
	next, _ := nextProcessSizePublication(seen.was, ev)
	if psSame(seen.was, next) {
		return
	}
	if s.psBeforePersist != nil {
		s.psBeforePersist()
	}
	swapped, err := s.store.CompareAndSetProcessSizePublication(ctx, seen.lifetime, seen.was, next)
	switch {
	case err != nil:
		s.policyLogf("console: app policy %s/%s: publication state %s: %v", acct.Sqid, app, next.State, err)
	case !swapped:
		s.policyLogf("console: app policy %s/%s: the publication state moved during the read; left as stored", acct.Sqid, app)
	}
}

// ---- the re-sign pass -------------------------------------------------------

// resignProcessSizes is what the pass knows of one app's process sizes
// after its base read. tracked is false for an untracked app
// (processSizesTracked), and on a console that ignores process sizes: the
// pass then re-signs it exactly as before.
type resignProcessSizes struct {
	tracked  bool
	lifetime string
	wanted   map[string]string
	ev       psEvent
	actions  []psAction
}

// has reports whether the matrix asked for a.
func (o resignProcessSizes) has(a psAction) bool { return slices.Contains(o.actions, a) }

// resignProcessSizeObservation decides from r alone whether the app is
// tracked (processSizesTracked: the marker read with the policy row, or a
// base that carries a size). An untracked app reads nothing more and is
// re-signed as before #1743. For a tracked app it reads the table and the
// state, stores the observation of r and returns what the matrix asks. A
// failure to read or store is returned, and the pass stops this app before
// it signs (Review C P1-1): a tracked app fails closed, since re-signing
// its recorded policy blind would publish past a repair it could not
// record.
func (s *Server) resignProcessSizeObservation(ctx context.Context, acct *Account, app string, r policyBaseRead) (resignProcessSizes, error) {
	if !s.processSizesTracked(r.row.ProcessSizesTracked, r.base.ProcessSizes) {
		return resignProcessSizes{}, nil
	}
	// The state, then the table, as the GET reads them. The pass also holds
	// the app's name lock, which every writer of the table holds, so no
	// table write lands between this read and its writes below.
	lifetime, pub, sizes, err := s.processSizeStateThenTable(ctx, acct, app, nil)
	if err != nil {
		return resignProcessSizes{}, fmt.Errorf("process sizes: %w", err)
	}
	if lifetime == "" {
		return resignProcessSizes{}, nil
	}
	o := resignProcessSizes{tracked: true, lifetime: lifetime, wanted: sizes}
	o.ev = processSizeObservation(sizes, policyRecorded(r), r.bucket, r.etag != "", policyLanded(r), s.now())
	if next, _ := nextProcessSizePublication(pub, o.ev); o.ev.Kind == psSeenMatch && !psSame(pub, next) {
		if err := s.processSizeSettleMark(ctx, acct, app, r); err != nil {
			// The state stays open; the pass publishes the recorded revision
			// as for any other app, and confirmPublished settles it.
			s.policyLogf("console: app policy %s/%s: re-sign: settle the publication state: %v", acct.Sqid, app, err)
			o.ev = psEvent{}
		}
	}
	if _, o.actions, err = s.applyProcessSizeEvent(ctx, lifetime, o.ev); err != nil {
		return resignProcessSizes{}, fmt.Errorf("store the publication state: %w", err)
	}
	return o, nil
}

// resignRepairStarted stores, before a repair's publication, that it began
// at rev (psRepairStarted). A state the matrix does not move stays as it
// is. A failure is returned and the pass publishes nothing for the app
// (Review C P1-1): a repair is durably recorded before it is published, so
// a lost swap never leaves the state dropped.
func (s *Server) resignRepairStarted(ctx context.Context, lifetime string, rev uint64) error {
	if _, _, err := s.applyProcessSizeEvent(ctx, lifetime, psEvent{Kind: psRepairStarted, Revision: rev, Now: s.now()}); err != nil {
		return fmt.Errorf("store the repair at revision %d: %w", rev, err)
	}
	return nil
}

// processSizeEntries is entries (worker=size) as an audit row names them:
// "sidekiq 12g, mail-jobs 8g".
func processSizeEntries(entries []string) string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = strings.Replace(e, "=", " ", 1)
	}
	return strings.Join(out, ", ")
}

// processSizeRemovedDetail is PZ-38 for the entries (worker=size) a policy
// carried and the table did not, removed at rev.
func processSizeRemovedDetail(removed []string, rev uint64) string {
	return pzFill(processSizeRemovedMsg, "{removed}", processSizeEntries(removed), "{revision}", strconv.FormatUint(rev, 10))
}

// processSizeRepairDetail is the audit row of the repair ev asks for, at
// rev: PZ-38 naming what the recorded policy carried and the table did not,
// PZ-28 naming the wanted entries the recorded policy lacked, and PZ-60
// naming both when the repair does both (a worker published at another
// size is removed at that size and put back at the wanted one).
func processSizeRepairDetail(ev psEvent, wanted map[string]string, rev uint64) string {
	sizes := make([]string, len(ev.Missing))
	for i, worker := range ev.Missing {
		sizes[i] = worker + " " + wanted[worker]
	}
	switch {
	case len(ev.Extra) > 0 && len(sizes) > 0:
		return pzFill(processSizeRemovedRepublishedMsg, "{removed}", processSizeEntries(ev.Extra),
			"{sizes}", strings.Join(sizes, ", "), "{revision}", strconv.FormatUint(rev, 10))
	case len(ev.Extra) > 0:
		return processSizeRemovedDetail(ev.Extra, rev)
	}
	return pzFill(processSizeRepublishedMsg, "{sizes}", strings.Join(sizes, ", "), "{revision}", strconv.FormatUint(rev, 10))
}

// republishProcessSizes is the pass's psRepublishNext: the recorded policy
// p with the table's set, signed at the next revision; the revision, the
// audit row and the state (psRepairStarted) in one transaction; then the
// publication and confirmPublished. A transaction that fails leaves no
// audit row, no revision and the state as the observation stored it. A
// failed synced mark is returned, as the same-revision path returns it.
// announce is publishPolicy's landed: the repair changed what the bucket
// holds, or may have, so the caller (resignAppPolicy) moves the app-policy
// token (#1357) once the mutation has settled, refused or not, and boxes
// take it now rather than at the backstop (branch review R1).
func (s *Server) republishProcessSizes(ctx context.Context, acct *Account, app string, hold policyHolding, r policyBaseRead, p apppolicy.Policy, o resignProcessSizes) (announce bool, err error) {
	next := r.next
	p.ProcessSizes = maps.Clone(o.wanted)
	if len(p.ProcessSizes) == 0 {
		p.ProcessSizes = nil
	}
	p.Revision, p.SignedAt = next, time.Now().UTC()
	_, done, ref := s.policyAttempt(ctx, hold)
	if ref != nil {
		return false, errPolicyResignLost
	}
	wire, err := apppolicy.Sign(s.cfg.Key, p)
	done()
	if err != nil {
		return false, fmt.Errorf("sign repaired revision %d: %w", next, err)
	}
	now := s.now()
	audit := policyAuditEvent{AccountID: acct.ID, App: app, Address: processSizeRepairActor, Action: policyAuditAction, At: now,
		Detail: processSizeRepairDetail(o.ev, o.wanted, next)}
	if err := s.recordPolicyTracked(ctx, acct, app, policyRecording{lifetime: o.lifetime, rev: next, wire: wire, repair: true, audit: &audit}, now); err != nil {
		return false, fmt.Errorf("record repaired revision %d: %w", next, err)
	}
	// The content this holding builds on is now the table's.
	s.markPolicyTouched(acct.Sqid+"/"+app, hold.n)
	newETag, announce, ref := s.publishPolicy(ctx, acct, app, hold, wire, next, r.etag)
	_, markErr := s.confirmPublished(ctx, acct, app, o.lifetime, next, newETag, refusalErr(ref))
	switch {
	case markErr != nil:
		return announce, fmt.Errorf("mark repaired revision %d published: %w", next, markErr)
	case ref == nil:
		return announce, nil
	case ref.Msg == policyLeaseLostMsg:
		return announce, errPolicyResignLost
	}
	return announce, fmt.Errorf("publish repaired revision %d: %w", next, errors.New(ref.Msg))
}
