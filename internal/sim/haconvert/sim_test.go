package haconvert

import (
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"sync"
	"testing"
)

func newWorld(seed int64, mutation string, verbose bool) *world {
	w := &world{rng: rand.New(rand.NewSource(seed)), seed: seed, m: mutation, verbose: verbose,
		objects: map[string]object{}, events: map[string]int{}, truth: -1, console: &boxT{}}
	w.apply(flight{key: "record", body: recordT{}})
	w.apply(flight{key: "channel", body: channelT{At: w.id()}})
	for _, place := range []int{0, 0, 1} {
		b := &boxT{place: place}
		w.boxes = append(w.boxes, b)
		w.replace(b)
		w.startAgent(b)
	}
	return w
}

// replace is a box lost with its disk, and a new one in its place.
func (w *world) replace(b *boxT) {
	w.stopAgent(b, "box lost")
	b.id, b.db, b.files, b.env, b.sched, b.secret = w.id(), -1, 0, 0, 0, false
	b.owed, b.orphan = nil, false
	if w.last == b {
		w.last = nil
	}
}

// visit is a request for the instance on one box.
func (w *world) visit(b *boxT) {
	if b.down || b.running || b.has("start") {
		return
	}
	if b.has("sleep") {
		if !w.on("visitor-unheard") {
			b.visitor = true
		}
		return
	}
	if b.lease == nil {
		w.spawn(b, "start", start)
	}
}

func (w *world) tick() {
	w.now++
	for _, b := range w.boxes {
		if !b.running && !(b.healthy(w) && b.lease.lock.ha() && b.has("start")) {
			continue
		}
		if !b.healthy(w) { // the watchdog stops the app before the lease ends
			b.running, b.lease = false, nil
			w.logf("box %d stops: its lease", b.id)
			continue
		}
		if b.lease.lock.Exp-w.now < ttl-3 && !b.lease.ending && !b.has("renew") && !b.has("sleep") {
			w.spawn(b, "renew", renew)
		}
	}
}

// move changes the instance's region as an ordinary move does: it takes the
// old place's lock, copies, writes the record, and leaves the old place shut.
// Its own writes are taken as sound: they are today's, not a conversion's.
func move(p *proc) {
	w := p.w
	write := func(k string, body any, c cond) bool {
		p.yield()
		_, out := w.apply(flight{key: k, body: body, c: c})
		return out == done
	}
	rec, etag, ok := p.rec()
	if !ok || rec.HA || rec.State == "switching" && !w.on("move-while-switching") {
		return
	}
	from, to := key(rec.Place, "lock"), 1-rec.Place
	l, letag, found, ok := p.lock(rec.Place)
	if !ok || found && (l.Kind != "ord" || l.Exp > w.now) {
		return
	}
	if slices.ContainsFunc(w.boxes, func(b *boxT) bool { return b.orphan }) {
		return // an app whose agent died is stopped first
	}
	c := absent
	if found {
		c = match(letag)
	}
	shut := lockT{Kind: "moved", At: w.id()}
	if !write(from, shut, c) {
		return
	}
	for _, n := range []string{"root", "manifest"} {
		write(key(to, n), nil, always)
		if o, ok := w.objects[key(rec.Place, n)]; ok {
			write(key(to, n), o.body, always)
		}
	}
	if !write("record", recordT{Place: to, Blocker: rec.Blocker}, match(etag)) {
		write(from, nil, match(fmt.Sprintf("%#v", shut)))
		return
	}
	w.last = nil
	w.event("moved")
	if o, ok := w.objects[key(to, "lock")]; ok && o.body.(lockT).Kind == "moved" {
		write(key(to, "lock"), nil, match(o.etag))
	}
}

// ask is ha-convert. The floor that keeps older releases from writing records
// was raised before the first request.
func ask(p *proc) {
	if _, found, ok := p.get("floor"); !ok {
		return
	} else if !found {
		p.put("floor", 1, always, false)
		return
	}
	if rec, etag, ok := p.rec(); ok && rec.State == "" && !rec.HA && !rec.Blocker {
		rec.State = "asked"
		p.put("record", rec, match(etag), false)
	}
}

// block adds or removes something HA can't run with. One that comes ends a
// request, and is refused while switching.
func block(p *proc) {
	rec, etag, ok := p.rec()
	if !ok || rec.HA || rec.State == "switching" && !p.w.on("block-while-switching") {
		return
	}
	if rec.Blocker = !rec.Blocker; rec.Blocker {
		rec.State, rec.Attempt = "", ""
	}
	p.put("record", rec, match(etag), false)
}

