package regionha

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/replicagen"
)

// ---- the acquire (lease.AcquireHA, classifyAndTake; Tasks 6 and 9) ----

// sameBoxEmpty is the same-box emptiness proof (activator, Task 12): the
// row is contained (every box here is nested), this agent's startup sweep
// proved every unit stopped, this agent process never took the host, and
// the host's slice reads empty. No S3 request.
func (w *world) sameBoxEmpty(b *box, h string) bool {
	return (b.Swept || !on("recover-without-sweep")) && !b.AcquiredHere[h] && w.sliceEmpty(b, h)
}

// sliceEmpty reads the host slice's cgroup.events on b: populated while
// any unit of the host runs there.
func (w *world) sliceEmpty(b *box, h string) bool {
	for _, u := range b.Units[h] {
		if u.Running {
			return false
		}
	}
	return true
}

// decideAcquire is hafresh.DecideAcquire with this box's proofs: the
// same-box emptiness proof and the confirmer.
func (w *world) decideAcquire(b *box, h string, v hafresh.View) hafresh.Decision {
	proof := func() (bool, error) { return w.sameBoxEmpty(b, h), nil }
	if !on("same-box-no-proof") {
		proof = func() (bool, error) { return true, nil }
	}
	if !on("takeover-before-expiry") && !v.Absent && v.Lock.Release == nil && !w.now().After(v.Lock.ExpiresAt) {
		o, ok := hafresh.ParseOwner(v.Lock.Owner)
		if v.Generations() && ok && o.IID != "" {
			// A generations lock under fast: a caller that takes the
			// unexpired lock without the termination or emptiness proof the
			// fast rows require.
			return hafresh.Decision{Action: hafresh.ActTake, Reason: "unexpired, unproven"}
		}
		// A caller that asks EC2 first and treats a confirmed termination
		// as the lease's end: it hands the table an expiry in the past.
		if ok && o.IID != "" && o.IID != b.Self.IID {
			if gone, err := w.ownerTerminated(o.IID); err == nil && gone {
				v.Lock.ExpiresAt = w.now().Add(-tick)
			}
		}
	}
	// Every box is a group member eligible for generations locks (Option A:
	// GenerationsEligible); a fixed box's refusal is hafresh's own test.
	// GenerationsFast is every box's switch, `fast`: it changes the table
	// only for a generations lock (View.Generations), which a host in
	// generations mode writes (take). For any other lock the table is the
	// one above it, whatever the flag says.
	d := hafresh.DecideAcquire(v, b.Self, w.now(), ttlTicks*tick, hafresh.Proofs{LocalEligible: func() bool { return true }, SameBoxEmpty: proof, OwnerTerminated: w.ownerTerminated, GenerationsEligible: true, GenerationsFast: true})
	if !on("expiry-authorizes") && d.Action == hafresh.ActRefuse && d.Reason == hafresh.ReasonOtherExpired {
		d = hafresh.Decision{Action: hafresh.ActTake, Reason: "expired"}
	}
	return d
}

// classify is one round's decision on v (AcquireHA's decide func): ""
// takes; anything else is the refusal, and nothing is written.
func (w *world) classify(b *box, h string, v hafresh.View) string {
	d := w.decideAcquire(b, h, v)
	switch d.Action {
	case hafresh.ActCreate:
		if on("first-wake-ignores-leftovers") && !w.s3[h].empty() {
			return "leftover data"
		}
		return ""
	case hafresh.ActTake:
		return ""
	case hafresh.ActHeld:
		return "held by " + d.Reason
	}
	return d.Reason
}

// take writes the next lease over v, conditional on it, owned by b's agent
// process: generation 1 over an absent lock, v's plus one otherwise. An HA
// take writes a generations lock (carlos_generation g-N) when the host's
// switch is on, or over a generations lock (the mode is sticky).
func (w *world) take(b *box, h string, v hafresh.View, ha bool) *entry {
	gen := int64(1)
	if !v.Absent {
		gen = v.Lock.Generation + 1
	}
	name, bound := "", uint64(0)
	if ha && (w.s3[h].GenMode || v.Generations()) {
		name = replicagen.Name(gen)
		if on("gen-held-bound") {
			// The take's bound, in the held lock (carlos_min_txid): a
			// marker's, or the one a dead holder's lock already carried.
			bound = v.TakeBound()
		}
	}
	expires := w.now().Add(ttlTicks * tick)
	if !w.putLock(h, w.leaseBodyG(gen, hafresh.OwnerFor(b.Self, b.PID, ha), expires, name, bound), v) {
		return nil
	}
	return &entry{Host: h, HA: ha, ETag: w.s3[h].ETag, Gen: gen, Expires: expires, View: v, GenName: name, MinTXID: bound}
}

// acquireHA is the classify-and-take loop, at most three rounds. pre is a
// round 0 already read and classified (an acquire whose PUT comes a step
// after its GET); nil reads now.
func (w *world) acquireHA(b *box, h string, pre *pending) (*entry, string) {
	for round := 0; round < 3; round++ {
		var v hafresh.View
		if round == 0 && pre != nil {
			v = pre.View
		} else {
			if round > 0 && !on("legacy-fallback-on-ha") {
				return w.acquireLeaseLitestream(b, h)
			}
			v = w.view(h)
			b.Placement.AcquireReads++
			if why := w.classify(b, h, v); why != "" {
				return nil, why
			}
		}
		if e := w.take(b, h, v, true); e != nil {
			return e, ""
		}
		w.event("reclassified")
		w.logf("box%d: %s: the lock changed since it was read; read and classify again", b.ID, h)
	}
	return nil, "contended"
}

// acquireLeaseLitestream is litestream's AcquireLease, which the HA
// acquire must never fall back to (r2.6): any lock that is absent or
// expired is free.
func (w *world) acquireLeaseLitestream(b *box, h string) (*entry, string) {
	v := w.view(h)
	if !v.Absent && !w.now().After(v.Lock.ExpiresAt) {
		return nil, "held by " + v.Lock.Owner
	}
	if e := w.take(b, h, v, true); e != nil {
		return e, ""
	}
	return nil, "contended"
}

// ---- the wake (activator.acquireClassified, restoreHA; Task 9) ----

// wakeOpts are a wake's faults.
type wakeOpts struct {
	LateAck       bool // the take is acknowledged after its safe deadline
	RestoreFails  bool // the restore fails after the copy was set aside
	FailAfterRepl bool // the wake fails after replication has started
	SettleFails   bool // the owed marker's retry before the acquire fails
	MarkerFails   bool // the unclean release's marker PUT fails

	// Straggler: with FailAfterRepl, a unit of the host the failed wake's
	// stop missed (a replacement invocation the observer counts as the
	// tracked one's exit), exiting in this many ticks.
	Straggler int

	// CrashBeforeRestore: the agent dies after the acquire's PUT landed
	// and before the restore read or touched the local copy. The lock is
	// left as this box's lease, with no release marker.
	CrashBeforeRestore bool

	// A generations take: TakeDelay pauses it after its restore, its fence
	// and switch running that many ticks later (0: at once); RetireDelay is
	// when its retirement pass runs after the switch (0: the next tick);
	// Retried marks the one retry after a lost fence or switch.
	TakeDelay   int
	RetireDelay int
	Retried     bool
}

