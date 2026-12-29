package regionha

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

// The model of region HA P1a for born-HA hosts (spec
// docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md §5,
// §9.4, §9.6, §21.1; plan Task 14). Two to five boxes share one S3. Every
// decision a box makes about a lock or a local copy is the real one
// (hafresh.DecideAcquire, DecideKeep, read through DecodeLock, written
// through OwnerFor and MarkerBody); the model supplies the I/O around them
// and the release ordering of Tasks 6, 7 and 10 (lease.AcquireHA's
// classify-and-take loop, releaseWithMarker and its obligations, and
// activator.releaseHAClean).
//
// One step is one tick, a minute: lease.LeaseTTL is 15 minutes, so a lease
// expires 15 ticks after its last renewal. Everything is decided from one
// seeded source; nothing reads the clock, starts a goroutine or lets a
// map's iteration order choose.

const (
	chaosSteps  = 400 // faults and every action are eligible
	calmSteps   = 200 // no new faults: the same walk lets the world settle
	settleTicks = 20  // final: ticks with every fault cleared, before the liveness oracle
	ttlTicks    = 15  // lease.LeaseTTL, in ticks
	renewWithin = 5   // the renewer renews once fewer than this many ticks remain
)

const tick = time.Minute

var epoch = time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)

// files is a files tree's content: a version, and whether a publish of it
// skipped an entry (an incomplete Final commits what it could read).
type files struct {
	Ver     int
	Partial bool
}

// ltx is one LTX upload to a host's replica chain.
type ltx struct {
	TXID     uint64
	Ver      int
	Box, PID int
}

// prefix is one host's hibernate prefix in S3: lock.json (its body and
// ETag; no ETag is no lock), the replica chain with its head, and the files
// manifest (generation 0 is none). Planted marks objects the leftover
// action wrote, not any box under a lease.
type prefix struct {
	Lock    []byte
	ETag    string
	Chain   []ltx
	MaxTXID uint64
	HeadVer int
	Gen     int
	Files   files
	Planted bool

	// Storage generations (generations_test.go): GenMode is the switch,
	// on (fast) for every box; Head is head.json (nil: absent, the root
	// layout); Gens the g-* generations. The root layout's own LTX files
	// are Chain above, the generation @root, until RootRetired.
	GenMode     bool
	Head        *headObj
	Gens        map[string]*generation
	RootRetired bool
}

// empty is lease.PrefixEmpty: nothing at all stored under the prefix but
// lock.json (one LIST, max-keys 1): no root LTX file, manifest, head.json
// or generation object.
func (p *prefix) empty() bool {
	if len(p.Chain) != 0 || p.Gen != 0 || p.Planted || p.Head != nil {
		return false
	}
	for _, g := range p.Gens {
		if len(g.Objs) > 0 {
			return false
		}
	}
	return true
}

// localCopy is one box's local state of a host: the database file's
// identity, its WAL, its position and content, the files tree, and the
// release record <db>.release.json.
type localCopy struct {
	DBExists bool
	DB       hafresh.FileID
	WALEmpty bool
	TXID     uint64
	Ver      int
	Tree     bool
	Files    files
	TreeMeta int64
	Record   *hafresh.LocalRecord
}

// digest is the files tree digest: metadata only, so any change to the
// tree changes it. "" when there is no tree.
func (l *localCopy) digest() string {
	if !l.Tree {
		return ""
	}
	return fmt.Sprintf("tree-%d", l.TreeMeta)
}

// now is readLocalNow over the copy.
func (l *localCopy) now() hafresh.LocalNow {
	n := hafresh.LocalNow{DBExists: l.DBExists, DB: l.DB, WALEmpty: l.WALEmpty, TreeDigest: l.digest()}
	if l.Record != nil {
		n.HaveRecord, n.Record = true, *l.Record
	}
	return n
}

