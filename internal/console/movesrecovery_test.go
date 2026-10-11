package console

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

// The console's move pass (moves Plan 5 Task 7; claim Plan 10's
// Recovery.Moves hook under the move-recovery grant). The decision table is
// tested on values; every action is then driven end to end through the real
// recovery pass (ControlWriter.RecoveryPass over hostops.Recovery.Pass) on a
// host-claim console whose move the door started.

// ---- the decision, on values ----

var mvT0 = time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)

func mvClaim(kind, phase string, mut ...func(*hostclaim.Claim)) *hostclaim.Claim {
	c := &hostclaim.Claim{Holder: &hostclaim.Holder{Incarnation: "inc"},
		Op: hostclaim.Op{Kind: kind, Phase: phase, ID: "mv", Exec: "ie-box", Participants: []string{"ie-box", "uk-box"}, StartedAt: mvT0,
			Intent: map[string]string{"source": "ie-box", "target": "uk-box"}}}
	for _, m := range mut {
		m(c)
	}
	return c
}

func mvRecord(state string, mut ...func(*provision.Record)) provision.Record {
	at := mvT0
	r := provision.Record{Region: "ie", Move: &provision.MoveState{ID: "mv", Incarnation: "inc", From: "ie", To: "uk", State: state, RequestedAt: mvT0}}
	switch state {
	case provision.MoveLanding, provision.MoveCommitted:
		r.Region = "uk"
		r.Move.FlippedAt = &at
	}
	if state == provision.MoveCommitted {
		r.Move.CommittedAt = &at
	}
	if state == provision.MoveRollingBack {
		r.Move.FlippedAt = &at
		r.Move.Rollback = &provision.MoveRollback{ID: "rb", TargetPhase: provision.RbTargetReleasing, SourcePhase: provision.RbSourceWaiting}
	}
	for _, m := range mut {
		m(&r)
	}
	return r
}

func mvAt(d time.Duration) *time.Time { t := mvT0.Add(d); return &t }

func TestRecoveryPassWritesOnlyDecidedHalves(t *testing.T) {
	now := mvT0.Add(time.Minute)
	for _, c := range []struct {
		name   string
		claim  *hostclaim.Claim
		rec    provision.Record
		action moveRecoveryAction
		half   hostops.MoveRecoveryClaimAction
	}{
		{"record landing, claim moving/sealed: the flip half", mvClaim(hostclaim.KindMoving, hostclaim.PhaseSealed), mvRecord(provision.MoveLanding), moveActClaim, hostops.RecoveryMoveFlip},
		{"record committed, claim landing/probed: the commit half", mvClaim(hostclaim.KindLanding, hostclaim.PhaseLandingProbed), mvRecord(provision.MoveCommitted), moveActClaim, hostops.RecoveryMoveCommit},
		{"record rolling_back, claim landing: the rollback half", mvClaim(hostclaim.KindLanding, "probing"), mvRecord(provision.MoveRollingBack), moveActClaim, hostops.RecoveryMoveRollback},
		{"record rolling_back, claim moving/sealed: RollBackFlipped (K22)", mvClaim(hostclaim.KindMoving, hostclaim.PhaseSealed), mvRecord(provision.MoveRollingBack), moveActClaim, hostops.RecoveryMoveRollback},
		{"record landing, claim landing: in step", mvClaim(hostclaim.KindLanding, "probing"), mvRecord(provision.MoveLanding), moveActNone, ""},
		{"record cutting, claim moving/sealed: no decision", mvClaim(hostclaim.KindMoving, hostclaim.PhaseSealed), mvRecord(provision.MoveCutting), moveActNone, ""},
		{"record committed, claim landing/probing: the claim is behind the probe", mvClaim(hostclaim.KindLanding, "probing"), mvRecord(provision.MoveCommitted), moveActNone, ""},
		{"record committed, claim landing/committed, stamps missing", mvClaim(hostclaim.KindLanding, hostclaim.PhaseCommitted), mvRecord(provision.MoveCommitted), moveActNone, ""},
		{"record landing without its flip stamp", mvClaim(hostclaim.KindMoving, hostclaim.PhaseSealed), mvRecord(provision.MoveLanding, func(r *provision.Record) { r.Move.FlippedAt = nil }), moveActNone, ""},
		{"record rolling_back in the target's region", mvClaim(hostclaim.KindLanding, "probing"), mvRecord(provision.MoveRollingBack, func(r *provision.Record) { r.Region = "uk" }), moveActNone, ""},
		{"record preparing, claim moving: nothing yet", mvClaim(hostclaim.KindMoving, hostclaim.PhaseMoving), mvRecord(provision.MovePreparing), moveActNone, ""},
		{"another move's record", mvClaim(hostclaim.KindMoving, hostclaim.PhaseSealed), mvRecord(provision.MoveLanding, func(r *provision.Record) { r.Move.ID = "other" }), moveActNone, ""},
		{"another incarnation's record", mvClaim(hostclaim.KindMoving, hostclaim.PhaseSealed), mvRecord(provision.MoveLanding, func(r *provision.Record) { r.Move.Incarnation = "old" }), moveActNone, ""},
		{"a relocating claim is region HA's", mvClaim(hostclaim.KindRelocating, "pinning"), mvRecord(provision.MoveRelocating), moveActNone, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := decideMoveRecovery(moveRecoveryInput{Now: now, Claim: c.claim, Rec: c.rec})
			if got.Action != c.action || got.Claim != c.half {
				t.Fatalf("decided %+v, want %s %s", got, c.action, c.half)
			}
		})
	}
}