// wake is a request's wake of h at b, which has no entry for it. pre is a
// round 0 the box already read (wake-begin). It reports what happened.
func (w *world) wake(b *box, h string, o wakeOpts, pre *pending) string {
	if on("group-pre-admission-service") && !w.groupAllowed(b) {
		w.event("group-start-refused")
		return "admission"
	}
	if pre == nil && w.consultsStaleIndex(b, h) {
		// The box's index says legacy: the legacy acquire classifies the
		// lock first (takeLegacy over a present lock, createLease over an
		// absent one, which writes a legacy lease).
		w.event("legacy-path")
		v := w.view(h)
		if v.HAOn() && on("legacy-takes-ha-lock") {
			w.event("ha-lock-on-legacy-path")
			b.StaleNeg[h] = false // MarkHA: the host is HA on this box from now on
			w.logf("box%d: %s: the lock is HA-format; the host is HA from now on", b.ID, h)
		} else {
			if !v.Absent && !w.now().After(v.Lock.ExpiresAt) {
				w.event("refused-held")
				return "legacy: held"
			}
			e := w.take(b, h, v, false)
			if e == nil {
				return "legacy: lost"
			}
			return w.legacyWake(b, h, e)
		}
	}
	if pre == nil {
		if ob := b.Owed[h]; ob != nil && !w.retryObligation(b, ob, o.SettleFails) {
			w.event("refused-settle")
			return "refused: the owed marker could not be settled"
		}
	}
	e, why := w.acquireHA(b, h, pre)
	if e == nil {
		switch {
		case strings.HasPrefix(why, "held"):
			w.event("refused-held")
		case strings.HasPrefix(why, hafresh.ReasonOtherExpired):
			w.event("refused-other-expired")
		case strings.HasPrefix(why, hafresh.ReasonSameBoxUnsure):
			w.event("refused-same-box")
		case why == "leftover data":
			w.event("refused-leftover-data")
		default:
			w.event("refused-other")
		}
		w.logf("box%d: %s: wake refused: %s (lock %s)", b.ID, h, why, w.lockString(h))
		return "refused: " + why
	}
	b.AcquiredHere[h] = true
	if !e.View.Absent && e.View.Lock.Release == nil {
		if o, _ := hafresh.ParseOwner(e.View.Lock.Owner); o.IID == b.Self.IID {
			w.event("same-box-retake")
		} else {
			w.event("takeover")
		}
	}
	w.logf("box%d: %s: acquired over %s", b.ID, h, viewWord(e.View))
	if o.CrashBeforeRestore {
		w.event("crash-before-restore")
		w.crash(b)
		return "crashed before restore"
	}
	if o.LateAck {
		// The acquire's own cleanup: the lock is ours, the deadline is not.
		w.event("late-ack")
		w.releaseUnclean(b, h, e, 0, true, o.MarkerFails)
		return "late ack"
	}
	if e.GenName != "" {
		return w.wakeGen(b, h, e, o)
	}
	l := w.local(b, h)
	if e.View.Absent {
		// A first wake: the prefix was proven empty, so boot fresh.
		w.setAside(l)
		w.fresh(l)
		w.event("fresh")
	} else {
		keep, reason := w.decideKeep(b, h, e.View, l.now())
		if keep {
			w.event("kept")
		} else {
			w.setAside(l)
			if o.RestoreFails {
				w.event("failed-restore")
				w.releaseUnclean(b, h, e, 0, true, o.MarkerFails)
				return "failed restore"
			}
			w.restore(l, h)
			w.event("restored")
		}
		w.logf("box%d: %s: keep=%v (%s)", b.ID, h, keep, reason)
	}
	w.startWake(b, h, e, l)
	return w.afterServe(b, h, o)
}

func viewWord(v hafresh.View) string {
	switch {
	case v.Absent:
		return "an absent lock"
	case v.Lock.Release != nil && v.Lock.Release.Clean:
		return "a clean marker of " + v.Lock.Release.Box
	case v.Lock.Release != nil:
		return "an unclean marker of " + v.Lock.Release.Box
	}
	return "an expired lease of " + v.Lock.Owner
}

// consultsStaleIndex reports whether b's wake of h goes through its stale
// negative index entry, the legacy acquire (activator.acquireClassified,
// step 3). With hostnames reused, always. With hostnames never reused (the
// default, #199), a name with no lock.json has never been woken under any
// lifetime, so no box can hold an entry for it: the entry is consulted only
// once the host's HA lock exists. The absent-lock case is the known gap
// TestKnownGapReusedHostnameLegacyWake documents.
func (w *world) consultsStaleIndex(b *box, h string) bool {
	return b.StaleNeg[h] && (w.ReuseHostnames || w.s3[h].ETag != "")
}

// decideKeep is hafresh.DecideKeep over the view the acquire classified.
func (w *world) decideKeep(b *box, h string, v hafresh.View, now hafresh.LocalNow) (bool, string) {
	if !on("keep-without-marker") && !v.Absent && v.Lock.Release == nil && now.HaveRecord {
		// Markerless reuse: with no release marker in the lock (this box's
		// own lease, re-taken after a crash), the box's own release record
		// stands in for the marker.
		m := now.Record.Marker
		v = hafresh.View{Lock: hafresh.Lock{Owner: hafresh.MarkerOwner(m), Release: &m}}
	}
	if !on("keep-unclean") && !v.Absent && v.Lock.Release != nil {
		m := *v.Lock.Release
		m.Clean = true
		v.Lock.Release = &m
	}
	return hafresh.DecideKeep(v, b.Self, w.lifetime(h), now)
}

// startWake starts the host's main unit and its entry: the replicator from
// the local position, the publisher from the manifest the copy matches.
// The box serves from here on, so I2 is checked now.
func (w *world) startWake(b *box, h string, e *entry, l *localCopy) {
	p := w.s3[h]
	b.Units[h] = append(b.Units[h], &unit{Running: true})
	e.Uploaded = l.TXID
	pub := &publisher{Box: b.ID, PID: b.PID, Host: h, Gen: p.Gen, Last: p.Files}
	if e.GenName != "" {
		// The files fence's write is the publisher's baseline, over the
		// tree the take kept or restored.
		pub.Last, pub.GenHost = l.Files, true
	} else if l.Record != nil {
		// A keep: a restore or a fresh boot removed the record. The
		// publisher continues from the manifest the record names.
		pub.Gen, pub.Last = genSeq(l.Record.Marker.FilesGen), l.Files
	}
	e.Pub = pub
	b.Entries[h] = e
	w.event("served")
	w.checkServe(b, h)
}