// unit is one systemd unit of a host on a box, under the host's slice. A
// main unit is the wake's; a straggler is a unit of the host the stop did
// not cover, which exits on its own at ExitAt; an orphan is a unit whose
// agent died. An orphan that is not Running is between restarts: its slice
// reads empty, and systemd starts it again at BackAt.
type unit struct {
	Running   bool
	Straggler bool
	ExitAt    int
	Orphan    bool
	BackAt    int
}

type snapshot struct {
	Files  files
	DoneAt int
}

// publisher is an awake HA host's files publisher (activator.hostFiles):
// the manifest generation it last committed, what it committed, and the
// snapshot it has in flight. Its commits are conditional on Gen; a commit
// that finds another generation breaks it (superseded), and its Final then
// fails.
type publisher struct {
	Box, PID int
	Host     string
	Gen      int
	Last     files
	Inflight *snapshot
	Broken   bool
	GenHost  bool // a generations holder's: I1g's manifest half applies
}

// entry is an awake host in an agent's memory: the lease it holds (ETag,
// generation, expiry), the view its acquire classified, the replicator's
// uploaded position and the files publisher. Releasing is set once the
// sleep has stopped the main unit, while the release waits for the host's
// slice to read empty.
//
// A generations lock's entry also carries GenName (the lock's
// carlos_generation, g-N), its take (Take), whether the take has switched
// head.json (Switched: only then does it serve and replicate), and the
// generation it replicates into (ReplGen: g-N, or G under the
// gen-new-prefix mutation).
type entry struct {
	Host      string
	HA        bool
	ETag      string
	Gen       int64
	Expires   time.Time
	View      hafresh.View
	Uploaded  uint64
	Pub       *publisher
	Releasing *sleepOpts
	GenName   string
	ReplGen   string
	Take      *genTake
	Switched  bool
	MinTXID   uint64 // the held lock's carlos_min_txid: the take's bound, until it switches
}

// taking reports whether e is a generations take that has not switched:
// it holds the lease and neither serves nor replicates.
func (e *entry) taking() bool { return e.Take != nil && !e.Switched }

// obligation is an owed marker write: Body to the host's lock.json,
// If-Match ETag.
type obligation struct {
	Host, ETag string
	Body       []byte
}

// pending is an acquire between its GET and its PUT: the view it read and
// classified.
type pending struct {
	View hafresh.View
	At   int
}

type agentState int

const (
	agentUp agentState = iota
	agentHung
	agentDown
)

func (a agentState) String() string {
	switch a {
	case agentHung:
		return "hung"
	case agentDown:
		return "down"
	}
	return "up"
}

// box is one box of the region. Self is its lease identity (reference and
// instance id, both known); PID is its agent process's. Swept is this
// agent's startup sweep, AcquiredHere the hosts this agent process took.
// StaleNeg is a stale negative entry in its lifetime index: it believes the
// host legacy. Owed is the obligation store in memory, Disk what of it is
// on disk.
type box struct {
	Group        *groupMember
	Placement    *placementState
	ID           int
	Self         hafresh.Self
	PID          int
	Agent        agentState
	HungTill     int
	Swept        bool
	AcquiredHere map[string]bool
	StaleNeg     map[string]bool
	Local        map[string]*localCopy
	Entries      map[string]*entry
	Units        map[string][]*unit
	Owed         map[string]*obligation
	Disk         map[string]*obligation
	Pending      map[string]*pending
	Strays       []*publisher
	Retire       []*retirePass
	Old          bool // a release from before HeadCreator.Writer (gensnapshots_test.go)
}