// One eligible action per observation, in the brief's order: a pending
// claim half comes before the deadline, the deadline before a close, the
// lost target's stamp before the close it enables.
func TestRecoveryPassOneActionPerObservation(t *testing.T) {
	past := mvT0.Add(-time.Hour)
	// Flip half pending and the landing deadline passed: the half first.
	d := decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindMoving, hostclaim.PhaseSealed),
		Rec: mvRecord(provision.MoveLanding, func(r *provision.Record) { r.Move.LandingDeadline = &past })})
	if d.Action != moveActClaim || d.Claim != hostops.RecoveryMoveFlip {
		t.Fatalf("flip and deadline: %+v", d)
	}
	// With the claim in step, the deadline.
	d = decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindLanding, "probing"),
		Rec: mvRecord(provision.MoveLanding, func(r *provision.Record) { r.Move.LandingDeadline = &past })})
	if d.Action != moveActRecord || d.Record != hostops.RecoveryMoveDeadlineRollback {
		t.Fatalf("the deadline: %+v", d)
	}
	// The earlier of the cut and landing deadlines (J11).
	d = decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindLanding, "probing"),
		Rec: mvRecord(provision.MoveLanding, func(r *provision.Record) { r.Move.CutDeadline = &past; r.Move.LandingDeadline = mvAt(time.Hour) })})
	if d.Action != moveActRecord {
		t.Fatalf("the cut deadline: %+v", d)
	}
	// A lost, released target: the stamp, never the close it enables.
	lost := func(c *hostclaim.Claim) { c.Lost = []string{"uk-box"} }
	rb := func(r *provision.Record) {
		r.Move.Rollback.TargetPhase, r.Move.Rollback.SourcePhase = provision.RbTargetReleased, provision.RbSourceOpened
		r.Move.Rollback.RecoveredAt, r.Move.Rollback.OpenedAt = mvAt(0), mvAt(0)
	}
	d = decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindRestoring, hostclaim.PhaseOpened, lost), Rec: mvRecord(provision.MoveRollingBack, rb)})
	if d.Action != moveActStampLost {
		t.Fatalf("the lost target: %+v", d)
	}
	// A chore of the target's region still owed: neither.
	owed := func(c *hostclaim.Claim) {
		c.Obligations = []hostclaim.Obligation{{ID: "o", Op: "mv", Kind: "park-replica", Region: "uk", Owner: "region:uk"}}
	}
	d = decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindRestoring, hostclaim.PhaseOpened, lost, owed), Rec: mvRecord(provision.MoveRollingBack, rb)})
	if d.Action != moveActNone {
		t.Fatalf("the lost target with its region's chore owed: %+v", d)
	}
	// Every close waits for the op's chores (the grant's rule, M4).
	stamped := func(r *provision.Record) { r.Move.OpenedAt, r.Move.SourceParkedAt = mvAt(0), mvAt(0) }
	d = decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindLanding, hostclaim.PhaseCommitted, owed), Rec: mvRecord(provision.MoveCommitted, stamped)})
	if d.Action != moveActNone {
		t.Fatalf("a close with a chore owed: %+v", d)
	}
	d = decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindLanding, hostclaim.PhaseCommitted), Rec: mvRecord(provision.MoveCommitted, stamped)})
	if d.Action != moveActClose || d.Record != hostops.RecoveryMoveClose {
		t.Fatalf("the committed close: %+v", d)
	}
	for _, c := range []struct {
		claim *hostclaim.Claim
		rec   provision.Record
		want  hostops.MoveRecoveryRecordAction
	}{
		{mvClaim(hostclaim.KindRestoring, hostclaim.PhaseOpened), mvRecord(provision.MoveRollingBack, rb, func(r *provision.Record) { r.Move.Rollback.TargetParkedAt = mvAt(0) }), hostops.RecoveryMoveRolledBackClose},
		{mvClaim(hostclaim.KindReverting, hostclaim.PhaseOpened), mvRecord(provision.MoveReverting, func(r *provision.Record) { r.Move.ReopenedAt = mvAt(0) }), hostops.RecoveryMoveRevertClose},
	} {
		if d := decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: c.claim, Rec: c.rec}); d.Action != moveActClose || d.Record != c.want {
			t.Fatalf("%s/%s: %+v, want close %s", c.claim.Op.Kind, c.claim.Op.Phase, d, c.want)
		}
	}
	// An abort the console never closes (fix round 1, ruling 1): only the
	// source closes it, after it retired its own state. Due, it is at most
	// a page.
	if d := decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindMoving, hostclaim.PhaseAborting), Rec: mvRecord(provision.MoveAborting)}); d.Action != moveActAbortOverdue || d.Record != "" {
		t.Fatalf("a due abort: %+v, want only the overdue check", d)
	}
	// The record closed, the claim not released: the release.
	closed := func(r *provision.Record) {
		r.Move, r.LastMove = nil, &provision.MoveOutcome{ID: "mv", Outcome: "done", At: mvT0}
	}
	d = decideMoveRecovery(moveRecoveryInput{Now: mvT0, Claim: mvClaim(hostclaim.KindLanding, hostclaim.PhaseCommitted), Rec: mvRecord(provision.MoveCommitted, closed)})
	if d.Action != moveActClaim || d.Claim != hostops.RecoveryMoveRelease {
		t.Fatalf("the release from LastMove: %+v", d)
	}
}