func genSeq(gen string) int {
	seq, _, _ := strings.Cut(gen, ":")
	n, _ := strconv.Atoi(seq)
	return n
}

func (w *world) local(b *box, h string) *localCopy {
	l := b.Local[h]
	if l == nil {
		l = &localCopy{WALEmpty: true}
		b.Local[h] = l
	}
	return l
}

// setAside moves the database and files aside and removes the release
// record and litestream's local state.
func (w *world) setAside(l *localCopy) {
	*l = localCopy{WALEmpty: true}
}

// restore restores the database from the replica chain's head and the
// files from the manifest, into a clean tree.
func (w *world) restore(l *localCopy, h string) {
	p := w.s3[h]
	t := w.newClock()
	*l = localCopy{
		DBExists: true, DB: hafresh.FileID{Inode: w.newInode(), Size: 4096, MtimeNs: t, CtimeNs: t}, WALEmpty: true,
		TXID: p.MaxTXID, Ver: p.HeadVer, Tree: true, Files: p.Files, TreeMeta: w.newClock(),
	}
}

// fresh is a first wake's empty database and empty files tree.
func (w *world) fresh(l *localCopy) {
	t := w.newClock()
	*l = localCopy{
		DBExists: true, DB: hafresh.FileID{Inode: w.newInode(), Size: 4096, MtimeNs: t, CtimeNs: t}, WALEmpty: true,
		Tree: true, TreeMeta: w.newClock(),
	}
}

// legacyWake is the legacy path's wake (restorePlain): it keeps any local
// database file, and restores only when there is none. Only a mutation
// reaches it for a born-HA host.
func (w *world) legacyWake(b *box, h string, e *entry) string {
	w.event("legacy-wake")
	l := w.local(b, h)
	if !l.DBExists {
		w.restore(l, h)
	}
	b.Units[h] = append(b.Units[h], &unit{Running: true})
	e.Uploaded = l.TXID
	b.Entries[h] = e
	w.logf("box%d: %s: woken by the legacy path over %s", b.ID, h, viewWord(e.View))
	w.event("served")
	w.checkServe(b, h)
	return "legacy served"
}

// ---- tenant writes, replication, files ----

// tenantWrite is a request's write: one transaction into the WAL, and
// maybe a change to the files tree.
func (w *world) tenantWrite(b *box, h string, filesToo bool) {
	l := b.Local[h]
	l.TXID++
	l.Ver = w.newVer()
	l.WALEmpty = false
	if filesToo {
		l.Files = files{Ver: w.newVer()}
		l.TreeMeta = w.newClock()
	}
}

// checkpoint copies the WAL into the database file: the file changes.
func (w *world) checkpoint(l *localCopy) {
	t := w.newClock()
	l.WALEmpty = true
	l.DB.MtimeNs, l.DB.CtimeNs = t, t
	l.DB.Size += 4096
}

// sync is one replicator sync: an upload of everything past the uploaded
// position, then maybe a checkpoint.
func (w *world) sync(b *box, h string, ckpt bool) {
	e, l := b.Entries[h], b.Local[h]
	if l.TXID > e.Uploaded {
		if e.GenName != "" {
			w.genWrite(b, b.PID, h, e.ReplGen, e.Uploaded+1, l.TXID, l.Ver, fmt.Sprintf("replica write txid %d", l.TXID))
		} else {
			w.replicaWrite(b, b.PID, h, l.TXID, l.Ver)
		}
		e.Uploaded = l.TXID
	}
	if ckpt && !l.WALEmpty {
		w.checkpoint(l)
	}
}

// replicaWrite is one LTX upload. I1: from the lock's holder, at a TXID
// the chain does not hold.
func (w *world) replicaWrite(b *box, pid int, h string, txid uint64, ver int) {
	p := w.s3[h]
	w.checkHolder(b, pid, h, fmt.Sprintf("replica write txid %d", txid))
	if txid <= p.MaxTXID {
		w.fail("I1", "box%d (pid %d) uploaded txid %d for %s, which the replica already holds (head %d)", b.ID, pid, txid, h, p.MaxTXID)
	}
	p.Chain = append(p.Chain, ltx{TXID: txid, Ver: ver, Box: b.ID, PID: pid})
	if txid > p.MaxTXID {
		p.MaxTXID = txid
	}
	p.HeadVer = ver
	w.logf("box%d: %s: uploaded txid %d", b.ID, h, txid)
}

// manifestWrite is a files manifest commit, conditional on the
// publisher's generation. I1: from the lock's holder.
func (w *world) manifestWrite(b *box, pub *publisher, f files) bool {
	p := w.s3[pub.Host]
	if p.Gen != pub.Gen {
		pub.Broken = true
		w.logf("box%d: %s: the manifest was superseded; the publisher stops", b.ID, pub.Host)
		return false
	}
	if pub.GenHost {
		w.checkGenManifest(b, pub)
	} else {
		w.checkHolder(b, pub.PID, pub.Host, fmt.Sprintf("manifest commit gen %d", p.Gen+1))
	}
	p.Gen++
	p.Files = f
	pub.Gen, pub.Last = p.Gen, f
	w.event("manifest-committed")
	w.logf("box%d: %s: committed manifest gen %d", b.ID, pub.Host, p.Gen)
	return true
}

// publishTick is the publisher's cadence: an in-flight snapshot commits
// when it is done; a changed tree starts one.
func (w *world) publishTick(b *box, h string, e *entry) {
	pub := e.Pub
	if pub.Broken {
		return
	}
	if s := pub.Inflight; s != nil {
		if w.step >= s.DoneAt {
			pub.Inflight = nil
			w.manifestWrite(b, pub, s.Files)
		}
		return
	}
	if !w.scripted && b.Local[h].Files != pub.Last && w.pct(30) {
		w.startSnapshot(b, h, 1+w.rng.Intn(3))
	}
}

// startSnapshot starts a snapshot of the tree as it is now, done in d ticks.
func (w *world) startSnapshot(b *box, h string, d int) {
	pub := b.Entries[h].Pub
	pub.Inflight = &snapshot{Files: b.Local[h].Files, DoneAt: w.step + d}
	w.logf("box%d: %s: a snapshot starts", b.ID, h)
}

// strayTick runs publishers that outlived their release (a mutation only).
func (w *world) strayTick(b *box) {
	var keep []*publisher
	for _, pub := range b.Strays {
		s := pub.Inflight
		if s == nil || pub.Broken {
			continue
		}
		if w.step < s.DoneAt {
			keep = append(keep, pub)
			continue
		}
		pub.Inflight = nil
		w.logf("box%d: %s: a publisher that outlived its release commits", b.ID, pub.Host)
		w.manifestWrite(b, pub, s.Files)
	}
	b.Strays = keep
}

