// Package haconvert is a model of converting an ordinary instance to HA at
// its ordinary sleep (docs/superpowers/specs/2026-12-29-ha-conversion-at-
// sleep-design.md, #2161). It proves the design, before any code: every
// actor is written as the design says it, and a seeded scheduler interleaves
// them one store request at a time.
//
// What the store may do is the point of it. Equal bodies have equal ETags, as
// in S3. A write that got no answer may have landed, may land at any later
// time, or never. A write the client may resend can also leave a copy of
// itself on its way; one sent with retries off is applied at most once.
package haconvert

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
)

const (
	ttl    = 15 // a lease's term, in ticks (minutes)
	budget = 5  // what a conversion has from its mark
	margin = 1  // a holder stops this long before its lease ends
	oldAge = 40 // a copy this old may be collected
)

// lockT is lock.json. Kind is "ord" (an ordinary lease), "held" (an HA lease),
// "marker" (an HA release) or "moved" (the instance left this place).
type lockT struct {
	Kind          string
	Gen           int
	Box           int
	Pid, Boot     int
	Exp           int
	At            int    // a held lock's expiry is in nanoseconds: no two are equal
	Convert       string // the mark of step 3
	Base, BaseSum string // carlos_base
	Clean         bool
}

func (l lockT) ha() bool { return l.Kind == "held" || l.Kind == "marker" }

// recordT is the instance's record. State is "", "asked" or "switching".
type recordT struct {
	Place   int
	HA      bool
	State   string
	Attempt string
	Blocker bool
}

// manifestT is the files manifest: the tree, the secrets and the schedules.
type manifestT struct {
	Attempt string
	LockGen int
	Files   int
	Env     int
	Secret  bool
	Sched   int
}

func (m manifestT) sum() string { m.LockGen = 0; return fmt.Sprintf("%#v", m) }

// headT is head.json. Snap says the generation began as a copied snapshot.
type headT struct {
	Gen  int
	Snap bool
}

// dataT is a folder of database files. State is a node of world.parent, so
// that two contents compare as histories and not as transaction numbers.
// Only is a folder that holds one snapshot and no change after it.
type dataT struct {
	State int
	Only  bool
}

// channelT is a release channel, a record of its own. An ordinary instance runs
// a stateless build without the lock; an HA one, or one asked to convert, runs
// every build under it.
type channelT struct {
	Stateless bool
	At        int
}

// owedT is an HA lock this box may have left, and the marker it owes it.
type owedT struct {
	at     int // the lock's
	marker lockT
	disk   bool // it survives the agent
}

type object struct {
	body any
	etag string
	at   int
}

type cond struct {
	mode string // "", "absent" or "match"
	etag string
}

var (
	always = cond{}
	absent = cond{mode: "absent"}
)

func match(etag string) cond { return cond{"match", etag} }

type outcome int

const (
	done    outcome = iota // applied and answered
	refused                // its condition failed
	unknown                // no answer
)

type flight struct {
	key  string
	body any // nil deletes
	c    cond
	due  int // the turn it may land from
}

// boxT is one box: its disk, and what its agent holds in memory.
type boxT struct {
	id, place  int
	boot, pid  int
	db         int // local database, -1 when there is none
	files, env int
	secret     bool
	sched      int
	owed       []owedT

	// The app can outlive its agent.
	down     bool
	orphan   bool
	orphanHA bool

	// Memory, gone with the agent.
	procs   []*proc
	running bool
	runHA   bool
	lease   *leaseT
	visitor bool
	hold    bool     // step 5: no schedule or secrets write may begin
	writers int      // those under way
	taken   bool     // this run took another box's lease when it ran out
	row     *recordT // its copy of the record, as old as its last pass
}

type leaseT struct {
	lock   lockT
	etag   string
	ok     bool
	ending bool
}

