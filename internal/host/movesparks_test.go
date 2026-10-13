package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/provision"
)

// The target's staging park after the commit and the close (moves spec §7.9
// steps 4 and 5; Plan 5 Task 3). The fixture is the source's finalization
// harness (newFinalHarness: a landing driven to restored, the source box ie
// with its real registry row and artifacts), given a probe so that the
// TARGET box (uk) probes, commits and opens through Plan 3's committed arm,
// not by hand. Both boxes run the real park engine over the fake versioned
// buckets with one fake lease table. Nothing in production runs the
// source region's acknowledgement yet (C4's regional runner), so
// regionalAck stands in for it.

func newCloseHarness(t *testing.T, opts ...p1Option) *finalHarness {
	t.Helper()
	h := newFinalHarness(t, opts...)
	if _, err := provision.SetRecordMove(context.Background(), h.s, "bab", "app", p1Host, func(rec *provision.Record) error {
		rec.Move.CutAttempts = 2
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := &probeLog{t: t, h: h.landingHarness}
	h.probe, h.probeLive = p.wake, p.liveProbe
	h.ownAuthorize = true
	return h
}

// chore finds the op's park-replica in region: the staging lane when lane
// is true, the location otherwise.
func (h *finalHarness) chore(t *testing.T, region string, lane bool) *hostclaim.Obligation {
	t.Helper()
	for _, o := range h.claim(t).Obligations {
		if o.Op == p1ID && o.Kind == "park-replica" && o.Region == region && o.Park != nil && isStagingLocation(o.Park.Location) == lane {
			return &o
		}
	}
	return nil
}

// regionalAck is C4's regional runner for the source region: the park
// engine over data-ie, run once at the harness's clock.
func (h *finalHarness) regionalAck(t *testing.T, o *hostclaim.Obligation) error {
	t.Helper()
	e := park.Engine{Store: h.vs, Claims: h.s, Bucket: "data-ie", Region: "ie", Leases: h.leases, Now: h.clock.Now,
		NewID: obligationID, View: sourceTestView, Authorize: sourceTestAuthorize}
	return e.Run(context.Background(), park.Work{Host: p1Host, ID: o.ID, Op: p1ID})
}

// clockTo moves the harness's clock to at, never back.
func (h *finalHarness) clockTo(t *testing.T, at time.Time) {
	t.Helper()
	if d := at.Sub(h.clock.now); d > 0 {
		h.clock.Advance(d)
	}
	if h.clock.now.After(at.Add(time.Second)) {
		t.Fatalf("fixture: the clock is already at %v, past %v", h.clock.now, at)
	}
}

// clockPast moves the harness's clock past at, if it is not there already.
func (h *finalHarness) clockPast(at time.Time) {
	if d := at.Sub(h.clock.now); d >= 0 {
		h.clock.Advance(d + time.Second)
	}
}

// committedAndOpen asserts the target committed and opened the landing.
func (h *finalHarness) committedAndOpen(t *testing.T) {
	t.Helper()
	m := h.read(t, p1Host).Move
	if m == nil || m.State != provision.MoveCommitted || m.OpenedAt == nil {
		t.Fatalf("the target did not commit and open: %+v", m)
	}
	if c := h.claim(t); c.Op.Kind != hostclaim.KindLanding || c.Op.Phase != hostclaim.PhaseCommitted || c.Op.ID != p1ID {
		t.Fatalf("the claim: %+v", c.Op)
	}
}

// notClosed asserts the move is still open on both halves.
func (h *finalHarness) notClosed(t *testing.T, why string) {
	t.Helper()
	if m := h.read(t, p1Host).Move; m == nil || m.State != provision.MoveCommitted {
		t.Fatalf("%s: the record closed: %+v", why, m)
	}
	if c := h.claim(t); c.Op.Kind != hostclaim.KindLanding || c.Op.Phase != hostclaim.PhaseCommitted || c.Op.ID != p1ID {
		t.Fatalf("%s: the claim was released: %+v", why, c.Op)
	}
}

// done asserts the close: the claim serving under the target with this
// move recorded as released and nothing owed, the record at rest in uk with
// LastMove done.
func (h *finalHarness) done(t *testing.T) {
	t.Helper()
	rec := h.read(t, p1Host)
	if rec.Move != nil || rec.Region != "uk" || rec.LastMove == nil || rec.LastMove.ID != p1ID || rec.LastMove.Outcome != "done" {
		t.Fatalf("the record after the close: region %s move %+v last %+v", rec.Region, rec.Move, rec.LastMove)
	}
	c := h.claim(t)
	if c.Op.Kind != hostclaim.KindServing || c.Op.Exec != "uk-box" || hostclaim.RequireReleasedMove(p1ID)(c) != nil || len(c.Obligations) != 0 {
		t.Fatalf("the claim after the close: %+v obligations %+v", c.Op, c.Obligations)
	}
}

// TestStagingParkAcknowledgesAtSealBoundPlusH (Review Focus 1, witness
// wStagingScopeDeadline; §7.9 step 4, K6): the commit queues the lane's
// park scoped to the seal's bound T, and the target runs it through
// laneParkTarget. At T + 16 min the run is ErrPending and nothing is
// acknowledged; a restarted worker at T + 17 min + 1 s acknowledges, and
// the scope it acknowledged is still T's (quiet_after = T + H).
func TestStagingParkAcknowledgesAtSealBoundPlusH(t *testing.T) {
	h := newCloseHarness(t)
	h.land(t)
	h.committedAndOpen(t)
	seal, err := journalledSeal(h.claim(t))
	if err != nil {
		t.Fatal(err)
	}
	bound := seal.Bound()
	o := h.chore(t, "uk", true)
	if o == nil {
		t.Fatal("the commit queued no staging park")
	}
	if want := moves.StagingScope(p1Host, p1ID, h.inc, bound); *o.Park != want || o.Owner != "region:uk" {
		t.Fatalf("the staging park %+v %+v, want %+v", o, o.Park, want)
	}
	// The first pass archived the lane; nothing is acknowledged yet.
	lane := moves.ScopeLocation(p1Host, p1ID) + "/"
	for k := range h.f.buckets["data-uk"] {
		if strings.HasPrefix(k, lane) {
			t.Fatalf("the lane still holds %s after the target's pass", k)
		}
	}
	// T + 16 min: the engine answers ErrPending, and the pass acknowledges
	// nothing.
	h.clockTo(t, bound.Add(16*time.Minute))
	e := park.Engine{Store: h.vs, Claims: h.s, Bucket: "data-uk", Region: "uk", Leases: h.leases, Now: h.clock.Now,
		NewID: obligationID, View: standInView("uk", roleTarget, h.read(t, p1Host).Move), Authorize: func(context.Context, hostclaim.Observed, hostclaim.Obligation) error { return nil }}
	if err := e.Run(context.Background(), park.Work{Host: p1Host, ID: o.ID, Op: p1ID}); !errors.Is(err, park.ErrPending) {
		t.Fatalf("at T + 16 min the run answered %v, want ErrPending", err)
	}
	h.land(t)
	if again := h.chore(t, "uk", true); again == nil || !again.Park.EvidenceAt.Equal(bound) {
		t.Fatalf("at T + 16 min: %+v", again)
	}
	// A restarted target at T + 17 min + 1 s acknowledges.
	h.freshTarget()
	h.clockTo(t, bound.Add(park.SignatureAge+moves.ParkRequestLimit+time.Second))
	h.land(t)
	if again := h.chore(t, "uk", true); again != nil {
		t.Fatalf("the staging park is still owed past T + H: %+v", again)
	}
	if q := h.claim(t).QuietAfter["uk"]; !q.Equal(bound.Add(park.SignatureAge + moves.ParkRequestLimit)) {
		t.Fatalf("quiet_after %v, want T + H = %v", q, bound.Add(park.SignatureAge+moves.ParkRequestLimit))
	}
	if n := len(h.vs.callsOn("copy-version data-uk/parked/" + h.inc + "/" + p1Host + "/" + o.Retirement + "/moves/")); n == 0 {
		t.Fatal("nothing was archived under the lane's retirement")
	}
}

// TestCloseWaitsForBothObligations (§7.9 step 5): with the target open and
// the source parked, the close still waits while the source region's
// location park is owed; once both parks are acknowledged the claim is
// serving under uk-box and the record at rest in uk.
func TestCloseWaitsForBothObligations(t *testing.T) {
	h := newCloseHarness(t)
	h.land(t)
	h.committedAndOpen(t)
	h.sourcePass(t)
	if m := h.read(t, p1Host).Move; m.SourceParkedAt == nil {
		t.Fatalf("the source did not finalize: %+v", m)
	}
	h.land(t)
	h.notClosed(t, "both parks owed")
	// Past the staging lane's horizon the target acknowledges it; the
	// source's location park is still owed (no regional runner ran it).
	lane := h.chore(t, "uk", true)
	h.clockPast(lane.Park.EvidenceAt.Add(park.SignatureAge + lane.Park.RequestLimit))
	h.land(t)
	if h.chore(t, "uk", true) != nil {
		t.Fatal("the staging park was not acknowledged")
	}
	src := h.chore(t, "ie", false)
	if src == nil {
		t.Fatal("fixture: the source's location park was acknowledged by the finalization")
	}
	h.land(t)
	h.notClosed(t, "the source's location park owed")
	// The source region's runner acknowledges after its horizon; then the
	// target's next pass closes.
	h.clockPast(src.Park.EvidenceAt.Add(park.SignatureAge + src.Park.RequestLimit))
	if err := h.regionalAck(t, src); err != nil {
		t.Fatalf("the source region's acknowledgement: %v", err)
	}
	if h.chore(t, "ie", false) != nil {
		t.Fatal("the source's location park was not acknowledged")
	}
	h.land(t)
	h.done(t)
	// A further pass of either box changes nothing.
	before := h.claim(t).Gen
	h.land(t)
	h.sourcePass(t)
	if after := h.claim(t).Gen; after != before {
		t.Fatalf("a pass after the close wrote the claim (%d to %d)", before, after)
	}
}

// TestCloseIsRecordFirst (§7.5, §19 K8 as Paul's ruling M4 amends them):
// the close clears the record before it releases the claim. A crash between
// leaves the record at rest with LastMove done and the claim
// landing/committed with nothing owed; no new move can start (the claim is
// not serving), and no box pass writes the claim again: the release is the
// console's recovery pass (TestBoxClosesAreRecordFirst; the console's
// TestRecordFirstCloseCrashIsFinishedByThePass). Without a crash the same
// pass releases.
func TestCloseIsRecordFirst(t *testing.T) {
	h := newCloseHarness(t)
	h.land(t)
	h.sourcePass(t)
	h.clock.Advance(24 * time.Hour)
	if err := h.regionalAck(t, h.chore(t, "ie", false)); err != nil {
		t.Fatal(err)
	}
	h.landAt = "after-close-record"
	h.crashLand(t)
	rec := h.read(t, p1Host)
	if rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != "done" {
		t.Fatalf("the record did not close first: %+v %+v", rec.Move, rec.LastMove)
	}
	c := h.claim(t)
	if c.Op.Kind != hostclaim.KindLanding || c.Op.Phase != hostclaim.PhaseCommitted || c.Op.ID != p1ID {
		t.Fatalf("the claim at the crash point: %+v", c.Op)
	}
	if err := hostclaim.StartGuard(c, []string{"uk"}, []string{"uk-box"}, ""); err == nil {
		t.Fatal("a new operation could start over the unreleased claim")
	}
	gen := c.Gen
	h.freshTarget()
	h.land(t)
	if after := h.claim(t).Gen; after != gen {
		t.Fatalf("a box pass after the record's close wrote the claim (%d to %d)", gen, after)
	}

	// Without the crash, the pass that closes the record releases.
	h2 := newCloseHarness(t)
	h2.land(t)
	h2.sourcePass(t)
	h2.clock.Advance(24 * time.Hour)
	if err := h2.regionalAck(t, h2.chore(t, "ie", false)); err != nil {
		t.Fatal(err)
	}
	h2.land(t)
	h2.done(t)
}

// Any participant that sees both stamps and nothing owed closes (§7.9 step
// 5): the source's pass that stamps source_parked_at closes too when the
// target has opened and both parks are already acknowledged.
func TestTheSourceClosesWhenItFinishesLast(t *testing.T) {
	h := newCloseHarness(t)
	h.landFault = func(point string) error {
		if point == "after-close-record" {
			t.Fatal("the target closed before the source parked")
		}
		return nil
	}
	h.land(t)
	h.committedAndOpen(t)
	h.clock.Advance(24 * time.Hour)
	h.land(t)
	if h.chore(t, "uk", true) != nil {
		t.Fatal("the staging park was not acknowledged")
	}
	h.notClosed(t, "the source has not parked")
	// The source's location park is acknowledged in the finalization's own
	// run, past its horizon; the same pass stamps and closes.
	h.sourcePass(t)
	h.done(t)
}

// K9: the console's commit (Task 7a) builds its scopes from the record and
// the claim alone, through moves.CommitScopes with FlippedAt, so whichever
// of the box and the console commits first writes the same obligations,
// byte for byte, and the other's replay is no change.
func TestConsoleCommitMatchesTheBoxs(t *testing.T) {
	h, _ := probedLanding(t)
	var pre *hostclaim.Claim
	h.landFault = func(point string) error {
		switch point {
		case "before-commit":
			pre = h.claim(t)
		case "after-claim-committed":
			return errCrash
		}
		return nil
	}
	h.land(t)
	if pre == nil || pre.Op.Phase != hostclaim.PhaseLandingProbed {
		t.Fatalf("fixture: the claim before the commit: %+v", pre)
	}
	box := h.claim(t)
	if box.Op.Phase != hostclaim.PhaseCommitted {
		t.Fatalf("the box did not commit the claim: %+v", box.Op)
	}
	rec := h.read(t, p1Host)
	source, staging, err := moves.CommitScopes(pre, rec.Move.FlippedAt)
	if err != nil {
		t.Fatal(err)
	}
	var minted []string
	for _, o := range box.Obligations[len(pre.Obligations):] {
		minted = append(minted, o.ID, o.Retirement)
	}
	newID := func() string {
		if len(minted) == 0 {
			t.Fatal("the console's commit minted more ids than the box's")
		}
		id := minted[0]
		minted = minted[1:]
		return id
	}
	console := pre
	if err := hostclaim.Commit(p1ID, rec.Move.From, pre.Op.Intent["source"], rec.Move.To, source, staging, newID)(console); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(console.Obligations)
	want, _ := json.Marshal(box.Obligations)
	if !bytes.Equal(got, want) || len(minted) != 0 {
		t.Fatalf("the console's commit queues\n%s\nthe box's\n%s", got, want)
	}
	// Without the flip's time there is no source scope (H7).
	if _, _, err := moves.CommitScopes(pre, nil); err == nil {
		t.Fatal("scopes without the flip")
	}
}

// Carried follow-up (d) (Plan 3 Task 8; Task 3 rulings): the finalization's
// moves-owned rename runs inside the host guard with the claim and the
// record read fresh there, so authority that changes before it renames
// nothing at the live paths and journals no plan.
func TestSourceFinalizationRenameIsGuarded(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, h *finalHarness){
		"the claim's executor is this box again": func(t *testing.T, h *finalHarness) {
			rewriteP1Claim(t, h.s, func(c *hostclaim.Claim) { c.Op.Exec = "ie-box" })
		},
		"the claim has released the move": func(t *testing.T, h *finalHarness) {
			rewriteClaimOp(t, h.s, func(op *hostclaim.Op) {
				*op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: "uk-box", Journal: map[string]string{}}
			})
		},
		"the inventory claims a path": func(t *testing.T, h *finalHarness) {
			rewriteP1Claim(t, h.s, func(c *hostclaim.Claim) {
				if c.Inventory == nil {
					c.Inventory = map[string]hostclaim.InventoryEntry{}
				}
				c.Inventory["ie-box"] = hostclaim.InventoryEntry{Layout: "flat", Paths: map[string]uint64{p1Host + ".db": 9}}
			})
		},
		"the record is no longer this commit": func(t *testing.T, h *finalHarness) {
			if _, err := provision.SetRecordMove(context.Background(), h.s, "bab", "app", p1Host, func(rec *provision.Record) error {
				rec.Move.ID = p1ID2
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFinalHarness(t)
			h.commit(t)
			changed := false
			inner := h.cfg.finalFault
			h.cfg.finalFault = func(point string) error {
				if point == "after-"+finalStepInstallation && !changed {
					changed = true
					change(t, h)
				}
				return inner(point)
			}
			h.sourcePass(t)
			if !changed {
				t.Fatalf("the rename's guard point was never reached: %v", h.finalHits)
			}
			want := []string{p1Host + ".db", p1Host + ".db.gen", p1Host + ".db.corrupt", p1Host, p1Host + ".env", p1Host + ".config.env", p1Host + "-sidecar.env", filepath.Join(".moves", p1Host, p1ID)}
			if got := h.live(t); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("live paths moved: %v, want %v", got, want)
			}
			if got := h.parked(t); len(got) != 0 {
				t.Fatalf("parked: %v", got)
			}
			if j := h.sourceJournal(t); j.Done(finalStepLocal+"-plan") || j.Done(finalStepLocal) {
				t.Fatalf("a plan was journalled: %v", j.Steps)
			}
		})
	}
}
