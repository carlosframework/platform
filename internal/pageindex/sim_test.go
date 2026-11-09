package pageindex

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
)

var simSeed = flag.Int64("seed", 0, "seed for the page index simulation; 0 means the time")

// simScope is one scope of the simulation and the two hosts it publishes on.
type simScope struct {
	s     Scope
	hosts [2]string
}

// The scopes differ in instance (0 and 1) and in account and app (0 and 2),
// and their host names overlap, so a page is only ever told apart from
// another scope's by its scope.
var simScopes = [3]simScope{
	{Scope{Account: "acct-1", App: "shop", Instance: "web-1"}, [2]string{"a.example.com", "b.example.com"}},
	{Scope{Account: "acct-1", App: "shop", Instance: "web-2"}, [2]string{"b.example.com", "c.example.com"}},
	{Scope{Account: "acct-2", App: "blog", Instance: "web-1"}, [2]string{"c.example.com", "a.example.com"}},
}

var (
	simHosts   = []string{"a.example.com", "b.example.com", "c.example.com"}
	simPaths   = []string{"/", "/a", "/a/b", "/b", "/c", "/docs"}
	simQueries = []string{"", "x=1"}
	simInputs  = []string{"in-1", "in-2"}
)

// simHeader carries a copy of the body's identity in the page's metadata,
// so a hit can be checked even when its body is deleted before it is read.
const simHeader = "X-Sim-Page"

// simBody is what every simulated page body encodes: the attempt that
// rendered it and the ticket it rendered under. No two attempts share one.
type simBody struct {
	Scope             int
	Host, Path, Query string
	Inputs            string
	Ignore            bool // the page ignores the "consent" cookie
	Worker, Op        int
	Epoch, Seq        uint64
}

// modelEntry is one Clear or Reset that has returned.
type modelEntry struct {
	scope int
	epoch uint64 // the epoch the clear ran on, or the epoch the reset ended
	reset bool
	seq   uint64
	c     Clear
}

// simModel is the log of returned clears and resets, in return order.
type simModel struct {
	mu  sync.Mutex
	log []modelEntry
}

func (m *simModel) add(e modelEntry) {
	m.mu.Lock()
	m.log = append(m.log, e)
	m.mu.Unlock()
}

// snapshot returns the entries logged so far. The log is append-only and
// entries are never changed, so the slice may be read without the lock.
func (m *simModel) snapshot() []modelEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.log[:len(m.log):len(m.log)]
}

// modelMatches is the clear rule written out again, independently of
// Clear.matches: nil hosts is every host, nil targets is every page.
func modelMatches(c Clear, host, path, query string) bool {
	if c.Hosts != nil {
		on := false
		for _, h := range c.Hosts {
			on = on || h == host
		}
		if !on {
			return false
		}
	}
	if c.Targets == nil {
		return true
	}
	for _, t := range c.Targets {
		switch t.Kind {
		case TargetHost:
			return true
		case TargetPath:
			if t.Path == path {
				return true
			}
		case TargetURL:
			if t.Path == path && t.RawQuery == query {
				return true
			}
		}
	}
	return false
}

// simStats counts what a simulation did, so a run can show it bit.
type simStats struct {
	publishes, published, refused, busy, aborted atomic.Int64
	lookups, hits, readGone                      atomic.Int64
	missAbsent, missInputs, missCookies          atomic.Int64
	clears, resets, optins                       atomic.Int64
}

func (s *simStats) String() string {
	return fmt.Sprintf("publishes %d (indexed %d, refused %d, busy %d, aborted %d); lookups %d (hits %d, body gone before read %d; misses absent %d, inputs %d, cookies %d); clears %d; resets %d; opt-in changes %d",
		s.publishes.Load(), s.published.Load(), s.refused.Load(), s.busy.Load(), s.aborted.Load(),
		s.lookups.Load(), s.hits.Load(), s.readGone.Load(), s.missAbsent.Load(), s.missInputs.Load(), s.missCookies.Load(),
		s.clears.Load(), s.resets.Load(), s.optins.Load())
}