type world struct {
	requestOffset time.Duration
	peerFaults    map[string]string
	seed          int64
	rng           *rand.Rand
	boxes         []*box
	hosts         []string
	s3            map[string]*prefix
	step          int
	trace         []string
	violations    []string
	stats         map[string]int // actions selected, by name
	done          map[string]int // actions whose transition completed, by name
	events        map[string]int // protocol outcomes, by name

	// owed is the oracle's record of every marker whose PUT failed, by
	// host and the ETag it was conditioned on: if the lock still carries
	// that ETag at the end, the marker was never written (I5).
	owed map[string]map[string]bool

	// terminated is world truth: the instances terminated, by instance id,
	// at the step of their termination. visibleAt is the step from which
	// EC2's DescribeInstances shows each one terminated. The oracles and the
	// finalization read these; a box learns of a termination only through
	// the confirmer (ownerTerminated), which the rules change.
	terminated map[string]int
	visibleAt  map[string]int

	// genFlip is the step each host's generations switch turns on, for the
	// hosts migrated mid-walk; cleanBound is I2g's oracle, the TXID of the
	// last clean release a take of a generations host must reach (cleared
	// by a switch).
	genFlip    map[string]int
	cleanBound map[string]uint64

	// late are the uploads dead agent processes had in flight, each landing
	// at its step (lateUpload).
	late []*lateWrite

	// faultsOff is set by the finalization: no fault from then on.
	faultsOff bool

	// terminations: the terminate action is enabled. The sweep splits by
	// seed: odd seeds terminate, even seeds keep P1a's walk, every box
	// alive throughout.
	terminations bool

	clock, nextETag, nextPID, nextInode, nextVer int64

	// scripted is a witness's world: the timers run (expiry, hang ends,
	// stragglers exiting, snapshots finishing, renewals, held releases),
	// but nothing random does. A witness calls every sync, snapshot start,
	// obligation retry and orphan restart itself.
	scripted bool
	verbose  bool

	// ReuseHostnames lets a hostname be re-created after a legacy lifetime,
	// so a box's stale negative index entry can be consulted while the new
	// born-HA host has no lock.json yet. Off in the sweep: it runs under the
	// nearest-region never-reuse rule (#199), the precondition P1a relies on
	// for that case. TestKnownGapReusedHostnameLegacyWake turns it on to
	// show what production does without it.
	ReuseHostnames bool
}

// action is one thing the random walk can do. run reports whether the
// transition completed: false when it found nothing to act on. A refusal
// by the protocol is a completed transition.
type action struct {
	name   string
	weight int
	run    func(*world) bool
}

var actions []action

func newWorld(seed int64, verbose bool) *world {
	rng := rand.New(rand.NewSource(seed))
	n := 2 + rng.Intn(4)
	w := newWorldN(seed, rng, n, []string{"blog", "docs", "shop"})
	w.verbose = verbose
	w.terminations = seed%2 == 1
	// A stale negative index entry: the box indexed an older, legacy
	// incarnation of the host (r3.1).
	for _, b := range w.boxes {
		for _, h := range w.hosts {
			if w.rng.Intn(5) == 0 {
				b.StaleNeg[h] = true
			}
		}
	}
	// Storage generations: a third of the hosts stay off, a third are born
	// generations, a third turn on mid-walk (the migration from @root).
	var gens []string
	for _, h := range w.hosts {
		switch w.rng.Intn(3) {
		case 1:
			w.genOn(h)
			gens = append(gens, h)
		case 2:
			w.genFlip[h] = 50 + w.rng.Intn(chaosSteps-50)
			gens = append(gens, fmt.Sprintf("%s@%d", h, w.genFlip[h]))
		}
	}
	for _, b := range w.boxes {
		b.Old = w.rng.Intn(2) == 0
	}
	w.logf("world seed %d: %d boxes, hosts %v, stale negative entries %s, terminations %v, generations %v", seed, n, w.hosts, w.staleString(), w.terminations, gens)
	return w
}

