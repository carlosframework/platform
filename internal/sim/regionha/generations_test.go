package regionha

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Storage generations (spec
// docs/superpowers/specs/2026-11-12-region-ha-storage-generations-design.md,
// §2 G1-G5, §4, §5, §7, §8). A host in generations mode has head.json
// (headObj) and a set of generations (generation), each a self-contained
// prefix of LTX objects. Every take writes lock generation N with
// carlos_generation g-N and starts g-N: it reads head.json, plans at the
// current generation's newest L0, copies the plan into g-N, restores (or
// keeps), fences the files manifest and switches head.json to g-N with
// If-Match (lease.StartGeneration, Take.Switch; activator
// restoreHAGenerations). The holder then replicates only into g-N; a late
// write of an earlier holder lands in that holder's own generation. Every
// box's switch is `fast` (hafresh.Proofs.GenerationsFast), so a
// generations lock is taken before its expiry on a termination or
// emptiness proof, and an unsettled marker opens at once (§5.3).
//
// The model's own scale: a tick is a minute, so the restore window (seven
// days) and the abandoned age (a day) are scaled down to historyTicks and
// abandonedTicks, inside the walk. The model's uploads are all L0 files
// (one sync is one file, covering the TXIDs it uploaded), so a
// generation's newest L0 is its newest object.
//
// The invariants this adds (invariants_test.go):
//   - G1, own prefix: every replica write into a generation comes from the
//     process whose take created it;
//   - I1g: no late write ever lands in the generation head.json names
//     while the lock's holder replicates into it (a write of a process
//     that does not hold the lock, replica or files manifest, never lands
//     where the serving holder reads and writes), and no restore reads two
//     generations or a retired one;
//   - G2, one authority: while a holder that switched holds the lock,
//     head.json names its generation;
//   - I2g, the bound: a take never starts below the TXID a clean release
//     recorded, carried by every release before a switch as min_txid;
//   - R8, retirement: a retirement pass never deletes a generation
//     head.json names (current, predecessor or history) or that a take is
//     building or serving.

const (
	rootGen        = replicagen.Root
	historyTicks   = 60 // SnapshotRetention + RetireGrace, scaled
	abandonedTicks = 30 // lease.AbandonedAge, scaled
)

// genObj is one LTX object of a generation, covering Min..Max, holding the
// content version Ver at Max. ListedAt is the first step a listing shows
// it (a file the start rule must not miss; see hideNewest).
type genObj struct {
	Min, Max uint64
	Ver      int
	Snap     bool // a snapshot, 1..Max: maybe past every upload (gensnapshots_test.go)
	Mixed    bool // a snapshot by a release that can mix two moments, wherever it was copied since
	Box, PID int
	At       int
	ListedAt int
}

// generation is one g-<N>: the take that created it (its holder process),
// its objects, and the TXID its copy ended at. Base is set only by the
// gen-copy mutation: the start refers to Base's objects at or below Start
// instead of copying them. Deleted is retirement's work.
type generation struct {
	Name      string
	LockGen   int64
	Box, PID  int
	Objs      []genObj
	Start     uint64
	Base      string
	CreatedAt int
	Deleted   bool
	Trusted   bool // written by a release whose snapshots are of one moment
	Point     bool // an operator's copy: nobody writes to it
	StartSnap bool // its copy ends in a snapshot the take trusted, with no upload there
}

func (g *generation) newest() (uint64, int) {
	var txid uint64
	var ver int
	for _, o := range g.Objs {
		if o.Max >= txid {
			txid, ver = o.Max, o.Ver
		}
	}
	return txid, ver
}

// histEntry is a head.json history entry: an earlier generation and the
// step it stopped being current.
type histEntry struct {
	Gen     string
	EndedAt int
	Trusted bool
}

// headObj is head.json (lease.Head) with its ETag.
type headObj struct {
	Gen       string
	ETag      string
	LockGen   int64
	Pred      string
	Start     uint64
	CreatedAt int
	History   []histEntry
	Trusted   bool // created_by.writer: what the taker recorded of itself
	StartSnap bool // start_snapshot
}

// names is every generation the head names: current, predecessor, history.
func (hd *headObj) names() []string {
	out := []string{hd.Gen}
	if hd.Pred != "" {
		out = append(out, hd.Pred)
	}
	for _, e := range hd.History {
		out = append(out, e.Gen)
	}
	return out
}

func (hd headObj) clone() headObj {
	hd.History = append([]histEntry(nil), hd.History...)
	return hd
}

// genTake is one take of a new generation (lease.Take): g-N, the
// generation G it copied from, the TXID T the copy ends at, head.json as
// step 1 read it, the bound it enforced, the manifest generation its
// files restore read (the fence's If-Match), and, for a take whose switch
// is still to come, the step it runs.
type genTake struct {
	Gen         string
	LockGen     int64
	From        string
	T           uint64
	Empty       bool
	Found       bool
	ETag        string
	Prev        headObj
	Bound       uint64
	FilesBase   int
	DoneAt      int
	RetireDelay int
	Retried     bool
}

// retirePass is a holder's retirement pass (lease.Held.Retire), started
// in the background once it switched: the head its switch wrote, its lock
// generation, the history entries that switch dropped, and the step it
// runs.
type retirePass struct {
	Host string
	Head headObj
	Mine int64
	Left []string
	At   int
}

// genOn turns the storage-generations switch on for h, on every box, as
// `fast` (CARLOS_HA_GENERATIONS=fast).
func (w *world) genOn(h string) {
	p := w.s3[h]
	if p.GenMode {
		return
	}
	p.GenMode = true
	if p.Gens == nil {
		p.Gens = map[string]*generation{}
	}
	w.event("gen-switch-on")
	w.logf("%s: the storage generations switch is on (fast) on every box", h)
}

func genLockGen(name string) (int64, bool) {
	s, ok := strings.CutPrefix(name, "g-")
	if !ok || len(s) != 20 {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// holdsLock reports whether b's process pid holds h's lock now (checkHolder
// without its failure).
func (w *world) holdsLock(b *box, pid int, h string) bool {
	v := w.view(h)
	if v.Absent || v.Lock.Release != nil {
		return false
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	return ok && o.Ref == b.Self.Ref && o.IID == b.Self.IID && o.PID == pid
}

// lockHolder is the box and entry that hold h's lock now: the lease whose
// ETag an awake entry holds. nil when the lock is absent, a marker, or a
// lease whose process is gone.
func (w *world) lockHolder(h string) (*box, *entry) {
	p := w.s3[h]
	if p.ETag == "" {
		return nil, nil
	}
	for _, b := range w.boxes {
		if e := b.Entries[h]; e != nil && e.ETag == p.ETag {
			return b, e
		}
	}
	return nil, nil
}

// rootObjs is the root layout's LTX files as objects (the root generation,
// @root): each upload covers the TXIDs after the one before it. A second
// upload of one TXID is the same key: the later version is current.
func (w *world) rootObjs(h string) []genObj {
	p := w.s3[h]
	if p.RootRetired {
		return nil
	}
	chain := append([]ltx(nil), p.Chain...)
	sort.SliceStable(chain, func(i, j int) bool { return chain[i].TXID < chain[j].TXID })
	var out []genObj
	prev := uint64(0)
	for _, c := range chain {
		if c.TXID == prev && len(out) > 0 {
			out[len(out)-1].Ver = c.Ver
			continue
		}
		out = append(out, genObj{Min: prev + 1, Max: c.TXID, Ver: c.Ver, Box: c.Box, PID: c.PID})
		prev = c.TXID
	}
	return out
}

// listGen is a ListObjectVersions of one generation's prefix at this step:
// its current objects a listing shows now.
func (w *world) listGen(h, name string) []genObj {
	if name == rootGen {
		return w.rootObjs(h)
	}
	g := w.s3[h].Gens[name]
	if g == nil || g.Deleted {
		return nil
	}
	var out []genObj
	for _, o := range g.Objs {
		if o.ListedAt <= w.step {
			out = append(out, o)
		}
	}
	return out
}

// hasObjects reports whether a ListDirs of the location shows generation
// name: it holds at least one current object.
func (w *world) hasObjects(h, name string) bool {
	if name == rootGen {
		return len(w.rootObjs(h)) > 0
	}
	g := w.s3[h].Gens[name]
	return g != nil && !g.Deleted && len(g.Objs) > 0
}

// genState is generation name's position and content as a restore of it
// ends: its newest object (with a Base, the gen-copy mutation, Base's
// objects at or below Start count too). No checks: checkServe's view.
func (w *world) genState(h, name string) (uint64, int, []string) {
	if name == rootGen {
		p := w.s3[h]
		return p.MaxTXID, p.HeadVer, []string{rootGen}
	}
	g := w.s3[h].Gens[name]
	if g == nil {
		return 0, 0, nil
	}
	txid, ver := g.newest()
	from := []string{name}
	if g.Base != "" {
		from = append(from, g.Base)
		if txid == 0 {
			for _, o := range w.baseObjs(h, g.Base) {
				if o.Max <= g.Start && o.Max >= txid {
					txid, ver = o.Max, o.Ver
				}
			}
		}
	}
	return txid, ver, from
}

func (w *world) baseObjs(h, name string) []genObj {
	if name == rootGen {
		return w.rootObjs(h)
	}
	if g := w.s3[h].Gens[name]; g != nil && !g.Deleted {
		return g.Objs
	}
	return nil
}

// readGen is a restore of generation name (lease.RestoreTake): I1g's read
// half, one generation and never a retired one.
func (w *world) readGen(h, name, what string) (uint64, int) {
	txid, ver, from := w.genState(h, name)
	if from == nil {
		w.fail("MODEL", "%s: %s of %s, which does not exist", h, what, name)
		return 0, 0
	}
	if len(from) > 1 {
		w.fail("I1g", "%s: %s reads %d generations %v; a restore binds one (G5)", h, what, len(from), from)
	}
	for _, n := range from {
		if g := w.s3[h].Gens[n]; g != nil && g.Deleted || n == rootGen && w.s3[h].RootRetired {
			w.fail("I1g", "%s: %s reads %s, which retirement deleted", h, what, n)
		}
	}
	return txid, ver
}

// planStart is lease.PlanStart over the model: one listing of the current
// generation G (head.json's, or @root), T its newest L0, and a plan from
// TXID 1 to exactly T, or a refusal. bound is the take's lower bound (a
// clean marker's TXID, or the min_txid a failed take carried forward).
func (w *world) planStart(h string, found bool, head headObj, bound uint64, old bool) (from string, T uint64, plan []genObj, empty bool, refusal string) {
	from = rootGen
	if found {
		from = head.Gen
	}
	listed := w.listGen(h, from)
	T = w.genEnd(listed, found && head.Trusted, old, head)
	if T == 0 {
		if len(listed) == 0 && (!found || head.Start == 0 && head.Pred == "") {
			if bound > 0 {
				return from, 0, nil, false, "clean_marker_above_l0"
			}
			return from, 0, nil, true, ""
		}
		return from, 0, nil, false, "no_l0"
	}
	if bound > T {
		return from, T, nil, false, "clean_marker_above_l0"
	}
	pos := uint64(0)
	for pos < T {
		best := -1
		for i, o := range listed {
			if o.Min <= pos+1 && o.Max > pos && o.Max <= T && (best < 0 || o.Max >= listed[best].Max) {
				best = i
			}
		}
		if best < 0 {
			return from, T, nil, false, "no_plan_to_l0"
		}
		plan = append(plan, listed[best])
		pos = listed[best].Max
	}
	if last := plan[len(plan)-1]; last.Snap {
		// The upload ending at T, when there is one, goes along.
		for _, o := range listed {
			if !o.Snap && o.Max == T {
				plan = append(plan, o)
				break
			}
		}
	}
	return from, T, plan, false, ""
}

// viewBound is hafresh.View.TakeBound of the lock an acquire took over: a
// marker's bound, or a held lock's carlos_min_txid; 0 over an absent lock.
func viewBound(v hafresh.View) uint64 { return v.TakeBound() }

// preSwitchBound is the min_txid a release of e writes (lease
// preSwitchBound): for a generations lock whose take has not switched
// head.json, the bound that take enforced or would have; 0 otherwise.
func (w *world) preSwitchBound(e *entry) uint64 {
	if e.GenName == "" || e.Switched || !on("gen-min-txid") {
		return 0
	}
	b := viewBound(e.View)
	if e.Take != nil && e.Take.Bound > b {
		b = e.Take.Bound
	}
	return b
}

// genWrite is one replica upload of a generations holder, covering
// min..max, into gen: the writer's own generation, where its confined
// client (§5.1) puts every request, a late one included. G1 and I1g's
// write half are checked as it lands.
func (w *world) genWrite(b *box, pid int, h, gen string, min, max uint64, ver int, what string) {
	p := w.s3[h]
	if !on("gen-confined-writer") && p.Head != nil {
		gen = p.Head.Gen // the write lands where head.json points as it lands
	}
	if !w.holdsLock(b, pid, h) && p.Head != nil && gen == p.Head.Gen {
		if hb, he := w.lockHolder(h); he != nil && he.Switched && he.ReplGen == gen {
			w.fail("I1g", "%s: a late %s by box%d (pid %d) lands in %s, the generation head.json names, while box%d serves from it (lock %s)",
				h, what, b.ID, pid, gen, hb.ID, w.lockString(h))
		}
	}
	g := p.Gens[gen]
	if g == nil {
		w.fail("MODEL", "%s: %s by box%d into %s, which no take created", h, what, b.ID, gen)
		return
	}
	if g.Box != b.ID || g.PID != pid {
		w.fail("G1", "%s: %s by box%d (pid %d) lands in %s, which the take of box%d (pid %d) created",
			h, what, b.ID, pid, gen, g.Box, g.PID)
	}
	if top := g.uploaded(); max <= top {
		w.fail("I1", "box%d (pid %d) uploaded txid %d into %s of %s, which already holds %d", b.ID, pid, max, gen, h, top)
	}
	g.Objs = append(g.Objs, genObj{Min: min, Max: max, Ver: ver, Box: b.ID, PID: pid, At: w.step, ListedAt: w.step})
	w.logf("box%d: %s: uploaded txid %d..%d into %s", b.ID, h, min, max, gen)
}

// checkGenManifest is I1's manifest half restated for a generations
// holder's publisher: a commit of a process that does not hold the lock
// may land before the successor's files fence (which then fails, or the
// successor restores it), never once the successor serves.
func (w *world) checkGenManifest(b *box, pub *publisher) {
	if w.holdsLock(b, pub.PID, pub.Host) {
		return
	}
	if hb, he := w.lockHolder(pub.Host); he != nil && he.Switched {
		w.fail("I1g", "%s: a late manifest commit by box%d (pid %d) lands while box%d serves (lock %s)",
			pub.Host, b.ID, pub.PID, hb.ID, w.lockString(pub.Host))
	}
}

// ---- the take (lease.StartGeneration, Take.Switch; activator restoreHAGenerations) ----

// wakeGen is the rest of a wake whose acquire wrote a generations lock:
// the take's steps 0-4, the keep or the restore, then (now, or at DoneAt
// when the take pauses) the files fence and the switch.
func (w *world) wakeGen(b *box, h string, e *entry, o wakeOpts) string {
	p := w.s3[h]
	l := w.local(b, h)
	t := &genTake{Gen: e.GenName, LockGen: e.Gen, Bound: viewBound(e.View), RetireDelay: o.RetireDelay, Retried: o.Retried}
	e.Take, e.ReplGen = t, e.GenName
	if e.View.Absent {
		// Step 0, a first wake over a proven-empty prefix: head.json for an
		// empty g-N, create-only; boot fresh.
		p.Gens[t.Gen] = &generation{Name: t.Gen, LockGen: e.Gen, Box: b.ID, PID: b.PID, CreatedAt: w.step, Trusted: !b.Old}
		t.Empty, t.FilesBase = true, p.Gen
		w.setAside(l)
		w.fresh(l)
		w.event("gen-first")
		w.event("fresh")
		return w.finishTake(b, h, e, o)
	}
	if e.View.Lock.Release == nil && e.View.Lock.MinTXID > 0 {
		// A take that died before its switch left its bound in its held
		// lock (carlos_min_txid): this take enforces it.
		w.event("gen-bound-held")
	}
	if p.Head != nil {
		t.Found, t.ETag, t.Prev = true, p.Head.ETag, p.Head.clone()
	}
	from, T, plan, empty, refusal := w.planStart(h, t.Found, t.Prev, t.Bound, b.Old)
	if refusal != "" {
		w.event("gen-refused")
		w.event("gen-refused-" + refusal)
		w.logf("box%d: %s: the generation start is refused: %s (bound %d, newest L0 %d)", b.ID, h, refusal, t.Bound, T)
		w.releaseUnclean(b, h, e, 0, true, o.MarkerFails)
		return "refused: generation " + refusal
	}
	if !on("gen-new-prefix") && from != rootGen {
		// Mutated: no new generation. The holder restores and replicates
		// into G itself, as the shared prefix did (no copy, no switch).
		t.From, t.T, e.ReplGen = from, T, from
		return w.keepOrRestore(b, h, e, o, l, true)
	}
	t.From, t.T, t.Empty = from, T, empty
	g := &generation{Name: t.Gen, LockGen: e.Gen, Box: b.ID, PID: b.PID, Start: T, CreatedAt: w.step, Trusted: !b.Old, StartSnap: !b.Old && endsInSnapshot(plan)}
	w.checkGenEnd(fmt.Sprintf("box%d", b.ID), b.Old, h, from, T, t.Prev)
	if on("gen-copy") {
		for _, x := range plan {
			x.At, x.ListedAt = w.step, w.step
			g.Objs = append(g.Objs, x)
		}
	} else if !empty {
		g.Base = from // mutated: the start refers to G's objects
	}
	p.Gens[t.Gen] = g
	w.event("gen-take")
	if from == rootGen && !empty {
		w.event("gen-from-root")
	}
	w.logf("box%d: %s: took %s from %s at txid %d (%d objects copied, bound %d)", b.ID, h, t.Gen, from, T, len(g.Objs), t.Bound)
	return w.keepOrRestore(b, h, e, o, l, false)
}

// keepOrRestore is the keep rule (DecideKeep, and the take started
// exactly at the marker's TXID) or the restore of the take's generation,
// then the rest of the take, now or when it pauses.
func (w *world) keepOrRestore(b *box, h string, e *entry, o wakeOpts, l *localCopy, shared bool) string {
	p := w.s3[h]
	t := e.Take
	keep, reason := w.decideKeep(b, h, e.View, l.now())
	if keep && (e.View.Lock.Release == nil || t.T != e.View.Lock.Release.TXID) {
		keep, reason = false, fmt.Sprintf("take-txid %d", t.T)
	}
	if keep {
		t.FilesBase = genSeq(e.View.Lock.Release.FilesGen)
		w.event("kept")
	} else {
		w.setAside(l)
		if o.RestoreFails {
			w.event("failed-restore")
			w.releaseUnclean(b, h, e, 0, true, o.MarkerFails)
			return "failed restore"
		}
		txid, ver := w.readGen(h, e.ReplGen, fmt.Sprintf("box%d's restore", b.ID))
		c := w.newClock()
		*l = localCopy{
			DBExists: true, DB: hafresh.FileID{Inode: w.newInode(), Size: 4096, MtimeNs: c, CtimeNs: c}, WALEmpty: true,
			TXID: txid, Ver: ver, Tree: true, Files: p.Files, TreeMeta: w.newClock(),
		}
		t.FilesBase = p.Gen
		w.event("restored")
	}
	w.logf("box%d: %s: keep=%v (%s)", b.ID, h, keep, reason)
	if shared {
		e.Switched = true
		w.startWake(b, h, e, l)
		return w.afterServe(b, h, o)
	}
	if o.TakeDelay > 0 {
		t.DoneAt = w.step + o.TakeDelay
		b.Entries[h] = e
		w.event("gen-take-paused")
		w.logf("box%d: %s: the take's fence and switch run at step %d", b.ID, h, t.DoneAt)
		return "taking"
	}
	return w.finishTake(b, h, e, o)
}

// finishTake is the take's last steps: the files fence (§7), the switch
// of head.json (§4 step 5), then serving and, in the background, the
// retirement pass (§8). A lost condition abandons the take: nothing is
// deleted, the lease goes back settled with its bound, and the wake
// retries once from the acquire.
func (w *world) finishTake(b *box, h string, e *entry, o wakeOpts) string {
	p := w.s3[h]
	t := e.Take
	if p.ETag != e.ETag {
		// Take.Switch checks the lease before its PUT: a lost lease fails
		// the take, and nothing is written.
		delete(b.Entries, h)
		w.event("gen-take-lease-lost")
		w.logf("box%d: %s: the take's lease is lost before its switch (lock %s)", b.ID, h, w.lockString(h))
		return "failed: lease lost"
	}
	if on("gen-files-fence") {
		if p.Gen != t.FilesBase {
			w.event("gen-fence-lost")
			w.logf("box%d: %s: the files fence lost its condition (manifest %d, restored from %d)", b.ID, h, p.Gen, t.FilesBase)
			return w.abandon(b, h, e)
		}
		w.fence(b, h)
	}
	if !w.switchHead(h, t) {
		w.event("gen-switch-412")
		w.logf("box%d: %s: the switch to %s got 412: head.json moved", b.ID, h, t.Gen)
		if on("gen-switch-412-abandons") {
			return w.abandon(b, h, e)
		}
	} else {
		w.event("gen-switch")
	}
	e.Switched = true
	delay := t.RetireDelay
	if delay <= 0 {
		delay = 1
	}
	b.Retire = append(b.Retire, &retirePass{Host: h, Head: p.Head.clone(), Mine: e.Gen, Left: t.leftNames(p.Head), At: w.step + delay})
	w.startWake(b, h, e, b.Local[h])
	return w.afterServe(b, h, o)
}

// afterServe is what a wake does once it serves: a failure after
// replication started, or nothing.
func (w *world) afterServe(b *box, h string, o wakeOpts) string {
	if o.FailAfterRepl {
		w.event("failed-after-replication")
		w.tenantWrite(b, h, false)
		w.sync(b, h, false)
		w.closeHA(b, h, o.MarkerFails, o.Straggler)
		return "failed after replication"
	}
	return "served"
}

// leftNames is the history entries the switch to head dropped: the
// pre-trim history less what head keeps.
func (t *genTake) leftNames(head *headObj) []string {
	if head == nil || head.Gen != t.Gen {
		return nil
	}
	kept := map[string]bool{}
	for _, e := range head.History {
		kept[e.Gen] = true
	}
	var left []string
	for _, e := range t.history(0) {
		if !kept[e.Gen] {
			left = append(left, e.Gen)
		}
	}
	return left
}

// history is the switch's pre-trim history: the generation step 1 read
// (or @root), ended now, then its own history.
func (t *genTake) history(now int) []histEntry {
	prev := rootGen
	if t.Found {
		prev = t.Prev.Gen
	}
	return append([]histEntry{{Gen: prev, EndedAt: now, Trusted: t.Found && t.Prev.Trusted}}, t.Prev.History...)
}

// fence is the files fence's write: the manifest rewritten unchanged with
// this lock's generation in it.
func (w *world) fence(b *box, h string) {
	p := w.s3[h]
	p.Gen++
	w.logf("box%d: %s: fenced the files manifest (gen %d)", b.ID, h, p.Gen)
}

// switchHead is the switch's PUT of head.json for t's generation,
// If-Match the ETag step 1 read (create-only when there was none). false
// is a 412. A landed switch is where I2g's bound is checked and R8's
// names: nothing it names is retired.
func (w *world) switchHead(h string, t *genTake) bool {
	p := w.s3[h]
	ok := p.Head == nil
	if t.Found {
		ok = p.Head != nil && p.Head.ETag == t.ETag
	}
	if !ok && on("gen-switch-if-match") {
		return false
	}
	nh := &headObj{Gen: t.Gen, ETag: w.newETag(), LockGen: t.LockGen, Start: t.T, CreatedAt: w.step, Trusted: p.Gens[t.Gen].Trusted, StartSnap: p.Gens[t.Gen].StartSnap}
	if t.From != "" {
		if !t.Empty {
			nh.Pred = t.From
		}
		for _, e := range t.history(w.step) {
			if e.EndedAt > w.step-historyTicks {
				e.Trusted = e.Trusted && nh.Trusted // an older release drops what it does not know
				nh.History = append(nh.History, e)
			}
		}
	}
	for _, n := range nh.names() {
		if g := p.Gens[n]; g != nil && g.Deleted || n == rootGen && p.RootRetired && n != nh.Gen {
			w.fail("R8", "%s: head.json for %s names %s, which retirement deleted", h, t.Gen, n)
		}
	}
	if t.T < w.cleanBound[h] {
		w.fail("I2g", "%s: %s starts at txid %d, below txid %d a clean release recorded", h, t.Gen, t.T, w.cleanBound[h])
	}
	w.cleanBound[h] = 0
	p.Head = nh
	w.logf("%s: head.json names %s (predecessor %q, start %d, history %v)", h, nh.Gen, nh.Pred, nh.Start, nh.History)
	return true
}

// abandon is a take whose fence or switch lost its condition: it deletes
// nothing, releases settled (it never replicated) with its bound, and the
// wake retries once from the acquire.
func (w *world) abandon(b *box, h string, e *entry) string {
	t := e.Take
	w.event("gen-abandoned")
	w.releaseUnclean(b, h, e, 0, true, false)
	if t.Retried || b.Agent != agentUp {
		return "abandoned"
	}
	r := w.wake(b, h, wakeOpts{Retried: true}, nil)
	w.logf("box%d: %s: the take's retry: %s", b.ID, h, r)
	return "retried: " + r
}

// tickTakes finishes the paused takes that are due on b (the take's fence
// and switch run in the wake; only the model pauses them).
func (w *world) tickTakes(b *box) {
	for _, h := range w.hosts {
		if e := b.Entries[h]; e != nil && e.Take != nil && !e.Switched && e.Take.DoneAt > 0 && w.step >= e.Take.DoneAt {
			w.logf("box%d: %s: the paused take resumes: %s", b.ID, h, w.finishTake(b, h, e, wakeOpts{}))
		}
	}
}

// inFlightSwitch is a dying holder's take whose fence landed and whose
// switch PUT is still in flight, landing at step at.
func (w *world) inFlightSwitch(b *box, h string, at int) {
	e := b.Entries[h]
	if e == nil || e.Take == nil || e.Switched {
		return
	}
	p := w.s3[h]
	if on("gen-files-fence") {
		if p.Gen != e.Take.FilesBase {
			return
		}
		w.fence(b, h)
	}
	t := *e.Take
	w.late = append(w.late, &lateWrite{Box: b, PID: b.PID, Host: h, At: at, Switch: &t})
	w.event("gen-late-switch-sent")
	w.logf("box%d: %s: pid %d dies with the switch to %s in flight; it lands at step %d", b.ID, h, b.PID, t.Gen, at)
}

func (w *world) landSwitch(lw *lateWrite) {
	if w.switchHead(lw.Host, lw.Switch) {
		w.event("gen-late-switch-landed")
	} else {
		w.event("gen-late-switch-412")
		w.logf("%s: the late switch to %s got 412", lw.Host, lw.Switch.Gen)
	}
}

// hideNewest is the condition the start rule refuses on (§4 step 4): a
// file a clean marker covers is missing from the listing, here the newest
// object of gen, for d steps.
func (w *world) hideNewest(h, gen string, d int) {
	g := w.s3[h].Gens[gen]
	if g == nil || len(g.Objs) == 0 {
		return
	}
	i := len(g.Objs) - 1
	for j, o := range g.Objs {
		if o.Max > g.Objs[i].Max {
			i = j
		}
	}
	g.Objs[i].ListedAt = w.step + d
	w.event("gen-listing-gap")
	w.logf("%s: the newest file of %s (txid %d) is missing from listings until step %d", h, gen, g.Objs[i].Max, w.step+d)
}

// ---- retirement (lease.RetireGenerations) ----

// tickRetire runs b's retirement passes that are due.
func (w *world) tickRetire(b *box) {
	var keep []*retirePass
	for _, rp := range b.Retire {
		if w.step < rp.At {
			keep = append(keep, rp)
			continue
		}
		w.retire(b, rp)
	}
	b.Retire = keep
}

// retire is one pass for the holder of lock generation rp.Mine whose
// switch wrote rp.Head: it checks its lease, lists the location, keeps
// head's generation, predecessor and history, and deletes what left
// history and abandoned generations below its own that are over
// abandonedTicks old.
func (w *world) retire(b *box, rp *retirePass) {
	h := rp.Host
	p := w.s3[h]
	if e := b.Entries[h]; on("gen-retire-checks-lease") && (e == nil || e.Gen != rp.Mine || e.ETag != p.ETag) {
		w.event("gen-retire-stopped")
		w.logf("box%d: %s: the retirement pass stops: the lease is no longer held", b.ID, h)
		return
	}
	keep := map[string]bool{rp.Head.Gen: true}
	if on("gen-retire-keeps-history") {
		for _, n := range rp.Head.names() {
			keep[n] = true
		}
	}
	left := map[string]bool{}
	for _, n := range rp.Left {
		left[n] = true
	}
	var names []string
	for n := range p.Gens {
		names = append(names, n)
	}
	sort.Strings(names)
	names = append(names, rootGen)
	for _, n := range names {
		if keep[n] || !w.hasObjects(h, n) {
			continue
		}
		if n != rootGen {
			m, ok := genLockGen(n)
			if !ok || on("gen-retire-below-mine") && m >= rp.Mine {
				continue
			}
		}
		if !left[n] && on("gen-retire-abandoned-age") && w.youngGen(h, n) {
			w.event("gen-kept-young")
			continue
		}
		w.retireGen(b, h, n, left[n])
	}
}

func (w *world) youngGen(h, name string) bool {
	for _, o := range w.baseObjs(h, name) {
		if o.At > w.step-abandonedTicks {
			return true
		}
	}
	return false
}

// retireGen deletes generation name's current objects. R8: it is named by
// no head.json and built or served by no take.
func (w *world) retireGen(b *box, h, name string, left bool) {
	p := w.s3[h]
	if p.Head != nil {
		for _, n := range p.Head.names() {
			if n == name {
				w.fail("R8", "%s: box%d's retirement deletes %s, which head.json (%s) names", h, b.ID, name, p.Head.Gen)
			}
		}
	}
	for _, x := range w.boxes {
		if e := x.Entries[h]; e != nil && e.ReplGen == name {
			w.fail("R8", "%s: box%d's retirement deletes %s, which box%d's take builds or serves", h, b.ID, name, x.ID)
		}
	}
	if name == rootGen {
		p.RootRetired = true
		w.event("gen-retired-root")
	} else {
		g := p.Gens[name]
		g.Deleted, g.Objs = true, nil
	}
	if left {
		w.event("gen-retired-left")
	} else {
		w.event("gen-retired-abandoned")
	}
	w.logf("box%d: %s: retired %s (left history %v)", b.ID, h, name, left)
}

// markerLanded is the oracle's record of a release marker that landed: a
// clean one on a generations host sets I2g's bound, its TXID.
func (w *world) markerLanded(h string, m hafresh.Marker) {
	if w.s3[h].GenMode && m.Clean && m.TXID > w.cleanBound[h] {
		w.cleanBound[h] = m.TXID
	}
}

func (w *world) headString(h string) string {
	p := w.s3[h]
	if p.Head == nil {
		return "no head.json"
	}
	return fmt.Sprintf("head %s (pred %q)", p.Head.Gen, p.Head.Pred)
}

// ---- witnesses (witness_test.go's table) ----

var g1, g2, g3, g4 = replicagen.Name(1), replicagen.Name(2), replicagen.Name(3), replicagen.Name(4)

func wGenHangPastTTL(t *testing.T, w *world) {
	w.genOn(sh)
	wHangPastTTL(t, w)
}

func wGenTakeoverNeedsProof(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	r := w.req(B, wakeOpts{})
	expect(t, "takeover-before-expiry", strings.HasPrefix(r, "refused: held"), "B's wake over the live A's generations lease: %s", r)
	w.advance(2)
}

func wGenLateWrite(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, _ := w.abc()
	w.serve(t, A) // a first wake: g-1
	w.write(A, false)
	w.syncNow(A, false)
	w.write(A, false)
	w.lateUpload(A, sh, true, w.step+3) // txid 2, landing in 3 ticks
	w.terminate(A)
	w.check()
	w.advance(1) // EC2 shows A terminated; its lease has 14 ticks left
	r := w.req(B, wakeOpts{})
	expect(t, "gen-new-prefix", r == "served" && w.events["takeover"] == 1 && w.s3[sh].Head.Gen == g2,
		"B's wake over the terminated A's unexpired lease: %s, %s", r, w.headString(sh))
	w.write(B, false)
	w.syncNow(B, false) // B's txid 2, into g-2
	w.advance(3)        // A's txid 2 lands, in g-1
	if on("gen-new-prefix") && on("gen-confined-writer") {
		top, _ := w.s3[sh].Gens[g1].newest()
		expect(t, "gen-confined-writer", top == 2, "A's late upload is not in g-1 (newest %d)", top)
	}
}

func wGenCopy(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, true)
	w.sleepNow(A, sleepOpts{})
	restored := w.events["restored"]
	r := w.req(B, wakeOpts{})
	expect(t, "gen-copy", r == "served" && w.events["restored"] == restored+1 && len(w.s3[sh].Gens[g2].Objs) == 1,
		"B's take of A's clean marker: %s", r)
}

// genTakePaused is the setup of the switch witnesses: A serves g-1,
// writes, releases clean, takes again (lock 2) with its switch paused,
// and dies with that switch in flight, landing in land ticks. The agent
// restarts with its sweep.
func genTakePaused(t *testing.T, w *world, land int) *box {
	w.genOn(sh)
	A, _, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.sleepNow(A, sleepOpts{})
	if r := w.req(A, wakeOpts{TakeDelay: 10}); r != "taking" {
		t.Errorf("setup: A's take of lock 2: %s", r)
	}
	w.inFlightSwitch(A, sh, w.step+land)
	w.crash(A)
	w.restart(A, true)
	w.check()
	return A
}

func wGenSwitchIfMatch(t *testing.T, w *world) {
	A := genTakePaused(t, w, 3)
	r := w.req(A, wakeOpts{}) // lock 3 over A's own unexpired lease, on the emptiness proof (fast)
	expect(t, "gen-switch-if-match", r == "served" && w.s3[sh].Head.Gen == g3, "A's take of lock 3: %s, %s", r, w.headString(sh))
	w.advance(4) // lock 2's switch lands, If-Match the ETag it read
	expect(t, "gen-switch-if-match", w.s3[sh].Head.Gen == g3 && w.events["gen-late-switch-412"] == 1,
		"the late switch: %s, 412s %d", w.headString(sh), w.events["gen-late-switch-412"])
}

func wGenSwitch412(t *testing.T, w *world) {
	A := genTakePaused(t, w, 2)
	r := w.req(A, wakeOpts{TakeDelay: 3}) // lock 3 copies g-1; its switch runs in 3 ticks
	if r != "taking" {
		t.Errorf("setup: A's take of lock 3: %s", r)
	}
	w.advance(4) // lock 2's switch lands first; lock 3's gets 412, abandons, and its retry (lock 4) copies g-2 and serves
	e := A.Entries[sh]
	expect(t, "gen-switch-412-abandons", e != nil && e.ReplGen == g4 && w.s3[sh].Head.Gen == g4 && w.s3[sh].Head.Pred == g2 && w.events["gen-abandoned"] == 1,
		"after the 412: %s, %s", w.headString(sh), w.lockString(sh))
}

func wGenFilesFence(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, true)
	w.syncNow(A, false)
	w.startSnapshot(A, sh, 10)
	w.lateUpload(A, sh, false, w.step+3) // the snapshot's commit is in flight, landing in 3 ticks
	w.terminate(A)
	w.check()
	w.advance(1)
	r := w.req(B, wakeOpts{})
	expect(t, "gen-files-fence", r == "served", "B's wake over the terminated A's lease: %s", r)
	w.advance(3) // A's commit lands after B's fence
	expect(t, "gen-files-fence", w.s3[sh].Files == B.Local[sh].Files, "the manifest holds %+v, B serves %+v", w.s3[sh].Files, B.Local[sh].Files)
}

func wGenMinTXID(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, C := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.write(A, false)
	w.syncNow(A, false)
	w.sleepNow(A, sleepOpts{}) // clean, txid 2
	w.hideNewest(sh, g1, 6)
	r := w.req(B, wakeOpts{})
	expect(t, "gen-min-txid", r == "refused: generation clean_marker_above_l0", "B over A's clean marker: %s", r)
	v := w.view(sh)
	expect(t, "gen-min-txid", v.Lock.Release != nil && v.Lock.Release.Settled && v.Lock.Release.MinTXID == 2, "B's release left %s", w.lockString(sh))
	r = w.req(C, wakeOpts{})
	expect(t, "gen-min-txid", r == "refused: generation clean_marker_above_l0", "C over B's settled marker: %s", r)
	w.advance(6)
	r = w.req(C, wakeOpts{})
	expect(t, "gen-min-txid", r == "served" && C.Local[sh].TXID == 2, "C once the file is listed: %s", r)
}

func wGenRetireHistory(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.sleepNow(A, sleepOpts{})
	w.advance(abandonedTicks + 1) // g-1's objects are over a day old
	w.serve(t, B)                 // head.json: g-2, predecessor g-1, history [g-1]
	w.advance(2)                  // B's retirement pass
	g := w.s3[sh].Gens[g1]
	expect(t, "gen-retire-keeps-history", !g.Deleted && w.s3[sh].Head.Pred == g1, "after B's pass: g-1 deleted %v, %s", g.Deleted, w.headString(sh))
}

func wGenRetireStale(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.sleepNow(A, sleepOpts{})
	if r := w.req(A, wakeOpts{RetireDelay: 3}); r != "served" { // lock 2, g-2; its pass runs in 3 ticks
		t.Errorf("setup: A's take of lock 2: %s", r)
	}
	w.write(A, false)
	w.syncNow(A, false)
	w.sleepNow(A, sleepOpts{}) // A lets go before its pass runs
	if r := w.req(B, wakeOpts{TakeDelay: 5}); r != "taking" {
		t.Errorf("setup: B's take of lock 3: %s", r)
	}
	w.advance(3) // A's pass runs
	w.advance(3) // B switches and serves
	e := B.Entries[sh]
	expect(t, "gen-retire-checks-lease", e != nil && e.Switched && !w.s3[sh].Gens[g3].Deleted, "B after A's pass: %s, %s", w.headString(sh), w.lockString(sh))
}

// wGenHeldBound (Task 11b) was TestKnownGapBoundLostOnCrashMidTake: the
// bound a clean release sets now travels in the held lock too
// (carlos_min_txid), so a take that dies after its acquire and before its
// switch or release does not drop it. A releases clean at txid 2 and the
// file holding txid 2 is missing from the listing; B's take over A's
// marker crashes before its restore, leaving B's held lock; B, restarted,
// takes its own unexpired lock on the emptiness proof (fast). That take
// reads the bound from the held lock and is refused; once the file is
// listed again, B serves txid 2. Without the field, B starts at txid 1.
func wGenHeldBound(t *testing.T, w *world) {
	w.genOn(sh)
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.write(A, false)
	w.syncNow(A, false)
	w.sleepNow(A, sleepOpts{}) // clean, txid 2
	w.hideNewest(sh, g1, 10)
	if r := w.req(B, wakeOpts{CrashBeforeRestore: true}); r != "crashed before restore" {
		t.Errorf("setup: B's take over A's clean marker: %s", r)
	}
	v := w.view(sh)
	expect(t, "gen-held-bound", v.Lock.Release == nil && v.Lock.MinTXID == 2, "B's held lock: %s", w.lockString(sh))
	w.restart(B, true)
	w.check()
	r := w.req(B, wakeOpts{})
	expect(t, "gen-held-bound", r == "refused: generation clean_marker_above_l0", "B over its own held lock: %s", r)
	w.advance(10)
	r = w.req(B, wakeOpts{})
	expect(t, "gen-held-bound", r == "served" && B.Local[sh].TXID == 2, "B once the file is listed: %s", r)
}