// sim is one simulation run over a rig.
type sim struct {
	t     *testing.T
	r     *rig
	model simModel
	stats simStats

	pauseMu  sync.Mutex
	pauseRnd *rand.Rand // drives afterCommit's pauses

	optMu [len(simScopes)]sync.Mutex // one opt-in change and its check at a time per scope

	// epochGate keeps each scope's epoch still while a Clear reads it: Clear
	// holds it shared, Reset exclusively. Publishes and lookups never take
	// it, and clears still run concurrently with one another.
	epochGate [len(simScopes)]sync.RWMutex
}

// simulationSeed is -seed, or the time. A failing test prints it.
func simulationSeed(t *testing.T) int64 {
	seed := *simSeed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("simulation seed %d (rerun with -seed %d)", seed, seed)
		}
	})
	return seed
}

// runSim runs ops random operations over 8 goroutines against a fresh index
// and returns once every goroutine is done.
func runSim(t *testing.T, ops int, seed int64) *sim {
	t.Helper()
	sm := &sim{t: t, pauseRnd: rand.New(rand.NewSource(seed))}
	sm.r = newRig(t, 1<<30, func(c *Config) {
		c.LogMax = 16 // small, so tickets also fall behind the log's floor
		c.afterCommit = sm.pause
	})
	const workers = 8
	var wg sync.WaitGroup
	for w := range workers {
		n := ops / workers
		if w < ops%workers {
			n++
		}
		rnd := rand.New(rand.NewSource(seed + int64(w) + 1))
		wg.Go(func() { sm.worker(w, n, rnd) })
	}
	wg.Wait()
	t.Logf("simulation: %v", &sm.stats)
	bites := sm.stats.hits.Load() > 0 && sm.stats.published.Load() > 0 && sm.stats.clears.Load() > 0
	if !t.Failed() && !bites {
		t.Errorf("the simulation published %d, cleared %d and hit %d times; it does not bite", sm.stats.published.Load(), sm.stats.clears.Load(), sm.stats.hits.Load())
	}
	return sm
}

// pause is afterCommit: nothing, a yield, or a sleep of up to 2 ms.
func (sm *sim) pause() {
	sm.pauseMu.Lock()
	n := sm.pauseRnd.Intn(4)
	d := time.Duration(sm.pauseRnd.Int63n(int64(2*time.Millisecond) + 1))
	sm.pauseMu.Unlock()
	switch n {
	case 0:
	case 1:
		runtime.Gosched()
	default:
		time.Sleep(d)
	}
}

// simPage is a page a worker published, which its later lookups favour.
type simPage struct {
	si     int
	k      Key
	inputs string
}

func (sm *sim) worker(w, n int, rnd *rand.Rand) {
	var recent []simPage // the worker's last few published pages
	for op := range n {
		if sm.t.Failed() {
			return
		}
		si := rnd.Intn(len(simScopes))
		switch p := rnd.Intn(100); {
		case p < 45:
			if pg, ok := sm.publish(w, op, si, rnd); ok {
				recent = append(recent, pg)
				if len(recent) > 8 {
					recent = recent[1:]
				}
			}
		case p < 90:
			// Half the lookups ask for a page this worker published, so
			// hits are common; the rest ask for anything.
			if len(recent) > 0 && rnd.Intn(2) == 0 {
				pg := pick(rnd, recent)
				sm.lookup(pg.si, pg.k, pg.inputs, rnd)
				break
			}
			// Mostly the scope's own hosts, where its pages are; sometimes
			// any host, where another scope's pages are.
			host := simScopes[si].hosts[rnd.Intn(2)]
			if rnd.Intn(4) == 0 {
				host = pick(rnd, simHosts)
			}
			k := Key{Host: host, Path: pick(rnd, simPaths), RawQuery: pick(rnd, simQueries)}
			sm.lookup(si, k, pick(rnd, simInputs), rnd)
		case p < 97:
			sm.clear(si, rnd)
		case p < 98:
			sm.reset(si)
		default:
			sm.optIn(si, rnd)
		}
	}
}