func newWorldN(seed int64, rng *rand.Rand, n int, hosts []string) *world {
	w := &world{
		seed:       seed,
		peerFaults: map[string]string{},
		rng:        rng,
		hosts:      hosts,
		s3:         map[string]*prefix{},
		stats:      map[string]int{},
		done:       map[string]int{},
		events:     map[string]int{},
		owed:       map[string]map[string]bool{},
		nextPID:    100,

		terminated: map[string]int{},
		visibleAt:  map[string]int{},
		genFlip:    map[string]int{},
		cleanBound: map[string]uint64{},
	}
	for _, h := range hosts {
		w.s3[h] = &prefix{}
		w.owed[h] = map[string]bool{}
	}
	for i := 0; i < n; i++ {
		w.boxes = append(w.boxes, &box{
			ID:           i,
			Placement:    newPlacementState(hosts),
			Self:         hafresh.Self{Ref: fmt.Sprintf("box%d", i), IID: fmt.Sprintf("i-%04d", i)},
			PID:          w.newPID(),
			Swept:        true,
			AcquiredHere: map[string]bool{},
			StaleNeg:     map[string]bool{},
			Local:        map[string]*localCopy{},
			Entries:      map[string]*entry{},
			Units:        map[string][]*unit{},
			Owed:         map[string]*obligation{},
			Disk:         map[string]*obligation{},
			Pending:      map[string]*pending{},
		})
	}
	return w
}

func (w *world) staleString() string {
	var out []string
	for _, b := range w.boxes {
		for _, h := range w.hosts {
			if b.StaleNeg[h] {
				out = append(out, fmt.Sprintf("box%d:%s", b.ID, h))
			}
		}
	}
	return fmt.Sprint(out)
}

func (w *world) now() time.Time { return epoch.Add(time.Duration(w.step) * tick).Add(w.requestOffset) }

func (w *world) newPID() int              { w.nextPID++; return int(w.nextPID) }
func (w *world) newETag() string          { w.nextETag++; return fmt.Sprintf("\"e%d\"", w.nextETag) }
func (w *world) newInode() uint64         { w.nextInode++; return uint64(1000 + w.nextInode) }
func (w *world) newVer() int              { w.nextVer++; return int(w.nextVer) }
func (w *world) newClock() int64          { w.clock++; return int64(1_000_000_000) * (w.clock + 1) }
func (w *world) lifetime(h string) string { return "inc-" + h + "-1" }
func (w *world) gen(n int) string         { return fmt.Sprintf("%d:h%d", n, n) }

// calm is true once the chaos steps are over: no new fault is injected.
func (w *world) calm() bool { return w.step > chaosSteps }

// pct is a seeded coin: true with probability p percent. A witness's world
// never calls it.
func (w *world) pct(p int) bool {
	if w.scripted {
		panic("a scripted world drew from the rng")
	}
	return w.rng.Intn(100) < p
}

// fault is pct, and false once the world is calm or the faults are off.
func (w *world) fault(p int) bool { return !w.calm() && !w.faultsOff && w.pct(p) }

func (w *world) logf(format string, args ...any) {
	w.trace = append(w.trace, fmt.Sprintf("[%d] ", w.step)+fmt.Sprintf(format, args...))
}

func (w *world) event(name string) { w.events[name]++ }

// ---- S3 ----

// view is a GET of the host's lock.json, read through hafresh.DecodeLock.
// Only an absent object is Absent.
func (w *world) view(h string) hafresh.View {
	p := w.s3[h]
	if p.ETag == "" {
		return hafresh.View{Absent: true}
	}
	v, err := hafresh.DecodeLock(p.Lock, p.ETag)
	if err != nil {
		w.fail("MODEL", "%s: lock.json does not decode: %v", h, err)
		return hafresh.View{}
	}
	return v
}

// putLock is a conditional PUT of lock.json: If-None-Match: * when cond is
// Absent, else If-Match cond's ETag. false is a lost condition (412).
func (w *world) putLock(h string, body []byte, cond hafresh.View) bool {
	p := w.s3[h]
	if cond.Absent {
		if p.ETag != "" {
			return false
		}
	} else if p.ETag != cond.ETag {
		return false
	}
	p.Lock, p.ETag = body, w.newETag()
	return true
}

// deleteLock is litestream's ReleaseLease: a DELETE, If-Match etag.
func (w *world) deleteLock(h, etag string) bool {
	p := w.s3[h]
	if p.ETag != etag {
		return false
	}
	p.Lock, p.ETag = nil, ""
	return true
}