// renew is the renewer: once fewer than renewWithin ticks remain, a
// conditional PUT of the same lease with a new expiry. A lock that changed
// under it means the lease is lost: the host is stopped.
func (w *world) renew(b *box, h string) {
	e := b.Entries[h]
	if e.Expires.Sub(w.now()) > renewWithin*tick {
		return
	}
	expires := w.now().Add(ttlTicks * tick)
	bound := e.MinTXID
	if e.Switched {
		bound = 0 // the first renewal after the switch drops it
	}
	if !w.putLock(h, w.leaseBodyG(e.Gen, hafresh.OwnerFor(b.Self, b.PID, e.HA), expires, e.GenName, bound), hafresh.View{ETag: e.ETag}) {
		w.event("lease-lost")
		w.logf("box%d: %s: the renewal lost its condition; the lease is lost and the host stops", b.ID, h)
		w.stopMain(b, h)
		delete(b.Entries, h)
		return
	}
	e.ETag, e.Expires = w.s3[h].ETag, expires
}

func (w *world) stopMain(b *box, h string) {
	us := b.Units[h][:0]
	for _, u := range b.Units[h] {
		if u.Straggler || u.Orphan {
			us = append(us, u)
		}
	}
	b.Units[h] = us
}

// ---- releases (lease.releaseWithMarker, activator.releaseHAClean) ----

// sleepOpts are a graceful sleep's faults.
type sleepOpts struct {
	Straggler       int  // a unit of the host the stop missed, exiting in this many ticks
	FinalIncomplete bool // the final files publish skips an entry
	SyncFails       bool // the final database sync fails
	MarkerFails     bool // the marker PUT fails

	// Failed: a failed wake's release held by its host slice
	// (cleanupFailedWake, the reaper): unclean, at the replica's position.
	Failed bool
}

// sleep is the graceful sleep: the stop (proven for the main unit), then
// the release, which waits while the host's slice is populated.
func (w *world) sleep(b *box, h string, o sleepOpts) {
	e := b.Entries[h]
	if !e.HA {
		w.legacySleep(b, h)
		return
	}
	w.stopMain(b, h)
	if o.Straggler > 0 {
		b.Units[h] = append(b.Units[h], &unit{Running: true, Straggler: true, ExitAt: w.step + o.Straggler})
	}
	e.Releasing = &o
	w.tryRelease(b, h)
}

// tryRelease is releaseHAClean once the stop has been proven: the host's
// slice read empty, stopFiles and Final, Finish, the local release record,
// then the marker; nothing after it.
func (w *world) tryRelease(b *box, h string) {
	e := b.Entries[h]
	o := *e.Releasing
	if o.Failed {
		if on("failed-wake-before-slice-empty") && !w.sliceEmpty(b, h) {
			return
		}
		w.sync(b, h, false)
		w.releaseUnclean(b, h, e, e.Uploaded, false, o.MarkerFails)
		return
	}
	if on("marker-before-slice-empty") && !w.sliceEmpty(b, h) {
		w.event("release-held")
		w.logf("box%d: %s: the host's slice is not proven empty; the release waits", b.ID, h)
		return
	}
	l := b.Local[h]
	base := hafresh.Marker{V: 1, Box: b.Self.Ref, IID: b.Self.IID, Lifetime: w.lifetime(h), At: w.now(), Gen: e.GenName != ""}
	if !on("marker-before-final") {
		m := base
		m.TXID, m.FilesGen, m.Clean = e.Uploaded, w.gen(e.Pub.Gen), true
		w.putMarker(b, h, e, m, o.MarkerFails)
		w.stopAndFinal(b, h, e, o.FinalIncomplete)
		w.finish(b, h, e, o.SyncFails)
		w.writeRecord(l, m)
		delete(b.Entries, h)
		return
	}
	gen, complete := w.stopAndFinal(b, h, e, o.FinalIncomplete)
	txid, synced := w.finish(b, h, e, o.SyncFails)
	m := base
	m.TXID, m.FilesGen, m.Clean, m.Finalized = txid, gen, complete && synced, synced
	w.writeRecord(l, m)
	w.putMarker(b, h, e, m, o.MarkerFails)
	delete(b.Entries, h)
}

// stopAndFinal is stopFiles (joining the publisher: its in-flight snapshot
// commits or fails) and then Final: one last full publish. complete is
// SyncStats.Complete and a landed commit.
func (w *world) stopAndFinal(b *box, h string, e *entry, incomplete bool) (string, bool) {
	pub := e.Pub
	if pub.Inflight != nil {
		if on("publisher-outlives-release") {
			s := pub.Inflight
			pub.Inflight = nil
			w.manifestWrite(b, pub, s.Files)
		} else {
			b.Strays = append(b.Strays, pub)
		}
	}
	if pub.Broken {
		return w.gen(pub.Gen), false
	}
	f := b.Local[h].Files
	if incomplete {
		f.Partial = true
	}
	if f != pub.Last && !w.manifestWrite(b, pub, f) {
		return w.gen(pub.Gen), false
	}
	return w.gen(pub.Gen), !incomplete
}

// finish is the replicator's finalization: the final sync. txid is the
// replica's position after it.
func (w *world) finish(b *box, h string, e *entry, fails bool) (uint64, bool) {
	if fails {
		w.logf("box%d: %s: the final sync fails", b.ID, h)
		return e.Uploaded, false
	}
	w.sync(b, h, false)
	return e.Uploaded, true
}

// writeRecord is writeHARecord: a clean release truncates the WAL first,
// then the record captures the marker, the database's identity, the WAL
// and the tree digest.
func (w *world) writeRecord(l *localCopy, m hafresh.Marker) {
	if m.Clean && !l.WALEmpty {
		w.checkpoint(l)
	}
	l.Record = &hafresh.LocalRecord{Marker: m, DB: l.DB, WALEmpty: l.WALEmpty, TreeDigest: l.digest()}
}

// putMarker is releaseWithMarker: MarkerBody at the lease's generation,
// If-Match its ETag. A failure is an obligation, persisted before the
// error returns; a 412 means the lease is no longer ours.
func (w *world) putMarker(b *box, h string, e *entry, m hafresh.Marker, fails bool) {
	m.Gen = e.GenName != ""
	body, err := hafresh.MarkerBody(e.Gen, m)
	if err != nil {
		w.fail("MODEL", "MarkerBody: %v", err)
		return
	}
	if fails {
		ob := &obligation{Host: h, ETag: e.ETag, Body: body}
		b.Owed[h] = ob
		if on("obligation-in-memory-only") {
			b.Disk[h] = ob
		}
		w.owed[h][e.ETag] = true
		w.event("marker-owed")
		w.logf("box%d: %s: the marker PUT fails; owed (If-Match %s)", b.ID, h, e.ETag)
		return
	}
	if !w.putLock(h, body, hafresh.View{ETag: e.ETag}) {
		w.event("marker-void")
		return
	}
	if m.Clean {
		w.event("marker-clean")
	} else {
		w.event("marker-unclean")
	}
	w.markerLanded(h, m)
	w.logf("box%d: %s: released with a marker (clean %v, txid %d, files %s, min_txid %d)", b.ID, h, m.Clean, m.TXID, m.FilesGen, m.MinTXID)
	if m.Clean && e.ReplGen != "" && !w.scripted && w.fault(20) {
		w.hideNewest(h, e.ReplGen, 1+w.rng.Intn(4))
	}
}