func pick[T any](rnd *rand.Rand, xs []T) T { return xs[rnd.Intn(len(xs))] }

// publish is Begin, Reserve, Write and Finish for a page on one of the
// scope's own hosts, and reports the page if it was indexed. Sometimes the
// render gives up with Abort instead.
func (sm *sim) publish(w, op, si int, rnd *rand.Rand) (pg simPage, indexed bool) {
	t, x := sm.t, sm.r.x
	ss := simScopes[si]
	sm.stats.publishes.Add(1)
	inputs := pick(rnd, simInputs)
	tk := x.Begin(ss.s, inputs)
	b := simBody{
		Scope: si, Host: ss.hosts[rnd.Intn(2)], Path: pick(rnd, simPaths), Query: pick(rnd, simQueries),
		Inputs: inputs, Ignore: rnd.Intn(2) == 0, Worker: w, Op: op, Epoch: tk.Epoch, Seq: tk.Seq,
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Errorf("encode %+v: %v", b, err)
		return
	}
	k := Key{Host: b.Host, Path: b.Path, RawQuery: b.Query}
	if rnd.Intn(2) == 0 {
		runtime.Gosched()
	}
	length := int64(len(raw))
	if rnd.Intn(4) == 0 {
		length = -1
	}
	p, err := x.Reserve(tk, k, length)
	if errors.Is(err, assetcache.ErrBusy) {
		sm.stats.busy.Add(1)
		return
	}
	if err != nil {
		t.Errorf("Reserve(%+v): %v", k, err)
		return
	}
	cut := rnd.Intn(len(raw) + 1)
	for _, part := range [][]byte{raw[:cut], raw[cut:]} {
		if _, err := p.Write(part); err != nil {
			t.Errorf("Write(%+v): %v", k, err)
			p.Abort()
			return
		}
	}
	if rnd.Intn(20) == 0 {
		p.Abort()
		sm.stats.aborted.Add(1)
		return
	}
	var ignore []string
	if b.Ignore {
		ignore = []string{"consent"}
	}
	m := assetcache.Meta{
		Header:   http.Header{"Content-Type": {"text/html"}, simHeader: {string(raw)}},
		Lifetime: time.Hour,
		Expires:  testNow.Add(time.Hour),
	}
	ok, err := p.Finish(m, ignore)
	switch {
	case err != nil:
		t.Errorf("Finish(%+v): %v", k, err)
	case ok:
		sm.stats.published.Add(1)
		return simPage{si: si, k: k, inputs: inputs}, true
	default:
		sm.stats.refused.Add(1)
	}
	return simPage{}, false
}