type world struct {
	rng     *rand.Rand
	seed    int64
	m       string // the mutation under test, "" for the design
	now     int
	turns   int
	objects map[string]object
	flying  []flight
	boxes   []*boxT
	console *boxT // the record's other writers
	calm    bool
	verbose bool
	log     []string
	bad     string
	events  map[string]int

	parent    []int  // each database state's predecessor
	tables    []bool // whether it has any table
	truth     int    // the last run's database
	clean     bool   // that run ended in a sleep that saved it
	last      *boxT  // the box it ran on
	filesNow  int    // the instance's tree as its last run left it
	envNow    int
	secretNow bool
	schedNow  int
	next      int
	acked     int // the newest HA state the store confirmed
	served    bool
	converted string // the attempt whose switch landed
	secretWas bool   // the store holds the secret and may not lose it
	envWas    int
}

func (w *world) id() int             { w.next++; return w.next }
func (w *world) pct(n int) bool      { return w.rng.Intn(100) < n }
func (w *world) fault(n int) bool    { return !w.calm && w.pct(n) }
func (w *world) event(name string)   { w.events[name]++ }
func (w *world) on(m string) bool    { return slices.Contains(strings.Split(w.m, "+"), m) }
func key(place int, n string) string { return fmt.Sprintf("p%d/%s", place, n) }

func (w *world) logf(f string, a ...any) {
	if w.verbose {
		w.log = append(w.log, fmt.Sprintf("%4d ", w.now)+fmt.Sprintf(f, a...))
	}
}

func (w *world) fail(f string, a ...any) {
	if w.bad == "" {
		w.bad = fmt.Sprintf(f, a...)
		w.logf("VIOLATION %s", w.bad)
	}
}

// newState is a commit over from.
func (w *world) newState(from int) int {
	w.parent = append(w.parent, from)
	w.tables = append(w.tables, !w.pct(4))
	return len(w.parent) - 1
}

func (w *world) extends(a, b int) bool { // a holds everything b does
	for ; a >= 0; a = w.parent[a] {
		if a == b {
			return true
		}
	}
	return b < 0
}

// apply is the store taking one write.
func (w *world) apply(f flight) (string, outcome) {
	cur, found := w.objects[f.key]
	switch {
	case f.c.mode == "absent" && found, f.c.mode == "match" && (!found || cur.etag != f.c.etag):
		return "", refused
	}
	if f.body == nil {
		delete(w.objects, f.key)
		w.logf("  store: deleted %s", f.key)
		return "", done
	}
	if d, ok := f.body.(dataT); ok && found && !strings.Contains(f.key, "/c-") {
		// The root and a run's folder are histories of files. A late file
		// one already holds changes nothing; one of another history damages
		// the root, which is a loss an ordinary instance can have today.
		switch old := cur.body.(dataT); {
		case w.extends(old.State, d.State):
			return cur.etag, done
		case w.extends(d.State, old.State):
		case strings.HasSuffix(f.key, "/root"):
			w.clean = false
			w.event("root damaged")
		default:
			w.fail("two histories in %s", f.key)
		}
	}
	o := object{f.body, fmt.Sprintf("%#v", f.body), w.now}
	w.objects[f.key] = o
	w.logf("  store: %s = %+v", f.key, f.body)
	w.watch(f.key, f.body)
	return o.etag, done
}

// watch is what must hold at every write.
func (w *world) watch(k string, body any) {
	switch b := body.(type) {
	case lockT:
		if b.Kind == "marker" && b.Base != "" && w.converted == "" {
			w.converted = b.Base
			w.event("switched")
			rec := w.record()
			if k != key(rec.Place, "lock") {
				w.fail("the switch landed in a place the record doesn't name: %s, record %+v", k, rec)
			}
			if rec.Blocker {
				w.fail("the switch landed on an instance HA can't run: %+v", rec)
			}
			if w.anyRunning() {
				w.fail("the switch landed while the instance runs")
			}
		}
	case manifestT:
		r, ok := w.objects["record"].body.(recordT)
		if !ok || k != key(r.Place, "manifest") {
			return // a place the instance has left, or hasn't reached
		}
		if w.secretWas && !b.Secret {
			w.fail("a manifest write lost the stored secret: %+v", b)
		}
		if b.Attempt != "" && (b.Secret != w.secretWas || b.Env != w.envWas) {
			w.fail("an attempt changed the secrets an ordinary start reads: %+v, were %d", b, w.envWas)
		}
		w.secretWas, w.envWas = b.Secret, b.Env
	}
}