// releaseUnclean is every release but the clean one: the acquire's cleanup
// after a late acknowledgement, a failed restore, and Close. The marker is
// unclean, at txid; settled only when nothing replicated under the lease
// (hafresh.Marker.Settled): the late-ack and failed-restore cleanups.
func (w *world) releaseUnclean(b *box, h string, e *entry, txid uint64, settled, markerFails bool) {
	delete(b.Entries, h)
	if !on("cleanup-deletes-lock") {
		w.deleteLock(h, e.ETag)
		w.logf("box%d: %s: released by deleting the lock", b.ID, h)
		return
	}
	m := hafresh.Marker{V: 1, Box: b.Self.Ref, IID: b.Self.IID, Lifetime: w.lifetime(h), TXID: txid, At: w.now(), Settled: settled, MinTXID: w.preSwitchBound(e)}
	w.putMarker(b, h, e, m, markerFails)
}

// closeHA is a failed wake's Close after replication started: the unit is
// stopped, the replicator finalizes (its final sync), then the unclean
// marker at the replica's position. straggler is a unit of the host the
// stop missed: while the host's slice holds it, the release is held
// (haHostEmpty, final review F1) with the lease held and renewing, the
// files publisher stopped, and the sweep retries it (tryRelease).
func (w *world) closeHA(b *box, h string, markerFails bool, straggler int) {
	e := b.Entries[h]
	w.stopMain(b, h)
	if straggler > 0 {
		b.Units[h] = append(b.Units[h], &unit{Running: true, Straggler: true, ExitAt: w.step + straggler})
	}
	if on("failed-wake-before-slice-empty") && !w.sliceEmpty(b, h) {
		e.Pub = nil // stopFiles ran first, and joined it
		e.Releasing = &sleepOpts{Failed: true, MarkerFails: markerFails}
		w.event("failed-wake-held")
		w.logf("box%d: %s: the failed wake's host slice is not proven empty; the lease is kept", b.ID, h)
		return
	}
	w.sync(b, h, false)
	w.releaseUnclean(b, h, e, e.Uploaded, false, markerFails)
}

// legacySleep is the legacy Close: the final sync, then a DELETE of the
// lock, If-Match.
func (w *world) legacySleep(b *box, h string) {
	e := b.Entries[h]
	w.stopMain(b, h)
	w.sync(b, h, false)
	delete(b.Entries, h)
	w.deleteLock(h, e.ETag)
	w.logf("box%d: %s: legacy release deleted the lock", b.ID, h)
}

// retryObligation is one retry of an owed marker: one PUT, If-Match the
// owed ETag. Success or a 412 ends it; anything else keeps it. false only
// when the PUT failed.
func (w *world) retryObligation(b *box, ob *obligation, fails bool) bool {
	if fails {
		w.logf("box%d: %s: the owed marker's retry fails", b.ID, ob.Host)
		return false
	}
	delete(b.Owed, ob.Host)
	delete(b.Disk, ob.Host)
	if w.putLock(ob.Host, ob.Body, hafresh.View{ETag: ob.ETag}) {
		if v := w.view(ob.Host); v.Lock.Release != nil {
			w.markerLanded(ob.Host, *v.Lock.Release)
		}
		w.event("obligation-discharged")
		w.logf("box%d: %s: the owed marker is written", b.ID, ob.Host)
	} else {
		w.event("obligation-void")
	}
	return true
}

// ---- agents ----

// crash kills b's agent: its memory goes (entries, pending acquires, owed
// markers not on disk, publishers); the host units outlive it as orphans.
func (w *world) crash(b *box) {
	w.die(b)
	w.event("crash")
	w.logf("box%d: the agent crashes", b.ID)
}

// die is every death of b's agent process: the uploads it had in flight
// are left to land (inFlight), and its memory goes.
func (w *world) die(b *box) {
	if b.Group != nil {
		b.Group.state.Close()
	}
	w.inFlight(b)
	w.landLate()
	b.Agent = agentDown
	b.Placement.Observations = map[string]placementObservation{}
	b.Placement.Peers = map[string]placementPeer{}
	for _, h := range w.hosts {
		for _, u := range b.Units[h] {
			if !u.Straggler {
				u.Orphan = true
			}
		}
	}
	b.Entries = map[string]*entry{}
	b.Pending = map[string]*pending{}
	b.Owed = map[string]*obligation{}
	b.Strays = nil
	b.Retire = nil
	b.AcquiredHere = map[string]bool{}
	b.Swept = false
}

// terminate is the instance's termination: everything crash does, and
// every unit's processes go with it (stragglers and orphans included), the
// disk goes (local copies, release records, obligations on disk), and the
// box never restarts. w.terminated is the truth; EC2 shows it 1 to 12
// steps later (one in a scripted world; a witness may move it).
func (w *world) terminate(b *box) {
	w.die(b)
	b.Units = map[string][]*unit{}
	b.Local = map[string]*localCopy{}
	b.Disk = map[string]*obligation{}
	d := 1
	if !w.scripted {
		d = 1 + w.rng.Intn(12)
	}
	w.terminated[b.Self.IID] = w.step
	w.visibleAt[b.Self.IID] = w.step + d
	w.event("terminate")
	w.logf("box%d: the instance %s is terminated; EC2 shows it from step %d", b.ID, b.Self.IID, w.step+d)
}

// lateWrite is an upload a dead agent process sent before it died: a
// replica upload (TXID, Ver), or a files manifest commit (Pub, Files). It
// lands at step At, under the dead process's pid. A generations holder's
// replica upload is tagged with the generation it was sent to (Gen) and
// the first TXID it covers (Min); a generations take that died with its
// switch in flight sends head.json's PUT (Switch).
type lateWrite struct {
	Box    *box
	PID    int
	Host   string
	At     int
	TXID   uint64
	Ver    int
	Pub    *publisher
	Files  files
	Gen    string
	Min    uint64
	Switch *genTake
	Snap   bool // a snapshot of the position, not the upload
}