// lookup asks scope si for k from inputs, and checks a hit against the
// clears and resets that returned before it began.
func (sm *sim) lookup(si int, k Key, inputs string, rnd *rand.Rand) {
	t, x := sm.t, sm.r.x
	ss := simScopes[si]
	snap := sm.model.snapshot()
	var cookies []string
	if rnd.Intn(3) == 0 {
		cookies = []string{"consent"}
	}
	sm.stats.lookups.Add(1)
	e, miss := x.Lookup(ss.s, k, inputs, cookies)
	if miss != MissNone {
		if e != nil {
			t.Errorf("Lookup(%d, %+v) = an entry with miss %v", si, k, miss)
		}
		switch miss {
		case MissAbsent:
			sm.stats.missAbsent.Add(1)
		case MissInputs:
			sm.stats.missInputs.Add(1)
		case MissCookies:
			sm.stats.missCookies.Add(1)
		}
		return
	}
	if e == nil {
		t.Errorf("Lookup(%d, %+v) = no entry and no miss", si, k)
		return
	}
	sm.stats.hits.Add(1)

	raw := e.Meta.Header.Get(simHeader)
	var b simBody
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Errorf("Lookup(%d, %+v): hit without a readable %s header %q: %v", si, k, simHeader, raw, err)
		return
	}
	// I3: the page is the one asked for, in the scope asked for.
	if b.Scope != si || b.Host != k.Host || b.Path != k.Path || b.Query != k.RawQuery {
		t.Errorf("I3: Lookup(%d, %+v) served %+v", si, k, b)
	}
	pk := e.Meta.Key
	gen := fmt.Sprintf("%s%s:%016x", assetcache.PageGenPrefix, ss.s.Instance, b.Epoch)
	if pk.Account != ss.s.Account || pk.App != ss.s.App || !strings.HasPrefix(pk.Gen, gen) ||
		pk.Host != k.Host || pk.Path != k.Path || pk.RawQuery != k.RawQuery {
		t.Errorf("I3: Lookup(%d, %+v) served the object under key %+v", si, k, pk)
	}
	// The inputs and cookies are the ones the page may be served for.
	if b.Inputs != inputs {
		t.Errorf("Lookup(%d, %+v, %q) served a page rendered from %q: %+v", si, k, inputs, b.Inputs, b)
	}
	if len(cookies) > 0 && !b.Ignore {
		t.Errorf("Lookup(%d, %+v) with cookies %v served a page that ignores none: %+v", si, k, cookies, b)
	}
	// I1: nothing that returned before the lookup began removed this page.
	for _, me := range snap {
		if me.scope != b.Scope || me.epoch != b.Epoch {
			continue
		}
		if me.reset {
			t.Errorf("I1: Lookup(%d, %+v) served %+v from an epoch a returned Reset ended", si, k, b)
			break
		}
		if me.seq > b.Seq && modelMatches(me.c, b.Host, b.Path, b.Query) {
			t.Errorf("I1: Lookup(%d, %+v) served %+v (ticket seq %d), which returned clear %d %+v matches", si, k, b, b.Seq, me.seq, me.c)
			break
		}
	}

	// The bytes are the page the header names, if the body is still there.
	rd, err := e.Open(false)
	if errors.Is(err, os.ErrNotExist) {
		sm.stats.readGone.Add(1)
		return
	}
	if err != nil {
		t.Errorf("Lookup(%d, %+v): open body: %v", si, k, err)
		return
	}
	defer rd.Close()
	body, err := io.ReadAll(rd)
	if err != nil {
		t.Errorf("Lookup(%d, %+v): read body: %v", si, k, err)
		return
	}
	if string(body) != raw {
		t.Errorf("Lookup(%d, %+v): body %q under header %q", si, k, body, raw)
	}
}

// randomClear draws hosts (nil, or one or two of every scope's) and targets
// (nil, or one or two of any kind). Most are narrow, so pages live long
// enough to be hit.
func randomClear(rnd *rand.Rand) Clear {
	var c Clear
	if rnd.Intn(4) != 0 {
		for range 1 + rnd.Intn(2) {
			c.Hosts = append(c.Hosts, pick(rnd, simHosts))
		}
	}
	if rnd.Intn(10) != 0 {
		for range 1 + rnd.Intn(2) {
			kind := TargetPath
			switch n := rnd.Intn(20); {
			case n < 2:
				kind = TargetHost
			case n < 11:
				kind = TargetURL
			}
			c.Targets = append(c.Targets, Target{
				Kind:     kind,
				Path:     pick(rnd, simPaths),
				RawQuery: pick(rnd, simQueries),
			})
		}
	}
	return c
}

// clear runs a random Clear and logs it when it returns, with the epoch it
// ran on. The epoch gate keeps out Resets, so a Begin on each side sees
// that epoch; every Clear is logged.
func (sm *sim) clear(si int, rnd *rand.Rand) {
	t, x := sm.t, sm.r.x
	s := simScopes[si].s
	c := randomClear(rnd)
	sm.stats.clears.Add(1)
	sm.epochGate[si].RLock()
	before := x.Begin(s, "")
	seq := x.Clear(s, c)
	after := x.Begin(s, "")
	sm.model.add(modelEntry{scope: si, epoch: before.Epoch, seq: seq, c: c})
	sm.epochGate[si].RUnlock()
	if before.Epoch != after.Epoch {
		t.Errorf("Clear(%d): epoch moved from %x to %x with Resets held off", si, before.Epoch, after.Epoch)
	}
	if seq <= before.Seq || seq > after.Seq {
		t.Errorf("Clear(%d) = seq %d, outside (%d, %d] on one epoch", si, seq, before.Seq, after.Seq)
	}
}