func (w *world) anyRunning() bool {
	return slices.ContainsFunc(w.boxes, func(b *boxT) bool { return b.running })
}

func (w *world) record() recordT { return w.objects["record"].body.(recordT) }

// killed ends an actor whose agent is gone.
type killed struct{}

// proc is one actor in one agent, a goroutine that runs only while the
// scheduler waits for it.
type proc struct {
	w      *world
	b      *boxT
	name   string
	at     string // the step of a conversion it is in
	resume chan bool
	yields chan bool // true: finished
	over   bool
}

func (w *world) spawn(b *boxT, name string, f func(p *proc)) {
	p := &proc{w: w, b: b, name: name, resume: make(chan bool), yields: make(chan bool)}
	b.procs = append(b.procs, p)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(killed); !ok {
					panic(r)
				}
			}
			p.yields <- true
		}()
		if !<-p.resume {
			return
		}
		f(p)
	}()
}

// step runs p to its next request.
func (p *proc) step(live bool) {
	p.resume <- live
	if <-p.yields {
		p.over = true
	}
}

func (p *proc) yield() {
	p.yields <- false
	if !<-p.resume {
		panic(killed{})
	}
}

func (p *proc) get(k string) (object, bool, bool) {
	p.yield()
	if p.w.fault(3) {
		return object{}, false, false
	}
	o, found := p.w.objects[k]
	return o, found, true
}

// put sends one write (body nil: a delete). once is a write with the
// client's retries off.
func (p *proc) put(k string, body any, c cond, once bool) (string, outcome) {
	w := p.w
	p.yield()
	w.logf("box %d %s: put %s %+v %s", p.b.id, p.name, k, body, c.mode)
	f := flight{key: k, body: body, c: c}
	lost, repeated := 14, 12
	if w.seed%4 == 0 { // a store that repeats almost everything
		lost, repeated = 20, 70
	}
	if w.fault(lost) {
		switch w.rng.Intn(4) {
		case 0: // lands, the answer is lost
			w.apply(f)
		case 1, 2: // may land later
			w.delay(f)
		}
		w.logf("  no answer")
		p.yield()
		return "", unknown
	}
	if !once && w.fault(repeated) {
		w.delay(f) // an earlier try, still on its way
	}
	etag, out := w.apply(f)
	p.yield() // the agent can die between the write and its answer
	return etag, out
}

// delay sends a write on its way: usually it lands soon, and sometimes only
// after several more runs of the instance.
func (w *world) delay(f flight) {
	if f.due = w.turns; w.pct(35) {
		f.due += w.rng.Intn(1500)
	}
	w.flying = append(w.flying, f)
}

// stopAgent ends every actor of b and what it held in memory. Its app runs
// on until something stops it.
func (w *world) stopAgent(b *boxT, how string) {
	for _, p := range b.procs {
		if !p.over {
			if p.at != "" {
				w.event(how + " at " + p.at)
			}
			p.step(false)
		}
	}
	if b.running {
		b.orphan, b.orphanHA = true, b.runHA
	}
	b.procs, b.running, b.runHA, b.lease, b.row = nil, false, false, nil, nil
	b.visitor, b.hold, b.writers, b.down = false, false, 0, true
	b.taken = false
	b.owed = slices.DeleteFunc(b.owed, func(o owedT) bool { return !o.disk })
	b.pid++
}

// startAgent stops what an earlier agent left running before anything else,
// and holds the instance's writers until it has read the record.
func (w *world) startAgent(b *boxT) {
	b.down, b.orphan, b.hold = false, false, true
	w.spawn(b, "recovers", recovers)
}

func (w *world) reap() {
	for _, b := range append(w.boxes[:len(w.boxes):len(w.boxes)], w.console) {
		b.procs = slices.DeleteFunc(b.procs, func(p *proc) bool { return p.over })
	}
}

func (b *boxT) has(name string) bool {
	return slices.ContainsFunc(b.procs, func(p *proc) bool { return p.name == name && !p.over })
}

func (w *world) dump() string { return strings.Join(w.log, "\n") }