// leaseBody is the lock.json a take or a renewal writes (litestream.Lease's
// JSON: generation, expires_at, owner).
func (w *world) leaseBody(gen int64, owner string, expires time.Time) []byte {
	return w.leaseBodyG(gen, owner, expires, "", 0)
}

// leaseBodyG is leaseBody for a storage-generations lock: carlos_generation
// genName ("" writes none) and carlos_min_txid minTXID, the take's bound
// (0 writes none).
func (w *world) leaseBodyG(gen int64, owner string, expires time.Time, genName string, minTXID uint64) []byte {
	b, err := json.Marshal(hafresh.Lock{Generation: gen, ExpiresAt: expires, Owner: owner, GenName: genName, MinTXID: minTXID})
	if err != nil {
		panic(err)
	}
	return b
}

func (w *world) lockString(h string) string {
	v := w.view(h)
	switch {
	case v.Absent:
		return "absent"
	case v.Lock.Release != nil:
		return fmt.Sprintf("marker{box %s clean %v txid %d gen %d g %v min %d}", v.Lock.Release.Box, v.Lock.Release.Clean, v.Lock.Release.TXID, v.Lock.Generation, v.Lock.Release.Gen, v.Lock.Release.MinTXID)
	}
	return fmt.Sprintf("lease{%s gen %d %s min %d expires %s %s}", v.Lock.Owner, v.Lock.Generation, v.Lock.GenName, v.Lock.MinTXID, v.Lock.ExpiresAt.Sub(epoch), v.ETag)
}

// ---- EC2 ----

// ownerTerminated is the confirmer (termfence.Confirmer.Terminated, P1b-1
// Task 2) as a box's acquire sees it: true only once DescribeInstances
// shows the instance terminated, 1 to 12 steps after the termination.
// While faults are on, a seeded 10 % of its calls fail. Only the rules
// change it; the oracles read w.terminated and w.visibleAt instead.
func (w *world) ownerTerminated(iid string) (bool, error) {
	if !w.scripted && w.fault(10) {
		w.event("confirm-error")
		return false, errors.New("DescribeInstances failed")
	}
	if !on("takeover-unconfirmed") {
		return true, nil // whatever the instance's state
	}
	if !on("no-takeover") {
		return false, nil
	}
	_, dead := w.terminated[iid]
	return dead && w.step >= w.visibleAt[iid], nil
}

// isTerminated is world truth: b's instance is terminated.
func (w *world) isTerminated(b *box) bool {
	_, dead := w.terminated[b.Self.IID]
	return dead
}