// reset runs Reset, holding the epoch gate so no Clear is between its
// Begins, and logs that the epoch it ended is over.
func (sm *sim) reset(si int) {
	t, x := sm.t, sm.r.x
	s := simScopes[si].s
	sm.stats.resets.Add(1)
	sm.epochGate[si].Lock()
	before := x.Begin(s, "")
	x.Reset(s)
	after := x.Begin(s, "")
	sm.model.add(modelEntry{scope: si, epoch: before.Epoch, reset: true})
	sm.epochGate[si].Unlock()
	if after.Epoch == before.Epoch {
		t.Errorf("Reset(%d) left epoch %x", si, before.Epoch)
	}
}

// optIn marks or clears the scope's opt-in and checks OptedIn agrees.
func (sm *sim) optIn(si int, rnd *rand.Rand) {
	t, x := sm.t, sm.r.x
	s := simScopes[si].s
	sm.stats.optins.Add(1)
	sm.optMu[si].Lock()
	defer sm.optMu[si].Unlock()
	if rnd.Intn(2) == 0 {
		// A Reset between Begin and the mark ends the ticket's epoch,
		// and then nothing is written (false).
		if ok, err := x.MarkOptInFor(x.Begin(s, "")); err != nil {
			t.Errorf("MarkOptInFor(%d): %v", si, err)
		} else if ok && !x.OptedIn(s) {
			t.Errorf("OptedIn(%d) after MarkOptInFor = false", si)
		}
		return
	}
	if err := x.ClearOptIn(s); err != nil {
		t.Errorf("ClearOptIn(%d): %v", si, err)
	} else if x.OptedIn(s) {
		t.Errorf("OptedIn(%d) after ClearOptIn = true", si)
	}
}

// simOps is the number of operations a simulation runs.
func simOps() int {
	if testing.Short() {
		return 300
	}
	return 2000
}

// TestSimulationInvariants is P2-11: 8 goroutines publish, clear, reset,
// look up and opt in over three scopes at random, and every hit is checked
// against I1 (no returned clear or reset removed it) and I3 (it is the page
// asked for, in the scope asked for, from the inputs asked for).
func TestSimulationInvariants(t *testing.T) {
	runSim(t, simOps(), simulationSeed(t))
}

// TestStoreHoldsNoUnindexedPages: after a simulation and a Reset of every
// scope, the store holds no page objects, every lookup misses and nothing is
// reserved. A refused or replaced page left behind would still be held.
func TestStoreHoldsNoUnindexedPages(t *testing.T) {
	sm := runSim(t, simOps(), simulationSeed(t))
	x, store := sm.r.x, sm.r.store

	for _, s := range x.Scopes() {
		x.Reset(s)
	}
	if keys := pageKeys(store); len(keys) != 0 {
		t.Fatalf("store holds %d page objects after a Reset of every scope, want none: %v", len(keys), keys)
	}
	for si, ss := range simScopes {
		for _, host := range simHosts {
			for _, path := range simPaths {
				for _, query := range simQueries {
					k := Key{Host: host, Path: path, RawQuery: query}
					for _, inputs := range simInputs {
						if _, miss := x.Lookup(ss.s, k, inputs, nil); miss != MissAbsent {
							t.Fatalf("Lookup(%d, %+v, %q) after a Reset of every scope = %v, want MissAbsent", si, k, inputs, miss)
						}
					}
				}
			}
		}
	}
	if st := store.Stats(); st.Reserved != 0 {
		t.Fatalf("store has %d bytes reserved after the simulation, want none", st.Reserved)
	}
}