// oldWriter is a console on a release that doesn't know ha_convert. It reads
// the record, then the floor, and writes on that record.
func oldWriter(p *proc) {
	refused := func() bool {
		_, found, ok := p.get("floor")
		return !ok || found && !p.w.on("old-record-writer")
	}
	early := p.w.on("floor-read-first")
	if early && refused() {
		return
	}
	rec, etag, ok := p.rec()
	if !ok || rec.HA || !early && refused() {
		return
	}
	rec.State, rec.Attempt = "", ""
	p.put("record", rec, match(etag), false)
}

// promote moves a release channel to a stateless build, or back, whatever the
// instance is.
func promote(p *proc) {
	if o, _, ok := p.get("channel"); ok {
		p.put("channel", channelT{Stateless: !o.body.(channelT).Stateless, At: p.w.id()}, match(o.etag), false)
	}
}

// act is one thing somebody else does.
func (w *world) act() {
	b := w.boxes[w.rng.Intn(len(w.boxes))]
	if b.down {
		if w.pct(25) {
			w.startAgent(b)
		} else if b.orphan && w.pct(30) {
			b.db = w.newState(b.db) // the app writes on; nothing uploads it
			if w.last == b {
				w.truth = b.db
			}
		}
		return
	}
	once := func(on *boxT, name string, f func(*proc)) {
		if !on.has(name) {
			w.spawn(on, name, f)
		}
	}
	busy := !b.running || b.has("sleep")
	switch n := w.rng.Intn(100); {
	case n < 30:
		w.visit(b)
	case n < 45 && !busy:
		once(b, "sleep", sleep)
	case n < 62 && !busy:
		w.commit(b)
	case n < 72 && !busy:
		once(b, "upload", upload)
	case n < 77 && w.last == b:
		once(b, "schedule", schedule)
	case n < 82:
		once(b, "secrets", secrets)
	case n < 87 && !w.on("never-resolved"):
		once(b, "resolve", resolve)
	case n < 88:
		once(b, "collect", collect)
	case n < 89:
		if once(b, "duty", duty); len(b.owed) > 0 {
			once(b, "owes", owes)
		}
	case n < 93:
		once(w.console, "ask", ask)
	case n < 94:
		once(w.console, "block", block)
	case n < 95:
		once(w.console, "move", move)
	case n < 96:
		once(w.console, "old writer", oldWriter)
		if w.pct(25) { // nobody happens to put back a build that can't start
			once(w.console, "promote", promote)
		}
	case n < 97 && !b.running && len(b.procs) == 0 && !w.converting():
		b.secret, b.env = false, 0 // the box loses its copy of the secret
	case n < 98:
		if w.stopAgent(b, "agent killed"); len(w.console.procs) > 0 && !w.console.has("move") {
			w.stopAgent(w.console, "console") // today's recovery finishes a move
			w.event("console killed")
		}
	case n < 99:
		w.stopAgent(b, "box restarted")
		b.boot++
		b.orphan = false
	case n == 99:
		w.replace(b)
	}
}

func (w *world) converting() bool { return w.record().State == "switching" }

// commit is the app writing: its database, and sometimes a file or a secret.
func (w *world) commit(b *boxT) {
	b.db = w.newState(b.db)
	if b.runHA {
		w.tables[b.db] = true
	}
	w.truth = b.db
	if b.runHA {
		return
	}
	if w.pct(30) {
		b.files = w.id()
	}
	if w.pct(20) {
		b.env, b.secret = w.id(), true
	}
	w.filesNow, w.envNow = b.files, b.env
}

// turn runs one actor to its next request, lands a late write, or lets time
// pass.
func (w *world) turn() {
	w.reap()
	w.turns++
	var ready []*proc
	for _, b := range w.boxes {
		ready = append(ready, b.procs...)
	}
	ready = append(ready, w.console.procs...)
	switch n := w.rng.Intn(100); {
	case n < 8:
		w.tick()
	case n < 14 && len(w.flying) > 0:
		i := w.rng.Intn(len(w.flying))
		f := w.flying[i]
		if f.due > w.turns && !w.calm {
			return
		}
		w.flying = append(w.flying[:i:i], w.flying[i+1:]...)
		if w.pct(85) {
			w.logf("late: %s", f.key)
			w.apply(f)
		}
	case n < 30 && !w.calm:
		w.act()
	case len(ready) > 0:
		ready[w.rng.Intn(len(ready))].step(true)
	}
}