// inFlight is what b's dying agent process had sent and not seen settle:
// for each host it holds, a seeded coin each for a replica upload, for a
// generation's snapshot (lastSnapshot) and for
// the commit of an in-flight files snapshot. The replica upload is of the
// position not yet uploaded; with none, of the tenant's last transaction,
// committed just before the death (not once the release has stopped the
// unit). Only a running agent sends, and only while its lease has time
// left: a hung agent, or one whose lease has expired, has nothing in
// flight. A scripted world draws nothing; its witness calls lateUpload.
func (w *world) inFlight(b *box) {
	if w.scripted || b.Agent != agentUp {
		return
	}
	for _, h := range w.hosts {
		e, l := b.Entries[h], b.Local[h]
		if e == nil || stepOf(e.Expires) <= w.step {
			continue
		}
		if e.taking() {
			// A take between its restore and its switch: nothing
			// replicated, but its fence and switch may be in flight.
			if w.pct(50) {
				w.inFlightSwitch(b, h, w.landing(e))
			}
			continue
		}
		if l != nil && (l.TXID > e.Uploaded || e.Releasing == nil) && w.pct(50) {
			if l.TXID == e.Uploaded {
				w.tenantWrite(b, h, false)
			}
			w.lateUpload(b, h, true, w.landing(e))
		}
		if l != nil && (l.TXID > e.Uploaded || e.Releasing == nil) {
			w.lastSnapshot(b, h, w.landing(e))
		}
		if pub := e.Pub; pub != nil && pub.Inflight != nil && !pub.Broken && w.pct(50) {
			w.lateUpload(b, h, false, w.landing(e))
		}
	}
}

// landing is a seeded step from now up to the last step of the lease, at
// most TTL - 1 steps after its last renewal: an upload sent now completes
// within the lease, never before it was sent and never after expiry.
func (w *world) landing(e *entry) int {
	return w.step + w.rng.Intn(stepOf(e.Expires)-w.step)
}

// lateUpload is an upload b's agent process sent for h before it died, a
// replica upload of its local position (replica) or the commit of its
// in-flight files snapshot, landing at step at (now or later) through
// replicaWrite or manifestWrite with the dead pid. It
// models P1a's and the legacy path's assumption: an upload already sent
// settles within the lease. The writer oracle (checkHolder) fails I1 if it
// lands after another process took the lock.
func (w *world) lateUpload(b *box, h string, replica bool, at int) {
	if at < w.step {
		w.fail("MODEL", "box%d: %s: an upload sent at step %d cannot complete at step %d", b.ID, h, w.step, at)
		return
	}
	lw := &lateWrite{Box: b, PID: b.PID, Host: h, At: at}
	what := "manifest commit"
	if replica {
		l := b.Local[h]
		lw.TXID, lw.Ver = l.TXID, l.Ver
		if e := b.Entries[h]; e != nil && e.GenName != "" {
			lw.Gen, lw.Min = e.ReplGen, e.Uploaded+1
		}
		what = fmt.Sprintf("replica upload txid %d", l.TXID)
	} else {
		pub := b.Entries[h].Pub
		lw.Pub, lw.Files = pub, pub.Inflight.Files
		pub.Inflight = nil
	}
	w.late = append(w.late, lw)
	w.event("late-upload")
	w.logf("box%d: %s: pid %d dies with a %s in flight; it lands at step %d", b.ID, h, b.PID, what, at)
}

// landLate lands every late upload whose step has come.
func (w *world) landLate() {
	var keep []*lateWrite
	for _, lw := range w.late {
		if lw.At > w.step {
			keep = append(keep, lw)
			continue
		}
		w.logf("box%d: %s: an upload sent by the dead pid %d lands", lw.Box.ID, lw.Host, lw.PID)
		switch {
		case lw.Switch != nil:
			w.landSwitch(lw)
		case lw.Pub != nil:
			w.manifestWrite(lw.Box, lw.Pub, lw.Files)
		case lw.Snap:
			w.genSnapshot(lw.Box, lw.PID, lw.Host, lw.Gen, lw.TXID, lw.Ver)
		case lw.Gen != "":
			w.genWrite(lw.Box, lw.PID, lw.Host, lw.Gen, lw.Min, lw.TXID, lw.Ver, fmt.Sprintf("replica upload txid %d", lw.TXID))
		default:
			w.replicaWrite(lw.Box, lw.PID, lw.Host, lw.TXID, lw.Ver)
		}
	}
	w.late = keep
}

// restart starts a new agent process: its startup sweep (which, when it
// succeeds, proves every unit on the box stopped) and the obligations on
// disk.
func (w *world) restart(b *box, sweepOK bool) {
	b.Agent = agentUp
	b.PID = w.newPID()
	b.Swept = sweepOK
	if sweepOK {
		b.Units = map[string][]*unit{}
	}
	for h, ob := range b.Disk {
		b.Owed[h] = ob
	}
	w.event("restart")
	w.logf("box%d: the agent restarts as pid %d (sweep ok %v)", b.ID, b.PID, sweepOK)
}

func (w *world) hang(b *box, d int) {
	b.Agent = agentHung
	b.HungTill = w.step + d
	w.event("hang")
	w.logf("box%d: the agent hangs for %d ticks", b.ID, d)
}

// plant writes objects under a host's prefix whose lock is absent: what an
// earlier life of the name, or a hand, left behind.
func (w *world) plant(h string) {
	p := w.s3[h]
	ver := w.newVer()
	for i := uint64(1); i <= 3; i++ {
		p.Chain = append(p.Chain, ltx{TXID: i, Ver: ver, Box: -1})
	}
	p.MaxTXID, p.HeadVer = 3, ver
	p.Gen, p.Files = 1, files{Ver: w.newVer()}
	p.Planted = true
	w.event("leftovers-planted")
	w.logf("%s: leftover objects planted under an absent lock", h)
}

// ---- the random walk ----

func (w *world) randomBox() *box    { return w.boxes[w.rng.Intn(len(w.boxes))] }
func (w *world) randomHost() string { return w.hosts[w.rng.Intn(len(w.hosts))] }

func (w *world) randomWakeOpts() wakeOpts {
	var o wakeOpts
	n := w.rng.Intn(100)
	if !w.calm() {
		o.LateAck = n < 5
		o.RestoreFails = n >= 5 && n < 10
		o.FailAfterRepl = n >= 10 && n < 15
		if o.FailAfterRepl && w.pct(50) {
			o.Straggler = 1 + w.rng.Intn(3)
		}
		o.CrashBeforeRestore = n >= 15 && n < 18
	}
	o.SettleFails = w.fault(30)
	o.MarkerFails = w.fault(15)
	if w.fault(30) {
		o.TakeDelay = 1 + w.rng.Intn(8)
	}
	o.RetireDelay = 1 + w.rng.Intn(3)
	return o
}

func (w *world) randomSleepOpts() sleepOpts {
	var o sleepOpts
	if w.fault(20) {
		o.Straggler = 1 + w.rng.Intn(3)
	}
	o.FinalIncomplete = w.fault(10)
	o.SyncFails = w.fault(10)
	o.MarkerFails = w.fault(15)
	return o
}

// idle reports whether b's agent has nothing in flight for h.
func idle(b *box, h string) bool { return b.Entries[h] == nil && b.Pending[h] == nil }