// ---- the pass, end to end ----

// movePassWorld is a host-claim console whose move the request door
// started (j17StartedMove), with the console's own move pass bound as the
// Recovery.Moves hook, pages captured from the armed alert sinks, and the
// pass's clock under the test's control.
type movePassWorld struct {
	fx    *consoleFixture
	id    string
	auth  hostclaim.FenceAuthority
	clock time.Time
	mu    sync.Mutex
	pages []pagePayload
}

type pagePayload struct{ Kind, Level, Subject, Body string }

func newMovePassWorld(t *testing.T, fx *consoleFixture, id string) *movePassWorld {
	t.Helper()
	w := &movePassWorld{fx: fx, id: id, clock: time.Now().UTC()}
	fx.srv.movesClock = func() time.Time { w.mu.Lock(); defer w.mu.Unlock(); return w.clock }
	// As ConfigureClaimRuntime binds it: the lost target's stamp over the
	// conditional record store under the fixture's data boundary.
	records, err := hostops.NewConditionalRecordStore(fx.rel, fx.pub)
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.stampLostMoveTarget = func(ctx context.Context, host string, now time.Time) error {
		return hostops.StampLostMoveTargetParked(ctx, records, host, now)
	}
	alerting.Arm(&alerting.Sinks{WebhookURL: "http://pages.test/hook", Post: func(_ string, body []byte) error {
		var p pagePayload
		if err := json.Unmarshal(body, &p); err != nil {
			return err
		}
		w.mu.Lock()
		w.pages = append(w.pages, p)
		w.mu.Unlock()
		return nil
	}})
	t.Cleanup(func() { alerting.Arm(nil) })
	return w
}

func (w *movePassWorld) advance(d time.Duration) {
	w.mu.Lock()
	w.clock = w.clock.Add(d)
	w.mu.Unlock()
}

// pass runs one console recovery pass with only the moves hook live.
func (w *movePassWorld) pass(t *testing.T) {
	t.Helper()
	a := w.fx.srv.cfg.ClaimAuthority
	nop := func(context.Context) error { return nil }
	nopObs := func(context.Context, hostclaim.Observed) error { return nil }
	r := hostops.Recovery{Moves: w.fx.srv.movesRecovery, MoveFenceAuthority: w.auth,
		Controller: hostops.Controller{Store: w.fx.srv.cfg.Releases, Control: a.Control, Authority: a, Now: time.Now, NewID: claimOperationID},
		Purge:      nopObs, Placement: nopObs, SweepRecords: nop, SweepPurges: nop, SweepAdmissions: nop}
	if err := a.Control.RecoveryPass(context.Background(), r); err != nil {
		t.Fatalf("the recovery pass: %v", err)
	}
}

func (w *movePassWorld) claim(t *testing.T) *hostclaim.Claim {
	t.Helper()
	o, err := hostclaim.Read(context.Background(), w.fx.rel, "acme.go.tito.io")
	if err != nil || o.Absent {
		t.Fatalf("read the claim: %v", err)
	}
	return o.Claim
}

func (w *movePassWorld) record(t *testing.T) provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), w.fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil || rec == nil {
		t.Fatalf("read the record: %v", err)
	}
	return *rec
}