func runSeed(seed int64, mutation string, verbose bool) *world {
	w := newWorld(seed, mutation, verbose)
	for i := 0; i < 2500 && w.bad == ""; i++ {
		w.turn()
	}
	w.finish()
	for _, b := range append(w.boxes[:len(w.boxes):len(w.boxes)], w.console) {
		w.stopAgent(b, "end")
	}
	return w
}

// finish lets the store answer again, and asks for what must then follow:
// with no visitor a record stops saying switching, and with one the instance
// starts, twice, whatever was running before.
func (w *world) finish() {
	w.calm = true
	w.logf("== calm")
	for _, b := range w.boxes {
		if b.down {
			w.startAgent(b)
		}
	}
	quiet := func() bool { return !w.converting() && len(w.flying) == 0 && len(w.console.procs) == 0 }
	for i := 0; i < 4000 && w.bad == "" && !(quiet() && i > 600); i++ {
		w.turn()
		if b := w.boxes[w.rng.Intn(len(w.boxes))]; i%20 == 0 && !b.has("resolve") && !w.on("never-resolved") {
			w.spawn(b, "resolve", resolve)
		}
	}
	if w.bad == "" && w.converting() {
		w.fail("the record still says switching: %+v", w.record())
	}
	if w.bad == "" && w.converted != "" && !w.record().HA {
		w.fail("converted, and the record doesn't say so: %+v", w.record())
	}
	for range 3 {
		for _, b := range w.boxes {
			w.stopAgent(b, "end")
			w.startAgent(b)
		}
		for i := 0; i < 4000 && w.bad == "" && !w.anyRunning(); i++ {
			w.turn()
			if i%20 == 0 {
				for _, b := range w.boxes {
					w.visit(b)
				}
			}
		}
		if w.bad == "" && !w.anyRunning() {
			w.fail("nobody can start the instance: record %+v, lock %+v", w.record(), w.objects[key(w.record().Place, "lock")].body)
		}
	}
}

func seeds(def int) int {
	if n, err := strconv.Atoi(os.Getenv("HACONV_SEEDS")); err == nil && n > 0 {
		return n
	}
	return def
}

// sweep runs seeds 1 to n and answers the failures, lowest seed first, and
// how often each event happened.
func sweep(n int, mutation string, stopAtFirst bool) ([]*world, map[string]int) {
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed []*world
		events = map[string]int{}
		next   int64
	)
	for range min(runtime.GOMAXPROCS(0), 6) {
		wg.Go(func() {
			for {
				mu.Lock()
				next++
				seed, stop := next, stopAtFirst && len(failed) > 0
				mu.Unlock()
				if seed > int64(n) || stop {
					return
				}
				w := runSeed(seed, mutation, false)
				mu.Lock()
				for k, v := range w.events {
					events[k] += v
				}
				if w.bad != "" {
					failed = append(failed, w)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	sort.Slice(failed, func(i, j int) bool { return failed[i].seed < failed[j].seed })
	return failed, events
}

// TestConversion is the sweep. HACONV_SEEDS sets how many; HACONV_SEED=n
// prints one, and HACONV_MUTATE=name breaks one rule in it.
func TestConversion(t *testing.T) {
	m := os.Getenv("HACONV_MUTATE")
	if s := os.Getenv("HACONV_SEED"); s != "" {
		seed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		w := runSeed(seed, m, true)
		t.Log("\n" + w.dump())
		if w.bad != "" {
			t.Fatal(w.bad)
		}
		return
	}
	n := seeds(3000)
	failed, events := sweep(n, m, false)
	for i, w := range failed {
		if i == 5 {
			break
		}
		t.Errorf("seed %d: %s", w.seed, w.bad)
	}
	t.Logf("%d seeds, %d failed", n, len(failed))
	names := make([]string, 0, len(events))
	for k := range events {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		t.Logf("%8d %s", events[k], k)
	}
	if n < 3000 || m != "" {
		return
	}
	want := []string{"switched", "first HA start", "moved", "copy collected", "root damaged", "owed marker sent",
		"HA takeover", "HA adoption", "duty adoption", "stateless build under the lock", "console killed", "attempt: switched"}
	for _, step := range []string{"3 mark", "4 claim", "6 copy", "6 files", "7 switch"} {
		want = append(want, "attempt: "+step, "agent killed at "+step, "box lost at "+step, "box restarted at "+step)
	}
	for _, k := range want {
		if events[k] == 0 {
			t.Errorf("never happened: %s", k)
		}
	}
}