func init() {
	actions = append(actions,
		action{"placed-request", 12, func(w *world) bool {
			b, h := w.randomBox(), w.randomHost()
			if b.Agent != agentUp || b.Pending[h] != nil {
				return false
			}
			w.requestPlaced(b, h, false)
			w.event("placed-request")
			return true
		}},
		action{"placement-fold", 3, func(w *world) bool {
			b := w.randomBox()
			w.foldPlacement(b)
			return true
		}},
		action{"peer-wake-fault", 2, func(w *world) bool {
			b := w.randomBox()
			modes := []string{"none", "refuse", "hang", "zero", "out-of-view", "dial", ""}
			mode := modes[w.rng.Intn(len(modes))]
			if w.calm() {
				mode = ""
			}
			w.peerWakeFault(b.Self.Ref, mode)
			return true
		}},
		// A request at a random box: a write where the host is awake there,
		// else a wake.
		action{"request", 30, func(w *world) bool {
			b, h := w.randomBox(), w.randomHost()
			o := w.randomWakeOpts()
			if b.Agent != agentUp || b.Pending[h] != nil {
				return false
			}
			if e := b.Entries[h]; e != nil {
				if e.Releasing != nil || e.taking() {
					return false
				}
				w.tenantWrite(b, h, w.pct(40))
				return true
			}
			w.logf("box%d: %s: wake: %s", b.ID, h, w.wake(b, h, o, nil))
			return true
		}},
		// A wake's GET and classification, whose PUT comes later
		// (wake-finish): concurrent cold wakes, a lock changing between
		// GET and PUT.
		action{"wake-begin", 5, func(w *world) bool {
			b, h := w.randomBox(), w.randomHost()
			settle := w.fault(30)
			if b.Agent != agentUp || !idle(b, h) || w.consultsStaleIndex(b, h) {
				return false
			}
			if ob := b.Owed[h]; ob != nil && !w.retryObligation(b, ob, settle) {
				w.event("refused-settle")
				return true
			}
			v := w.view(h)
			if why := w.classify(b, h, v); why != "" {
				w.logf("box%d: %s: wake refused at its read: %s", b.ID, h, why)
				return true
			}
			b.Pending[h] = &pending{View: v, At: w.step}
			w.logf("box%d: %s: read %s and classified it; the PUT is pending", b.ID, h, viewWord(v))
			return true
		}},
		action{"wake-finish", 5, func(w *world) bool {
			type bh struct {
				b *box
				h string
			}
			var ps []bh
			for _, b := range w.boxes {
				for _, h := range w.hosts {
					if b.Agent == agentUp && b.Pending[h] != nil {
						ps = append(ps, bh{b, h})
					}
				}
			}
			if len(ps) == 0 {
				return false
			}
			x := ps[w.rng.Intn(len(ps))]
			pd := x.b.Pending[x.h]
			delete(x.b.Pending, x.h)
			w.logf("box%d: %s: the pending PUT (read at step %d): %s", x.b.ID, x.h, pd.At, w.wake(x.b, x.h, wakeOpts{MarkerFails: w.fault(15)}, pd))
			return true
		}},
		action{"sleep", 10, func(w *world) bool {
			b, h := w.randomBox(), w.randomHost()
			o := w.randomSleepOpts()
			e := b.Entries[h]
			if b.Agent != agentUp || e == nil || e.Releasing != nil || e.taking() {
				return false
			}
			w.sleep(b, h, o)
			return true
		}},
		// A write to a box's local copy while the host sleeps there: the
		// database (into the WAL, maybe checkpointed) or the files tree.
		action{"tenant-write-asleep", 3, func(w *world) bool {
			b, h := w.randomBox(), w.randomHost()
			dbWrite, ckpt := w.pct(50), w.pct(50)
			l := b.Local[h]
			if w.calm() || l == nil || !l.DBExists || b.Entries[h] != nil || len(b.Units[h]) > 0 {
				return false
			}
			if dbWrite {
				l.TXID++
				l.Ver = w.newVer()
				l.WALEmpty = false
				if ckpt {
					w.checkpoint(l)
				}
			} else {
				l.Files = files{Ver: w.newVer()}
				l.TreeMeta = w.newClock()
			}
			w.logf("box%d: %s: the local copy changes while the host sleeps (db %v)", b.ID, h, dbWrite)
			return true
		}},
		action{"agent-crash", 2, func(w *world) bool {
			b := w.randomBox()
			if w.calm() || b.Agent == agentDown {
				return false
			}
			w.crash(b)
			return true
		}},
		// The instance is terminated, at the rate of a crash, in the odd
		// seeds' worlds only (w.terminations). At most one a world: a
		// terminated box never comes back, so more would leave most worlds
		// with one box for most of the walk.
		action{"terminate", 2, func(w *world) bool {
			b := w.randomBox()
			if !w.terminations || w.calm() || len(w.terminated) > 0 {
				return false
			}
			w.terminate(b)
			return true
		}},
		action{"agent-restart", 6, func(w *world) bool {
			b := w.randomBox()
			sweepOK := !w.fault(30)
			if b.Agent != agentDown || w.isTerminated(b) {
				return false
			}
			w.restart(b, sweepOK)
			return true
		}},
		// A hang, mostly past the TTL, then the agent resumes by itself.
		action{"agent-hang", 2, func(w *world) bool {
			b := w.randomBox()
			d := 1 + w.rng.Intn(ttlTicks)
			if w.pct(70) {
				d = ttlTicks + 1 + w.rng.Intn(6)
			}
			if w.calm() || b.Agent != agentUp {
				return false
			}
			w.hang(b, d)
			return true
		}},
		action{"plant-leftovers", 1, func(w *world) bool {
			h := w.randomHost()
			p := w.s3[h]
			if w.calm() || p.ETag != "" || !p.empty() {
				return false
			}
			for _, b := range w.boxes {
				if b.Pending[h] != nil {
					return false
				}
			}
			w.plant(h)
			return true
		}},
		// A request at a box whose lifetime index holds a stale negative
		// entry for the host: the legacy acquire classifies the lock first.
		action{"legacy-wake", 3, func(w *world) bool {
			type bh struct {
				b *box
				h string
			}
			var ps []bh
			for _, b := range w.boxes {
				for _, h := range w.hosts {
					if b.Agent == agentUp && idle(b, h) && w.consultsStaleIndex(b, h) {
						ps = append(ps, bh{b, h})
					}
				}
			}
			if len(ps) == 0 {
				return false
			}
			x := ps[w.rng.Intn(len(ps))]
			w.logf("box%d: %s: wake by a stale index: %s", x.b.ID, x.h, w.wake(x.b, x.h, wakeOpts{}, nil))
			return true
		}},
	)
}