// setClaim rewrites the claim under the raw bucket, as a box would.
func (w *movePassWorld) setClaim(t *testing.T, mut func(*hostclaim.Claim)) {
	t.Helper()
	ctx := context.Background()
	obs, err := hostclaim.Read(ctx, w.fx.rel, "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hostclaim.Update(ctx, w.fx.rel, obs, func(c *hostclaim.Claim) error { mut(c); return nil }); err != nil {
		t.Fatalf("rewrite the claim: %v", err)
	}
}

func (w *movePassWorld) startEffect(t *testing.T) hostops.Effect {
	t.Helper()
	a, err := hostops.ReadAdmission(context.Background(), w.fx.rel, "bab", "titogo", claimMoveAppID)
	if err != nil {
		t.Fatal(err)
	}
	return a.Value.Effects[w.id]
}

// setStartEffect rewrites the move-start effect of the admission object.
func (w *movePassWorld) setStartEffect(t *testing.T, mut func(*hostops.Effect)) {
	t.Helper()
	ctx := context.Background()
	body, etag, err := w.fx.rel.Get(ctx, "apps/bab/titogo/admission.json")
	if err != nil {
		t.Fatal(err)
	}
	var a hostops.AppAdmission
	if err := json.Unmarshal(body, &a); err != nil {
		t.Fatal(err)
	}
	e := a.Effects[w.id]
	mut(&e)
	a.Effects[w.id] = e
	if body, err = json.Marshal(a); err != nil {
		t.Fatal(err)
	}
	if _, err := w.fx.rel.Put(ctx, "apps/bab/titogo/admission.json", body, etag); err != nil {
		t.Fatal(err)
	}
}

func (w *movePassWorld) paged(t *testing.T) []pagePayload {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]pagePayload(nil), w.pages...)
}

func startedMovePass(t *testing.T, code string) *movePassWorld {
	t.Helper()
	fx, _, _, id := j17StartedMove(t, code)
	return newMovePassWorld(t, fx, id)
}

func landingMovePass(t *testing.T, code string) *movePassWorld {
	t.Helper()
	fx, _, _ := j4LandingMove(t, code)
	return newMovePassWorld(t, fx, j17MoveState(t, fx).ID)
}