// terminatedOwner is world truth about a lock: a lease (no marker) whose
// owner's instance is terminated.
func (w *world) terminatedOwner(v hafresh.View) (hafresh.Owner, bool) {
	if v.Absent || v.Lock.Release != nil {
		return hafresh.Owner{}, false
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	if !ok {
		return hafresh.Owner{}, false
	}
	_, dead := w.terminated[o.IID]
	return o, dead
}

// survivors are the live boxes of a host's pool. Every box of the model
// serves every host, so the pool is every box not terminated.
func (w *world) survivors() []*box {
	var out []*box
	for _, b := range w.boxes {
		if !w.isTerminated(b) {
			out = append(out, b)
		}
	}
	return out
}

// holds reports whether some box holds h: it is awake there, or its
// release is held there.
func (w *world) holds(h string) bool {
	for _, b := range w.boxes {
		if b.Entries[h] != nil {
			return true
		}
	}
	return false
}

func stepOf(t time.Time) int { return int(t.Sub(epoch) / tick) }

// ---- timers and background work ----

// tick advances the background of one step: uploads dead processes sent
// land; an agent's hang ends; stragglers exit; orphans restart by systemd;
// and every running agent's held releases retry, its publishers and
// replicators run, its leases renew and its owed markers retry. A scripted world runs only the timers
// and what follows from them.
func (w *world) tick() {
	w.landLate()
	for _, b := range w.boxes {
		if b.Agent == agentHung && w.step >= b.HungTill {
			b.Agent = agentUp
			w.event("hang-resumed")
			w.logf("box%d: the agent resumes", b.ID)
		}
		for _, h := range w.hosts {
			us := b.Units[h][:0]
			for _, u := range b.Units[h] {
				if u.Straggler && w.step >= u.ExitAt {
					w.logf("box%d: %s: a straggler unit exits", b.ID, h)
					continue
				}
				if u.Orphan {
					if !u.Running && w.step >= u.BackAt {
						u.Running = true
						w.logf("box%d: %s: systemd restarts the orphan unit", b.ID, h)
					} else if u.Running && !w.scripted && w.pct(20) {
						u.Running, u.BackAt = false, w.step+1+w.rng.Intn(2)
						w.logf("box%d: %s: the orphan unit exits; systemd will restart it", b.ID, h)
					}
				}
				us = append(us, u)
			}
			b.Units[h] = us
		}
	}
	for _, b := range w.boxes {
		if b.Agent != agentUp {
			continue
		}
		w.tickTakes(b)
		w.tickRetire(b)
		for _, h := range w.hosts {
			if e := b.Entries[h]; e != nil && e.Releasing != nil {
				w.tryRelease(b, h)
			}
			e := b.Entries[h]
			if e == nil {
				continue
			}
			if e.taking() {
				w.renew(b, h)
				continue
			}
			if e.Pub != nil {
				w.publishTick(b, h, e)
			}
			if !w.scripted && w.pct(50) {
				w.sync(b, h, w.pct(50))
			}
			w.renew(b, h)
		}
		w.strayTick(b)
		if !w.scripted {
			for _, h := range w.hosts {
				if ob := b.Owed[h]; ob != nil && w.pct(30) {
					w.retryObligation(b, ob, w.fault(40))
				}
			}
		}
	}
}

// doStep advances one tick, runs one chosen action and checks the state
// invariants.
func (w *world) doStep() {
	w.step++
	w.upgrade()
	for _, h := range w.hosts {
		if at, ok := w.genFlip[h]; ok && at == w.step {
			w.genOn(h)
		}
	}
	w.tick()
	a := w.pick()
	if a != nil {
		w.stats[a.name]++
		w.logf("action %s", a.name)
		if a.run(w) {
			w.done[a.name]++
		}
	}
	w.check()
}

// advance is doStep with no action: a witness's passage of time.
func (w *world) advance(n int) {
	for i := 0; i < n; i++ {
		w.step++
		w.tick()
		w.check()
	}
}

// pick chooses one registered action by weight, over the registry sorted
// by name so the order files' init functions ran in never matters.
func (w *world) pick() *action {
	sorted := make([]action, 0, len(actions))
	total := 0
	for _, a := range actions {
		if a.weight > 0 {
			sorted = append(sorted, a)
			total += a.weight
		}
	}
	if total == 0 {
		return nil
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	n := w.rng.Intn(total)
	for i := range sorted {
		if n < sorted[i].weight {
			return &sorted[i]
		}
		n -= sorted[i].weight
	}
	return nil
}

// final clears every fault and lets the world settle: hung agents resume,
// dead agents restart (their startup sweep succeeds) unless their instance
// is terminated, stragglers exit, held releases finish and owed markers
// are retried. Then the takeovers after a termination (finalTakeovers)
// and the liveness oracle (I5).
func (w *world) final() {
	w.faultsOff = true
	w.peerFaults = map[string]string{}
	for _, b := range w.boxes {
		if w.isTerminated(b) {
			continue
		}
		switch b.Agent {
		case agentHung:
			b.Agent = agentUp
			w.logf("final: box%d resumes", b.ID)
		case agentDown:
			w.restart(b, true)
		}
	}
	w.advance(settleTicks)
	for _, b := range w.boxes {
		for _, h := range w.hosts {
			if ob := b.Owed[h]; ob != nil {
				w.retryObligation(b, ob, false)
			}
		}
	}
	w.finalPlacedRequests()
	w.finalTakeovers()
	w.checkLiveness()
	w.logf("final: %d steps, %d violations", w.step, len(w.violations))
}

// finalTakeovers is the finalization after a termination (r1.4, r2.2). For
// every host no box holds whose lock is a lease of a box terminated in
// truth, while a live box of its pool exists: the world advances past
// EC2's visibility of the termination and past the lease's expiry, then
// each live box in turn gets one confirmation attempt and one fault-free
// wake, until one holds the host. The schedule reads world truth, never
// the confirmer, so a mutated confirmer cannot skip it; checkLiveness then
// fails I5 if no box holds the host. With no live box, I5 does not apply.
func (w *world) finalTakeovers() {
	var hs []string
	until := w.step
	for _, h := range w.hosts {
		v := w.view(h)
		o, dead := w.terminatedOwner(v)
		if !dead || w.holds(h) || len(w.survivors()) == 0 {
			continue
		}
		hs = append(hs, h)
		until = max(until, w.visibleAt[o.IID], stepOf(v.Lock.ExpiresAt)+1)
	}
	if len(hs) == 0 {
		return
	}
	w.logf("final: %v behind a terminated box's lease; advancing to step %d", hs, until)
	w.advance(until - w.step)
	for _, h := range hs {
		o, dead := w.terminatedOwner(w.view(h))
		if !dead {
			continue
		}
		for _, b := range w.survivors() {
			if w.holds(h) {
				break
			}
			gone, err := w.ownerTerminated(o.IID)
			w.logf("final: box%d asks EC2 about %s: terminated %v, error %v", b.ID, o.IID, gone, err)
			w.logf("final: box%d: %s: wake: %s", b.ID, h, w.wake(b, h, wakeOpts{}, nil))
			w.check()
		}
	}
}

func runSeed(seed int64, verbose bool) *world {
	w := newWorld(seed, verbose)
	for i := 0; i < chaosSteps+calmSteps; i++ {
		w.doStep()
	}
	w.final()
	scenarios := []string{"held", "released", "scanner-death", "duplicate-import", "lost-event", "unsynced", "future", "sequential", "coverage", "pool", "missing-edges", "interim", "delete-denied", "inventory", "fixed", "early"}
	runDutyScenario(w, scenarios[int(seed)%len(scenarios)], seed)
	switch seed % 3 {
	case 0:
		dutySidecarRecoveryWitness(w, seed)
	case 1:
		dutySidecarPoolWitness(w, seed)
	case 2:
		dutyLegacySidecarWitness(w, seed)
	}
	runGroupScenario(w, seed)
	runHandoverScenario(w, seed)
	return w
}

type placementObservation struct {
	view         hafresh.View
	until        time.Time
	generation   uint64
	suspectUntil time.Time
	holder       string
}
type placementPeer struct {
	epoch uint64
	until time.Time
}
type placementState struct {
	Fold                                            map[string]placementPublication
	ProbeError                                      bool
	Enabled, Published, Key, Denied                 bool
	Generation                                      time.Time
	Hosts, Routes                                   map[string]bool
	Free                                            int64
	Apps                                            map[string]int
	Observations                                    map[string]placementObservation
	Peers                                           map[string]placementPeer
	Sequence                                        uint64
	FrontReads, AcquireReads, Begins, Hops, MaxHops int
	Attempts                                        map[string]int
	BeforeForward                                   func()
}

func newPlacementState(hosts []string) *placementState {
	p := &placementState{Enabled: true, Published: true, Key: true, Free: 500, Hosts: map[string]bool{}, Routes: map[string]bool{}, Apps: map[string]int{}, Observations: map[string]placementObservation{}, Peers: map[string]placementPeer{}, Attempts: map[string]int{}}
	for _, h := range hosts {
		p.Hosts[h] = true
		p.Routes[h] = true
	}
	return p
}
func placedRoute(h string) registry.Route {
	return registry.Route{Host: h, Account: "bab", App: "shop", HA: true, Provisioned: true, Hibernate: true, Kind: "instance"}
}
func (w *world) addPlacedHost(h string) {
	w.hosts = append(w.hosts, h)
	w.s3[h] = &prefix{}
	w.owed[h] = map[string]bool{}
	for _, b := range w.boxes {
		b.Placement.Hosts[h] = true
		b.Placement.Routes[h] = true
	}
}

type placementPublication struct {
	Published, Denied bool
	Generation        time.Time
	Hosts             map[string]bool
	Free              int64
	Apps              map[string]int
}

func (w *world) foldPlacement(b *box) {
	b.Placement.Fold = map[string]placementPublication{}
	for _, peer := range w.boxes {
		p := peer.Placement
		hosts, apps := map[string]bool{}, map[string]int{}
		for h, v := range p.Hosts {
			hosts[h] = v
		}
		for app, n := range p.Apps {
			apps[app] = n
		}
		at := p.Generation
		if at.IsZero() {
			at = w.now()
		}
		b.Placement.Fold[peer.Self.Ref] = placementPublication{Published: p.Published, Denied: p.Denied, Generation: at, Hosts: hosts, Free: p.Free, Apps: apps}
	}
}
func (w *world) coldSnapshot(b *box, h string) boxchoice.WakeSnapshot {
	p := b.Placement
	s := boxchoice.WakeSnapshot{Enabled: p.Enabled, Self: b.Self.Ref, Region: "ie", Running: map[string]boxchoice.Load{}}
	fold := p.Fold
	if fold == nil {
		w.foldPlacement(b)
		fold = p.Fold
		p.Fold = nil
	}
	own := fold[b.Self.Ref]
	s.LocalDenied = own.Denied
	s.Usable = own.Published && boxchoice.HeadroomFresh(own.Generation.Format(time.RFC3339), w.now())
	if !s.Usable {
		return s
	}
	for _, peer := range w.boxes {
		q := fold[peer.Self.Ref]
		gen := q.Generation.Format(time.RFC3339)
		if !q.Published || q.Denied || !boxchoice.HeadroomFresh(gen, w.now()) {
			continue
		}
		if peer != b && (!p.Key || !q.Hosts[h]) {
			continue
		}
		if peer == b && !p.Routes[h] {
			continue
		}
		s.Serving = append(s.Serving, boxchoice.Candidate{BoxID: peer.Self.Ref, Generation: gen, MemFreeMiB: q.Free, MemTotalMiB: 1000, DiskFreeMiB: 500, DiskTotalMiB: 1000})
		apps := map[string]int{}
		for app, n := range q.Apps {
			if n > 0 {
				apps[app] = n
			}
		}
		s.Running[peer.Self.Ref] = boxchoice.Load{Apps: apps}
	}
	return s
}

func (w *world) finalPlacedRequests() {
	for _, h := range w.hosts {
		if w.holds(h) || len(w.survivors()) == 0 {
			continue
		}
		v := w.view(h)
		eligible := v.Absent && w.s3[h].empty() || v.Lock.Release != nil
		if !v.Absent && v.Lock.Release == nil && w.now().After(v.Lock.ExpiresAt) {
			if o, valid := hafresh.ParseOwner(v.Lock.Owner); valid && o.HA {
				owner := w.boxRef(o.Ref)
				if owner != nil {
					eligible = w.isTerminated(owner) || w.sameBoxEmpty(owner, h)
				}
			}
		}
		if !eligible {
			continue
		}
		for attempt := 0; attempt < 3 && !w.holds(h); attempt++ {
			for _, b := range w.survivors() {
				w.requestPlaced(b, h, false)
				if w.holds(h) {
					break
				}
			}
			if !w.holds(h) && attempt == 1 {
				w.requestOffset += 11 * time.Second
			}
		}
		if !w.holds(h) {
			w.fail("I5", "%s stranded through placement requests before finalTakeovers", h)
		}
	}
}