func (w *world) peerWakeFault(ref, mode string) { w.peerFaults[ref] = mode }
func (w *world) boxRef(ref string) *box {
	for _, b := range w.boxes {
		if b.Self.Ref == ref {
			return b
		}
	}
	return nil
}
func (w *world) requestPlaced(b *box, h string, hopped bool) {
	w.requestPlacedAt(b, h, hopped, 0)
	w.check()
}
func (w *world) requestPlacedAt(b *box, h string, hopped bool, depth int) {
	p := b.Placement
	p.MaxHops = max(p.MaxHops, depth)
	if depth > 1 {
		w.fail("hop", "request forwarded more than once")
		return
	}
	if b.Agent != agentUp || w.isTerminated(b) || !p.Routes[h] {
		return
	}
	if b.Entries[h] != nil {
		return
	}
	local := func() {
		p.Begins++
		b.StaleNeg[h] = false // The request carries the born-HA route.
		w.logf("placed box%d %s local: %s", b.ID, h, w.wake(b, h, wakeOpts{}, nil))
		if b.Entries[h] != nil {
			delete(p.Observations, h)
		}
	}
	if hopped && on("placement-onward-hop") {
		local()
		return
	}
	obs, ok := p.Observations[h]
	if ok && !obs.suspectUntil.IsZero() {
		if w.now().Before(obs.suspectUntil) {
			return
		}
		delete(p.Observations, h)
		ok = false
	}
	if !ok || !w.now().Before(obs.until) {
		p.FrontReads++
		p.Sequence++
		obs = placementObservation{view: w.view(h), until: w.now().Add(10 * time.Second), generation: p.Sequence}
		if !obs.view.Absent && obs.view.Lock.Release == nil && !w.now().After(obs.view.Lock.ExpiresAt) {
			if o, valid := hafresh.ParseOwner(obs.view.Lock.Owner); valid && o.HA && o.Ref != b.Self.Ref && o.IID != b.Self.IID {
				obs.holder = o.Ref
				obs.until = w.now().Add(time.Hour)
			}
		}
		p.Observations[h] = obs
	}
	s := w.coldSnapshot(b, h)
	v := obs.view
	if !on("placement-ignores-expired-owner") && !v.Absent && v.Lock.Release == nil && w.now().After(v.Lock.ExpiresAt) {
		v = hafresh.View{Absent: true}
	}
	if !on("placement-ignores-releaser") && v.Lock.Release != nil {
		m := *v.Lock.Release
		m.Clean = false
		v.Lock.Release = &m
	}
	if !on("placement-ignores-room") {
		for i := range s.Serving {
			s.Serving[i].MemFreeMiB = 1000 - s.Serving[i].MemFreeMiB
		}
	}
	peers := activator.PlacementPeerView{Suspect: map[string]bool{}}
	if on("placement-ignores-suspect-box") {
		for ref, e := range p.Peers {
			if w.now().Before(e.until) {
				peers.Suspect[ref] = true
			}
		}
	}
	observation := &v
	if p.ProbeError {
		observation = nil
		delete(p.Observations, h)
	}
	d := activator.DecidePlacement(placedRoute(h), b.Self, observation, s, true, peers, w.now())
	// Caller regressions: incorrectly require placement capability or folded
	// membership before honoring the production rule's local/Base answer.
	if !on("placement-ignores-switch") && !s.Enabled && d.Kind == activator.Base {
		return
	}
	if !on("placement-requires-published-self-host") && !p.Hosts[h] && (d.Kind == activator.Base || d.Ref == b.Self.Ref) {
		return
	}
	ref, kind := d.Ref, edge.Placement
	if d.Kind == activator.Recovery {
		kind = edge.Recovery
	}
	if obs.holder != "" {
		ref = obs.holder
		kind = edge.Holder
	} else {
		if d.Kind == activator.Refuse {
			return
		}
		if d.Kind == activator.Base || ref == b.Self.Ref {
			local()
			return
		}
	}
	target := w.boxRef(ref)
	if target == nil {
		local()
		return
	}
	e, exists := p.Peers[ref]
	if !exists {
		p.Sequence++
		e.epoch = p.Sequence
		p.Peers[ref] = e
	}
	token := e.epoch
	generation := obs.generation
	p.Attempts[ref]++
	p.Hops++
	if f := p.BeforeForward; f != nil {
		p.BeforeForward = nil
		f()
	}
	mode := w.peerFaults[ref]
	res := edge.ForwardResult{Ref: ref, Kind: kind, Outcome: edge.ForwardDone, Status: 204}
	if target.Agent != agentUp || w.isTerminated(target) {
		mode = "dial"
	}
	switch mode {
	case "none":
		res.Status = 503
		res.Holder = "none"
	case "refuse":
		res.Status = 503
	case "hang":
		res.Status = 502
	case "zero":
		res.Status = 0
	case "dial":
		res.Status = 503
		res.Outcome = edge.ForwardUnreachable
	case "out-of-view":
		res.Status = 0
		res.Outcome = edge.ForwardNotInView
	default:
		w.requestPlacedAt(target, h, true, depth+1)
		if target.Entries[h] == nil {
			res.Status = 503
			res.Holder = "none"
			now := w.view(h)
			if !now.Absent && now.Lock.Release == nil && !w.now().After(now.Lock.ExpiresAt) {
				if owner, valid := hafresh.ParseOwner(now.Lock.Owner); valid && owner.HA {
					res.Holder = owner.Ref
				}
			}
		}
	}
	w.notePlaced(b, h, res, generation, token)
	if res.Outcome == edge.ForwardNotInView && (kind != edge.Placement || !on("placement-local-fallback")) {
		local()
	}
}
func (w *world) notePlaced(b *box, h string, res edge.ForwardResult, generation, token uint64) {
	p := b.Placement
	obs, ok := p.Observations[h]
	// Production discards hint outcomes after a local begin or a newer holder answer.
	if b.Entries[h] != nil || b.Pending[h] != nil || res.Kind != edge.Holder && ok && obs.holder != "" || res.Kind == edge.Holder && (!ok || obs.generation != generation) {
		return
	}
	e, ok := p.Peers[res.Ref]
	if !ok || e.epoch != token {
		return
	}
	named := res.Holder != "" && res.Holder != "none"
	success := res.Outcome == edge.ForwardDone && (res.Status == 101 || res.Status >= 200 && res.Status < 400) && res.Holder != "none"
	failure := res.Holder == "none" || res.Outcome != edge.ForwardDone || res.Status == 0 || res.Status == 502 || res.Status == 503
	if named || success {
		e.until = time.Time{}
	} else if failure {
		if res.Kind == edge.Holder {
			if res.Outcome == edge.ForwardUnreachable {
				obs.suspectUntil = w.now().Add(10 * time.Second)
				p.Observations[h] = obs
			} else {
				delete(p.Observations, h)
			}
			return
		}
		if on("placement-refusal-clears-suspect") || res.Outcome == edge.ForwardUnreachable {
			e.until = w.now().Add(10 * time.Second)
		}
		if !on("placement-drops-negative-on-refusal") {
			delete(p.Observations, h)
		}
	} else {
		return
	}
	p.Sequence++
	e.epoch = p.Sequence
	p.Peers[res.Ref] = e
	if named && ok && obs.generation == generation && w.now().Before(obs.until) {
		obs.holder = res.Holder
		obs.until = w.now().Add(time.Hour)
		p.Observations[h] = obs
	}
}