func newRollbackID(t *testing.T) string {
	t.Helper()
	id, err := moves.NewRollbackID(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestRecoveryPassRollsBackAtTheLandingDeadline: a landing past the earlier
// of its deadlines is rolled back by the record (one pass), and the claim
// follows on the next (the rollback half). Each pass writes one object.
func TestRecoveryPassRollsBackAtTheLandingDeadline(t *testing.T) {
	w := landingMovePass(t, "code-mvpass-deadline")
	claim := claimBytes(t, w.fx, "acme.go.tito.io")
	w.pass(t)
	if m := w.record(t).Move; m.State != provision.MoveLanding {
		t.Fatalf("rolled back before the deadline: %+v", m)
	}
	past := time.Now().UTC().Add(-time.Minute)
	j17SetRecord(t, w.fx, func(r *provision.Record) { r.Move.LandingDeadline = &past })
	w.pass(t)
	rec := w.record(t)
	if rec.Move.State != provision.MoveRollingBack || rec.Move.Rollback == nil || rec.Move.Rollback.Reason != provision.RollbackLandingDeadline || rec.Region != "ie" {
		t.Fatalf("the deadline's rollback: region %s %+v", rec.Region, rec.Move)
	}
	if claimBytes(t, w.fx, "acme.go.tito.io") != claim {
		t.Fatal("the pass that wrote the record wrote the claim too")
	}
	w.pass(t)
	c := w.claim(t)
	if c.Op.Kind != hostclaim.KindRestoring || c.Op.ID != w.id {
		t.Fatalf("the claim did not follow the rollback: %+v", c.Op)
	}
	if after := w.record(t); after.Move.Rollback.ID != rec.Move.Rollback.ID || after.RecordSeq != rec.RecordSeq {
		t.Fatalf("the claim's pass wrote the record: %+v", after.Move)
	}
}

// TestRecoveryPassSettlesAnOrphanStartThenReleases (K3): the request door's
// record write was lost, so the claim is moving/"" and the record carries no
// move, with the start effect uncertain. Under ten minutes the pass leaves
// it. After, it settles the start not-applied from record_seq (no handle),
// and on the next pass releases the claim to serving under the source. A
// landing orphan is paged once and never released.
func TestRecoveryPassSettlesAnOrphanStartThenReleases(t *testing.T) {
	w := startedMovePass(t, "code-mvpass-orphan")
	j17SetRecord(t, w.fx, func(r *provision.Record) { r.Move = nil })
	w.setStartEffect(t, func(e *hostops.Effect) { e.State, e.ResultReference = "uncertain", "" })
	w.pass(t)
	if c := w.claim(t); c.Op.Kind != hostclaim.KindMoving || w.startEffect(t).State != "uncertain" {
		t.Fatalf("acted inside ten minutes: claim %+v effect %+v", c.Op, w.startEffect(t))
	}
	w.setClaim(t, func(c *hostclaim.Claim) { c.Op.StartedAt = time.Now().UTC().Add(-11 * time.Minute) })
	w.pass(t)
	if e := w.startEffect(t); e.State != "complete" || e.ResultReference != "not-applied" {
		t.Fatalf("the start was not settled: %+v", e)
	}
	if c := w.claim(t); c.Op.Kind != hostclaim.KindMoving {
		t.Fatalf("the settling pass released too: %+v", c.Op)
	}
	w.pass(t)
	c := w.claim(t)
	if c.Op.Kind != hostclaim.KindServing || c.Op.Exec != "ie-box" || hostclaim.RequireReleasedMove(w.id)(c) != nil {
		t.Fatalf("the orphan was not released: %+v", c.Op)
	}
	if p := w.paged(t); len(p) != 0 {
		t.Fatalf("a moving orphan paged: %+v", p)
	}

	// A landing orphan pages once, and is left.
	l := landingMovePass(t, "code-mvpass-orphan-landing")
	j17SetRecord(t, l.fx, func(r *provision.Record) { r.Move = nil })
	before := claimBytes(t, l.fx, "acme.go.tito.io")
	l.pass(t)
	l.pass(t)
	if claimBytes(t, l.fx, "acme.go.tito.io") != before {
		t.Fatal("a landing orphan's claim was written")
	}
	p := l.paged(t)
	if len(p) != 1 || p[0].Level != alerting.LevelIncident || !strings.Contains(p[0].Subject, "acme.go.tito.io") || !strings.Contains(p[0].Body, l.id) {
		t.Fatalf("the landing orphan's pages: %+v", p)
	}
}

// oneBoxFenceAuthority is c7MoveAuthority with the one-box-region check the
// grant's Convert needs (the console's hostfence.ClaimFenceAuthority has
// both).
type oneBoxFenceAuthority struct{ c7MoveAuthority }

func (oneBoxFenceAuthority) CheckOneBoxRegion(context.Context, string, string) error { return nil }

// TestRecoveryPassConvertsAFencedSourceInTwoPasses (K13): a source
// terminated before the flip. The first pass writes the record's relocation
// decision, the second the claim's conversion to relocating.
func TestRecoveryPassConvertsAFencedSourceInTwoPasses(t *testing.T) {
	w := startedMovePass(t, "code-mvpass-convert")
	w.auth = oneBoxFenceAuthority{c7MoveAuthority{region: "ie"}}
	w.pass(t)
	if m := w.record(t).Move; m.State != provision.MovePreparing {
		t.Fatalf("converted with no fence: %+v", m)
	}
	terminatedSourceFence(t, w.fx, "ie-box", "uk-box")
	w.pass(t)
	if m := w.record(t).Move; m.State != provision.MoveRelocating {
		t.Fatalf("the decision pass: %+v", m)
	}
	if c := w.claim(t); c.Op.Kind != hostclaim.KindMoving {
		t.Fatalf("the decision pass converted the claim: %+v", c.Op)
	}
	w.pass(t)
	if c := w.claim(t); c.Op.Kind != hostclaim.KindRelocating || c.Op.Phase != "pinning" || c.Op.ID != w.id {
		t.Fatalf("the conversion pass: %+v", c.Op)
	}
	w.pass(t) // a relocating claim is region HA's: nothing
	if c := w.claim(t); c.Op.Kind != hostclaim.KindRelocating {
		t.Fatalf("after the conversion: %+v", c.Op)
	}
}

// lostTargetRollback puts the landing world into a rollback whose target
// box was lost and released: the source recovered and opened, the claim
// restoring/opened under the source.
func lostTargetRollback(t *testing.T, w *movePassWorld) {
	t.Helper()
	w.setClaim(t, func(c *hostclaim.Claim) {
		c.Op.Kind, c.Op.Phase, c.Op.Exec = hostclaim.KindRestoring, hostclaim.PhaseOpened, "ie-box"
		c.Lost = []string{"uk-box"}
		c.Obligations = nil
	})
	rb, at := newRollbackID(t), time.Now().UTC().Add(-time.Hour)
	deadline := at.Add(15 * time.Minute)
	j17SetRecord(t, w.fx, func(r *provision.Record) {
		r.Region = "ie"
		r.Move.State = provision.MoveRollingBack
		r.Move.Rollback = &provision.MoveRollback{ID: rb, RequestedAt: &at, Reason: provision.RollbackDeclaredLost, TargetPhase: provision.RbTargetReleased,
			SourcePhase: provision.RbSourceOpened, RecoveredAt: &at, OpenedAt: &at, ReleaseDeadline: &deadline}
	})
}

// TestRecoveryPassStampsALostTargetThenCloses (p10 Task G): with the target
// lost and released and nothing of its box or region owed, the pass stamps
// target_parked_at outside the grant; the close follows once overdue, then
// the release.
func TestRecoveryPassStampsALostTargetThenCloses(t *testing.T) {
	w := landingMovePass(t, "code-mvpass-lost")
	lostTargetRollback(t, w)
	w.pass(t)
	rb := w.record(t).Move.Rollback
	if rb.TargetParkedAt == nil || rb.TargetPhase != provision.RbTargetCleaned {
		t.Fatalf("the lost target was not stamped: %+v", rb)
	}
	w.pass(t)
	if w.record(t).Move == nil {
		t.Fatal("closed inside the boxes' grace")
	}
	w.advance(moveCloseGrace + time.Minute)
	w.pass(t)
	rec := w.record(t)
	if rec.Move != nil || rec.LastMove == nil || rec.LastMove.Outcome != "rolled_back" {
		t.Fatalf("not closed: %+v %+v", rec.Move, rec.LastMove)
	}
	if c := w.claim(t); c.Op.Kind != hostclaim.KindRestoring {
		t.Fatalf("the close's pass released too: %+v", c.Op)
	}
	w.pass(t)
	if c := w.claim(t); c.Op.Kind != hostclaim.KindServing || c.Op.Exec != "ie-box" {
		t.Fatalf("not released: %+v", c.Op)
	}
}

// committedAndOpened puts the landing world at a committed, opened and
// source-parked move with nothing owed: the close is due.
func committedAndOpened(t *testing.T, w *movePassWorld) {
	t.Helper()
	w.setClaim(t, func(c *hostclaim.Claim) { c.Op.Phase, c.Obligations = hostclaim.PhaseCommitted, nil })
	at := time.Now().UTC().Add(-time.Hour)
	j17SetRecord(t, w.fx, func(r *provision.Record) {
		r.Move.State, r.Move.LandingPhase = provision.MoveCommitted, provision.LandProbed
		r.Move.CommittedAt, r.Move.OpenedAt, r.Move.SourceParkedAt = &at, &at, &at
	})
}

// TestRecoveryPassFinishesTheClose: a close the boxes did not write within
// moveCloseGrace is overdue. The pass pages it once, closes the record
// (LastMove done) and, on the next pass, releases under the target.
func TestRecoveryPassFinishesTheClose(t *testing.T) {
	w := landingMovePass(t, "code-mvpass-close")
	committedAndOpened(t, w)
	w.pass(t)
	if w.record(t).Move == nil || len(w.paged(t)) != 0 {
		t.Fatalf("closed or paged inside the grace: %+v", w.paged(t))
	}
	w.advance(moveCloseGrace + time.Minute)
	w.pass(t)
	rec := w.record(t)
	if rec.Move != nil || rec.LastMove == nil || rec.LastMove.ID != w.id || rec.LastMove.Outcome != "done" {
		t.Fatalf("not closed: %+v %+v", rec.Move, rec.LastMove)
	}
	if c := w.claim(t); c.Op.Kind != hostclaim.KindLanding || c.Op.Phase != hostclaim.PhaseCommitted {
		t.Fatalf("released in the close's pass: %+v", c.Op)
	}
	if p := w.paged(t); len(p) != 1 || p[0].Level != alerting.LevelWarning || !strings.Contains(p[0].Body, w.id) {
		t.Fatalf("the overdue close's page: %+v", p)
	}
	w.pass(t)
	c := w.claim(t)
	if c.Op.Kind != hostclaim.KindServing || c.Op.Exec != "uk-box" || hostclaim.RequireReleasedMove(w.id)(c) != nil {
		t.Fatalf("not released under the target: %+v", c.Op)
	}
	if len(w.paged(t)) != 1 {
		t.Fatalf("paged again: %+v", w.paged(t))
	}
}

// TestRecordFirstCloseCrashIsFinishedByThePass (ruling M4): a box closed the
// record and crashed before the claim's release. The record carries
// LastMove and no move; the claim is still in the move's closing op. The
// console's pass releases from LastMove, under the executor the outcome
// names, with no grace (the release is the record's decision).
func TestRecordFirstCloseCrashIsFinishedByThePass(t *testing.T) {
	for _, c := range []struct {
		name, outcome, exec string
		setup               func(*testing.T, *movePassWorld)
	}{
		{"committed", "done", "uk-box", func(t *testing.T, w *movePassWorld) {
			w.setClaim(t, func(c *hostclaim.Claim) { c.Op.Phase, c.Obligations = hostclaim.PhaseCommitted, nil })
		}},
		{"rolled back", "rolled_back", "ie-box", func(t *testing.T, w *movePassWorld) {
			w.setClaim(t, func(c *hostclaim.Claim) {
				c.Op.Kind, c.Op.Phase, c.Op.Exec, c.Obligations = hostclaim.KindRestoring, hostclaim.PhaseOpened, "ie-box", nil
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := landingMovePass(t, "code-mvpass-crash-"+strings.ReplaceAll(c.name, " ", "-"))
			c.setup(t, w)
			j17SetRecord(t, w.fx, func(r *provision.Record) {
				if c.outcome == "rolled_back" {
					r.Region = "ie"
				}
				r.Move, r.LastMove = nil, &provision.MoveOutcome{ID: w.id, Outcome: c.outcome, At: time.Now().UTC()}
			})
			w.pass(t)
			got := w.claim(t)
			if got.Op.Kind != hostclaim.KindServing || got.Op.Exec != c.exec || hostclaim.RequireReleasedMove(w.id)(got) != nil {
				t.Fatalf("not released: %+v", got.Op)
			}
		})
	}
	t.Run("reverted", func(t *testing.T) {
		w := startedMovePass(t, "code-mvpass-crash-reverted")
		w.setClaim(t, func(c *hostclaim.Claim) {
			c.Op.Kind, c.Op.Phase, c.Obligations = hostclaim.KindReverting, hostclaim.PhaseOpened, nil
			if c.Op.Journal == nil {
				c.Op.Journal = map[string]string{}
			}
			c.Op.Journal[hostclaim.JournalRevPhase] = hostclaim.PhaseOpened
		})
		j17SetRecord(t, w.fx, func(r *provision.Record) {
			r.Move, r.LastMove = nil, &provision.MoveOutcome{ID: w.id, Outcome: "rolled_back", At: time.Now().UTC()}
		})
		w.pass(t)
		got := w.claim(t)
		if got.Op.Kind != hostclaim.KindServing || got.Op.Exec != "ie-box" || hostclaim.RequireReleasedMove(w.id)(got) != nil {
			t.Fatalf("not released: %+v", got.Op)
		}
	})
	t.Run("aborted", func(t *testing.T) {
		w := startedMovePass(t, "code-mvpass-crash-aborted")
		w.setClaim(t, func(c *hostclaim.Claim) { c.Op.Phase, c.Obligations = hostclaim.PhaseAborting, nil })
		j17SetRecord(t, w.fx, func(r *provision.Record) {
			r.Move, r.LastMove = nil, &provision.MoveOutcome{ID: w.id, Outcome: "aborted", At: time.Now().UTC()}
		})
		w.pass(t)
		got := w.claim(t)
		if got.Op.Kind != hostclaim.KindServing || got.Op.Exec != "ie-box" || hostclaim.RequireReleasedMove(w.id)(got) != nil {
			t.Fatalf("not released: %+v", got.Op)
		}
	})
}

// TestRecoveryPassAbortsAfterSixHours (K18): a move still preparing
// moves.AbortAfter after its request is aborted through ConsoleMove; before
// that the pass pages once at an hour and writes nothing.
func TestRecoveryPassAbortsAfterSixHours(t *testing.T) {
	w := startedMovePass(t, "code-mvpass-abort")
	claim := claimBytes(t, w.fx, "acme.go.tito.io")
	requested := w.record(t).Move.RequestedAt
	w.advance(30 * time.Minute)
	w.pass(t)
	if len(w.paged(t)) != 0 {
		t.Fatalf("paged at 30 minutes: %+v", w.paged(t))
	}
	w.advance(time.Hour)
	w.pass(t)
	w.pass(t)
	if m := w.record(t).Move; m.State != provision.MovePreparing {
		t.Fatalf("aborted early: %+v", m)
	}
	p := w.paged(t)
	if len(p) != 1 || p[0].Level != alerting.LevelWarning || !strings.Contains(p[0].Subject, "acme.go.tito.io") {
		t.Fatalf("the hour's page: %+v", p)
	}
	w.mu.Lock()
	w.clock = requested.Add(moves.AbortAfter + time.Minute)
	w.mu.Unlock()
	w.pass(t)
	if m := w.record(t).Move; m.State != provision.MoveAborting {
		t.Fatalf("not aborted at six hours: %+v", m)
	}
	if claimBytes(t, w.fx, "acme.go.tito.io") != claim {
		t.Fatal("the abort wrote the claim (the source's abort takes it to aborting)")
	}
}

// TestRecoveryPassNeverClosesAnAbort (fix round 1, ruling 1): the source's
// retirement of its own state is blocked, so it never closes the aborting
// record, though nothing is owed under the op. The console does not close
// it either: once the abort has been due past the lane's horizon (the
// claim's quiet_after for the target region) plus moveCloseGrace, it pages
// once, and the record stays aborting.
func TestRecoveryPassNeverClosesAnAbort(t *testing.T) {
	w := startedMovePass(t, "code-mvpass-abort-blocked")
	horizon := w.clock.Add(20 * time.Minute)
	w.setClaim(t, func(c *hostclaim.Claim) {
		c.Op.Phase, c.Obligations = hostclaim.PhaseAborting, nil
		if c.QuietAfter == nil {
			c.QuietAfter = map[string]time.Time{}
		}
		c.QuietAfter["uk"] = horizon
	})
	j17SetRecord(t, w.fx, func(r *provision.Record) { r.Move.State = provision.MoveAborting })
	claim := claimBytes(t, w.fx, "acme.go.tito.io")
	w.pass(t)
	w.advance(moveCloseGrace + time.Minute)
	w.pass(t)
	if len(w.paged(t)) != 0 {
		t.Fatalf("paged before the lane's horizon plus the grace: %+v", w.paged(t))
	}
	w.advance(20 * time.Minute) // past quiet_after + the grace
	w.pass(t)
	w.advance(2 * time.Hour)
	w.pass(t)
	w.pass(t)
	if m := w.record(t).Move; m == nil || m.State != provision.MoveAborting {
		t.Fatalf("the console closed the abort: %+v %+v", m, w.record(t).LastMove)
	}
	if claimBytes(t, w.fx, "acme.go.tito.io") != claim {
		t.Fatal("the console wrote the aborting claim")
	}
	p := w.paged(t)
	if len(p) != 1 || p[0].Level != alerting.LevelWarning || !strings.Contains(p[0].Body, w.id) || !strings.Contains(p[0].Body, "ie-box") {
		t.Fatalf("the overdue abort's pages: %+v", p)
	}
}

// TestConsolePagesThroughAlerting (§13, M14; fix round 1, ruling 3): the
// pass pages through alerting.Page on the armed sinks. A rollback waiting
// past its release deadline is an incident, paged again only a full hour
// after the last attempt: two passes either side of a whole hour since the
// deadline do not both page. The last attempt's time is durable, in the
// console's store, so a restarted console keeps the spacing.
func TestConsolePagesThroughAlerting(t *testing.T) {
	w := landingMovePass(t, "code-mvpass-pages")
	rb, at := newRollbackID(t), w.clock.Add(-74*time.Minute)
	deadline := at.Add(15 * time.Minute) // 59 minutes ago
	j17SetRecord(t, w.fx, func(r *provision.Record) {
		r.Region = "ie"
		r.Move.State = provision.MoveRollingBack
		r.Move.Rollback = &provision.MoveRollback{ID: rb, RequestedAt: &at, Reason: provision.RollbackLandingDeadline, TargetPhase: provision.RbTargetReleasing,
			SourcePhase: provision.RbSourceWaiting, ReleaseDeadline: &deadline}
	})
	w.setClaim(t, func(c *hostclaim.Claim) { c.Op.Kind, c.Op.Phase = hostclaim.KindRestoring, hostclaim.PhaseClaimed })
	first := w.clock
	w.pass(t)
	p := w.paged(t)
	if len(p) != 1 || p[0].Kind != "page" || p[0].Level != alerting.LevelIncident || !strings.Contains(p[0].Subject, "uk") || !strings.Contains(p[0].Body, w.id) {
		t.Fatalf("the release deadline's page: %+v", p)
	}
	// Across the whole hour since the deadline (59 to 61 minutes): no page.
	w.advance(2 * time.Minute)
	w.pass(t)
	if len(w.paged(t)) != 1 {
		t.Fatalf("paged again two minutes later, across the hour since the deadline: %+v", w.paged(t))
	}
	// A restarted console: the in-memory state is gone, the store is not.
	w.fx.srv.moveCloseSeen = nil
	if last, ok, err := w.fx.st.MovePageAttempt("release-deadline acme.go.tito.io " + w.id); err != nil || !ok || !last.Equal(first.Truncate(time.Second)) {
		t.Fatalf("the last attempt's durable time: %v %v %v, want %v", last, ok, err, first)
	}
	w.advance(56 * time.Minute) // 58 minutes after the first page
	w.pass(t)
	if len(w.paged(t)) != 1 {
		t.Fatalf("paged again inside the hour: %+v", w.paged(t))
	}
	w.advance(3 * time.Minute) // 61 minutes after the first page
	w.pass(t)
	if len(w.paged(t)) != 2 {
		t.Fatalf("not paged again a full hour after the last attempt: %+v", w.paged(t))
	}
}
