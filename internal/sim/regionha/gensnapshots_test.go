package regionha

import (
	"testing"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Where a generation ends (#2176, lease generationEnd). A holder stores
// snapshots of its position beside its uploads, and one can land with the
// uploads before it lost with the box. A generation then ends at that
// snapshot if head.json says that the release that wrote it stores only
// snapshots of one moment. Some boxes run an older release (box.Old): it
// records nothing, its own snapshots can't be trusted, and its takes end at
// the uploads. Every box is upgraded by the time the world is calm.
//
// An operator's point copies a generation, up to its end, into one nobody
// writes to, and the next take starts exactly there.
//
// A take's copy can hold an older release's snapshot, which the taker's own
// number would vouch for: each snapshot carries what it is (Mixed) wherever it
// is copied. No generation ends below its start, nor at a snapshot there
// unless its take says it started from one (StartSnap).
//
// What the model does not show is that Litestream goes on from the right
// position after a start from a snapshot alone: it assumes so. The real thing
// does it in lease TestAStartFromASnapshotAlone.

// genEnd is where a listed generation ends: at its newest upload or, when
// vouched and to a release that knows the rule, at a snapshot past it. Such a
// release never ends it below head's start, where its take's copy did, nor at
// a snapshot there that the take did not start from.
func (w *world) genEnd(listed []genObj, vouched, old bool, head headObj) uint64 {
	var uploaded, snapshot uint64
	for _, o := range listed {
		if o.Snap {
			snapshot = max(snapshot, o.Max)
		} else {
			uploaded = max(uploaded, o.Max)
		}
	}
	if !on("gen-untrusted-snapshot") {
		vouched = true
	}
	end := uploaded
	if snapshot == head.Start && !head.StartSnap && on("gen-start-evidence") {
		snapshot = 0
	}
	if !old && vouched && on("gen-snapshot-end") {
		end = max(end, snapshot)
	}
	if !old && end < head.Start && on("gen-start-floor") {
		return 0
	}
	return end
}

// endsInSnapshot reports whether a start's plan has no upload at its end:
// planStart puts one last when there is one.
func endsInSnapshot(plan []genObj) bool { return len(plan) > 0 && plan[len(plan)-1].Snap }

// uploaded is g's newest upload.
func (g *generation) uploaded() uint64 {
	var top uint64
	for _, o := range g.Objs {
		if !o.Snap {
			top = max(top, o.Max)
		}
	}
	return top
}

// checkGenEnd is E1g, on a start at T from generation from, by who (a box's
// take, or an operator's point), which read head for it. Which snapshots can
// be used is each one's own record (Mixed), and where the generation started
// is the generation's; what the start may believe is head's.
func (w *world) checkGenEnd(who string, old bool, h, from string, T uint64, head headObj) {
	g := w.s3[h].Gens[from]
	if g == nil {
		return // the root layout: no snapshots in the model
	}
	var uploaded, held uint64
	sound := false
	for _, o := range w.listGen(h, from) {
		held = max(held, o.Max)
		sound = sound || o.Snap && !o.Mixed && o.Max == T
		if !o.Snap {
			uploaded = max(uploaded, o.Max)
		}
	}
	if T > uploaded {
		w.event("gen-start-at-snapshot")
		if !sound {
			w.fail("E1g", "%s: %s starts at txid %d of %s, a snapshot past its uploads (%d) by a release that can mix two moments", h, who, T, from, uploaded)
		}
	}
	if T < held {
		w.event("gen-left-snapshot")
		if head.Trusted && !old {
			w.fail("E1g", "%s: %s starts at txid %d of %s, whose writer head.json vouches for and which holds %d", h, who, T, from, held)
		}
	}
	if T < g.Start && !old {
		w.fail("E1g", "%s: %s starts at txid %d of %s, which itself started at %d", h, who, T, from, g.Start)
	}
	if g.Point {
		w.event("gen-start-after-point")
		if T != g.Start {
			w.fail("E1g", "%s: %s starts at txid %d of %s, a point the operator accepted at %d", h, who, T, from, g.Start)
		}
	}
}

// genSnapshot is a snapshot of txid stored into gen by its writer.
func (w *world) genSnapshot(b *box, pid int, h, gen string, txid uint64, ver int) {
	g := w.s3[h].Gens[gen]
	if g == nil {
		w.fail("MODEL", "%s: a snapshot by box%d into %s, which no take created", h, b.ID, gen)
		return
	}
	if g.Box != b.ID || g.PID != pid {
		w.fail("G1", "%s: a snapshot by box%d (pid %d) lands in %s, which the take of box%d (pid %d) created", h, b.ID, pid, gen, g.Box, g.PID)
	}
	if txid > g.uploaded() {
		w.event("gen-snapshot-ahead")
	}
	g.Objs = append(g.Objs, genObj{Min: 1, Max: txid, Ver: ver, Snap: true, Mixed: !g.Trusted, Box: b.ID, PID: pid, At: w.step, ListedAt: w.step})
	w.event("gen-snapshot")
	w.logf("box%d: %s: stored a snapshot at txid %d in %s", b.ID, h, txid, gen)
}

// storeSnapshot is the holder's daily snapshot, of its position now,
// whatever it has uploaded.
func (w *world) storeSnapshot(b *box, h string) bool {
	e, l := b.Entries[h], b.Local[h]
	if e == nil || e.GenName == "" || !e.Switched || e.Releasing != nil || l.TXID == 0 || !on("gen-new-prefix") {
		return false
	}
	if !w.uploadedFirst(b, h, e.ReplGen) {
		return false
	}
	w.genSnapshot(b, b.PID, h, e.ReplGen, l.TXID, l.Ver)
	return true
}

// uploadedFirst keeps out what an older release can't leave: its start
// serves only once its first upload is stored, so a generation of its own
// never holds a snapshot alone. Such a one would be refused (no_l0) until an
// operator looks at it.
func (w *world) uploadedFirst(b *box, h, gen string) bool {
	g := w.s3[h].Gens[gen]
	return !b.Old || g != nil && g.uploaded() > 0
}

// lastSnapshot is, half the time, a snapshot b's dying process had sent: of
// its position, one transaction past its uploads if it had none waiting. It
// is stored already, or lands at step at. Whether the upload of the same
// transactions lands too is another coin (inFlight).
func (w *world) lastSnapshot(b *box, h string, at int) {
	e, l := b.Entries[h], b.Local[h]
	if e.GenName == "" || !e.Switched || !on("gen-new-prefix") || !w.uploadedFirst(b, h, e.ReplGen) || !w.pct(50) {
		return
	}
	if l.TXID == e.Uploaded {
		w.tenantWrite(b, h, false)
	}
	if w.pct(50) {
		w.genSnapshot(b, b.PID, h, e.ReplGen, l.TXID, l.Ver)
		return
	}
	w.late = append(w.late, &lateWrite{Box: b, PID: b.PID, Host: h, At: at, TXID: l.TXID, Ver: l.Ver, Gen: e.ReplGen, Snap: true})
	w.event("gen-snapshot-late")
}

// upgrade is the end of a rolling release: every box runs the new one.
func (w *world) upgrade() {
	if !w.calm() {
		return
	}
	for _, b := range w.boxes {
		b.Old = false
	}
}

// point is `carlos ops ha-generations point` on a released host: gen, which
// head.json names or keeps, copied up to its end into a new generation of
// the next lock generation, which head.json then names, with the lock's
// bound set to exactly that end (lease.PointGeneration).
func (w *world) point(h, gen string, vouched bool) bool {
	p := w.s3[h]
	v := w.view(h)
	g := p.Gens[gen]
	if p.Head == nil || v.Absent || v.Lock.Release == nil || !v.Lock.Release.Gen || g == nil || g.Deleted {
		return false
	}
	_, T, plan, empty, refusal := w.planStart(h, true, headObj{Gen: gen, Pred: rootGen, Start: g.Start, Trusted: vouched, StartSnap: g.StartSnap}, 0, false)
	if refusal != "" || empty {
		return false
	}
	w.checkGenEnd("an operator's point", false, h, gen, T, headObj{Trusted: vouched})
	m := *v.Lock.Release
	m.Settled = m.Settled || m.Clean
	m.Clean, m.TXID, m.MinTXID = false, 0, T
	n := v.Lock.Generation + 1
	body, err := hafresh.MarkerBody(n, m)
	if err != nil {
		w.fail("MODEL", "MarkerBody: %v", err)
		return false
	}
	if !w.putLock(h, body, v) {
		w.fail("MODEL", "%s: a point lost the lock it just read", h)
		return false
	}
	to := &generation{Name: replicagen.Name(n), LockGen: n, Box: -2, Start: T, CreatedAt: w.step, Trusted: true, Point: true, StartSnap: endsInSnapshot(plan)}
	for _, o := range plan {
		if T > g.uploaded() && o.Max == T {
			w.event("gen-point-snapshot")
		}
		o.At, o.ListedAt = w.step, w.step
		to.Objs = append(to.Objs, o)
	}
	p.Gens[to.Name] = to
	old := p.Head
	nh := &headObj{Gen: to.Name, ETag: w.newETag(), LockGen: n, Pred: gen, Start: T, CreatedAt: w.step, Trusted: true, StartSnap: to.StartSnap}
	for _, e := range append([]histEntry{{Gen: old.Gen, EndedAt: w.step, Trusted: old.Trusted}}, old.History...) {
		if e.EndedAt > w.step-historyTicks {
			nh.History = append(nh.History, e)
		}
	}
	p.Head = nh
	w.cleanBound[h] = T // the operator accepted the loss of what is past it
	w.event("gen-point")
	w.logf("%s: an operator points it at %s, up to txid %d, as %s", h, gen, T, to.Name)
	return true
}

func init() {
	actions = append(actions,
		action{"store-snapshot", 12, func(w *world) bool {
			b, h := w.randomBox(), w.randomHost()
			return b.Agent == agentUp && w.storeSnapshot(b, h)
		}},
		action{"operator-point", 2, func(w *world) bool {
			h := w.randomHost()
			hd := w.s3[h].Head
			if hd == nil {
				return false
			}
			gen, vouched := hd.Gen, hd.Trusted
			if n := w.rng.Intn(len(hd.History) + 1); n > 0 {
				gen, vouched = hd.History[n-1].Gen, hd.History[n-1].Trusted
			}
			return w.point(h, gen, vouched)
		}},
	)
}

// lostAfterSnapshot is A serving with txid 1 uploaded and txid 2 only in a
// snapshot, terminated, with EC2 showing it.
func lostAfterSnapshot(t *testing.T, w *world, old bool) (*box, *box) {
	w.genOn(sh)
	A, B, C := w.abc()
	A.Old = old
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.write(A, false)
	if !w.storeSnapshot(A, sh) {
		t.Error("setup: A stored no snapshot")
	}
	w.terminate(A)
	w.check()
	w.advance(1)
	return B, C
}

func wGenSnapshotEnd(t *testing.T, w *world) {
	B, C := lostAfterSnapshot(t, w, false)
	r := w.req(B, wakeOpts{})
	expect(t, "gen-snapshot-end", r == "served" && B.Local[sh].TXID == 2, "B after the snapshot at 2: %s, %s", r, w.headString(sh))
	w.terminate(B) // before it uploaded anything
	w.check()
	w.advance(1)
	r = w.req(C, wakeOpts{})
	expect(t, "gen-snapshot-end", r == "served" && C.Local[sh].TXID == 2, "C after B, which stored nothing: %s, %s", r, w.headString(sh))
}

func wGenUntrustedSnapshot(t *testing.T, w *world) {
	B, _ := lostAfterSnapshot(t, w, true)
	r := w.req(B, wakeOpts{})
	expect(t, "gen-untrusted-snapshot", r == "served" && B.Local[sh].TXID == 1, "B after an older release's snapshot at 2: %s, %s", r, w.headString(sh))
}

// A, on an older release, leaves a snapshot at txid 1 and an upload of txid 2.
// B's copy has both, and B's number vouches for neither; with the upload out
// of the listing, all C sees is A's snapshot.
func wGenStartFloor(t *testing.T, w *world) { copiedSnapshot(t, w, "gen-start-floor", 2) }

// The same with the snapshot level with the upload: B started from the
// upload, and nothing says that the snapshot beside it holds the same.
func wGenStartEvidence(t *testing.T, w *world) { copiedSnapshot(t, w, "gen-start-evidence", 1) }

// copiedSnapshot is A's snapshot at txid 1 under uploads that end at last.
func copiedSnapshot(t *testing.T, w *world, rule string, last uint64) {
	w.genOn(sh)
	A, B, C := w.abc()
	A.Old = true
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	if !w.storeSnapshot(A, sh) {
		t.Error("setup: A stored no snapshot")
	}
	if last > 1 {
		w.write(A, false)
		w.syncNow(A, false)
	}
	w.terminate(A)
	w.check()
	w.advance(1)
	r := w.req(B, wakeOpts{})
	expect(t, rule, r == "served" && B.Local[sh].TXID == last, "B after A: %s, %s", r, w.headString(sh))
	w.terminate(B) // before it uploaded anything
	w.check()
	w.hideNewest(sh, w.s3[sh].Head.Gen, 6)
	w.advance(1)
	r = w.req(C, wakeOpts{})
	expect(t, rule, r == "refused: generation no_l0", "C over B's copy without its upload: %s, %s", r, w.headString(sh))
	w.advance(6)
	r = w.req(C, wakeOpts{})
	expect(t, rule, r == "served" && C.Local[sh].TXID == last, "C once the file is listed: %s, %s", r, w.headString(sh))
}
