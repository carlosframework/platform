package haconvert

import (
	"fmt"
	"slices"
	"strings"
)

// healthy is a lease its holder may still act under.
func (b *boxT) healthy(w *world) bool {
	return b.lease != nil && b.lease.ok && w.now < b.lease.lock.Exp-margin
}

func (p *proc) lock(place int) (lockT, string, bool, bool) {
	o, found, ok := p.get(key(place, "lock"))
	if !ok || !found {
		return lockT{}, "", false, ok
	}
	return o.body.(lockT), o.etag, true, true
}

func (p *proc) rec() (recordT, string, bool) {
	o, _, ok := p.get("record")
	if !ok {
		return recordT{}, "", false
	}
	r := o.body.(recordT)
	p.b.row = &r
	return r, o.etag, true
}

// putRead is put for a body that nobody else can write: when the answer is
// lost, it reads.
func (p *proc) putRead(k string, body any, c cond) bool {
	_, out := p.put(k, body, c, false)
	if out == done {
		return true
	}
	o, found, ok := p.get(k)
	return ok && found && o.body == body
}

// start is a visitor's request on a box.
func start(p *proc) {
	w, b := p.w, p.b
	var rec recordT
	if b.row != nil && w.pct(50) {
		rec = *b.row // as old as the last pass
	} else {
		var ok bool
		if rec, _, ok = p.rec(); !ok {
			return
		}
	}
	if rec.Place != b.place {
		return
	}
	// A stateless build of an ordinary instance starts beside the lock, so its
	// last check reads the record itself. Only the check is modeled: the run
	// that follows takes the lock as any other.
	ch, _, ok := p.get("channel")
	if !ok {
		return
	}
	if ch.body.(channelT).Stateless {
		if !w.on("stateless-on-stale-row") {
			if rec, _, ok = p.rec(); !ok || rec.Place != b.place {
				return
			}
		}
		if beside := !rec.HA && rec.State == ""; beside && w.converted != "" {
			w.fail("a stateless build starts beside the lock of a converted instance")
			return
		} else if !beside {
			w.event("stateless build under the lock")
		}
	}
	for range 3 {
		l, etag, found, ok := p.lock(b.place)
		switch {
		case !ok:
			return
		case found && l.ha():
			haStart(p, l, etag)
			return
		case rec.HA:
			w.fail("an HA instance has no HA lock: %+v", l)
			return
		case found && l.Kind == "moved":
			return
		case found && l.Exp > w.now && (l.Box != b.id || l.Boot == b.boot):
			return // somebody's; the visitor waits
		}
		c := absent
		if found {
			c = match(etag)
		}
		mine := lockT{Kind: "ord", Box: b.id, Pid: b.pid, Boot: b.boot, Exp: w.now + ttl, At: w.id()}
		if p.putRead(key(b.place, "lock"), mine, c) {
			b.lease = &leaseT{lock: mine, etag: fmt.Sprintf("%#v", mine), ok: true}
			b.taken = found && l.Box != b.id && !w.gone(l.Box)
			ordinaryStart(p)
			return
		}
	}
}

func ordinaryStart(p *proc) {
	w, b := p.w, p.b
	root, found, ok := p.get(key(b.place, "root"))
	man, mfound, mok := p.get(key(b.place, "manifest"))
	if !ok || !mok || !b.healthy(w) {
		b.lease = nil // left to expire
		return
	}
	state := b.db
	if found && !w.extends(state, root.body.(dataT).State) || state < 0 {
		state = -1
		if found {
			state = root.body.(dataT).State
		}
	}
	if mfound {
		if m := man.body.(manifestT); m.Secret && !b.secret {
			b.secret, b.env = true, m.Env
		}
	}
	w.runs(b, false)
	if w.converted != "" {
		w.fail("an ordinary start after the switch")
	}
	// More than the last sleep saved is a box that kept writes it couldn't
	// upload in an earlier run, as today.
	if w.clean && !w.extends(state, w.truth) {
		w.fail("an ordinary start serves %d, the last sleep saved %d", state, w.truth)
	}
	if state < 0 {
		state = w.newState(-1)
	}
	b.db, w.truth, w.clean, w.last = state, state, false, b
	w.filesNow, w.envNow, w.schedNow = b.files, b.env, b.sched
}

func (w *world) runs(b *boxT, ha bool) {
	for _, o := range w.boxes {
		switch {
		case o == b:
		case o.running, o.orphan && o.orphanHA:
			w.fail("two boxes run the instance")
		case o.orphan && ha:
			w.event("HA start beside an ordinary app whose agent died")
		case o.orphan: // an ordinary lease that ran out proves nothing, as today
			w.event("overlap with an app whose agent died")
		}
	}
	b.running, b.runHA, b.visitor = true, ha, false
	w.logf("box %d runs, ha=%v", b.id, ha)
}

// gone is the proof that a box was terminated.
func (w *world) gone(id int) bool {
	return !slices.ContainsFunc(w.boxes, func(b *boxT) bool { return b.id == id })
}

// carries is carlos_base in every lock written before head.json exists.
func (w *world) carries(l lockT, writer string) lockT {
	if w.on("base-dropped-by-" + writer) {
		l.Base, l.BaseSum = "", ""
	}
	return l
}

// owe remembers a lock this box may have left, whose marker has no answer.
func (b *boxT) owe(l, marker lockT, disk bool) {
	b.owed = append(b.owed, owedT{l.At, marker, disk})
}

// owes writes the markers a box owes, each on the exact lock it is for.
func owes(p *proc) {
	b := p.b
	l, etag, found, ok := p.lock(b.place)
	if !ok || b.lease != nil {
		return
	}
	for _, o := range b.owed {
		if found && l.At == o.at {
			p.w.event("owed marker sent")
			if _, out := p.put(key(b.place, "lock"), o.marker, match(etag), false); out != done {
				return
			}
			break
		}
	}
	b.owed = nil
}

func (w *world) marker(l lockT, writer string) lockT {
	return w.carries(lockT{Kind: "marker", Gen: l.Gen, Clean: true, Base: l.Base, BaseSum: l.BaseSum}, writer)
}

// haStart is a start from an HA lock. A held one is taken only on proof: its
// box was terminated, or it is this box and nothing of the instance runs.
func haStart(p *proc, l lockT, etag string) {
	w, b := p.w, p.b
	writer := "take"
	if l.Kind == "held" {
		if l.Box != b.id && !w.gone(l.Box) {
			return
		}
		if writer = "takeover"; l.Box == b.id {
			writer = "adoption"
		}
		w.event("HA " + writer)
	}
	k := func(n string) string { return key(b.place, n) }
	mine := w.carries(lockT{Kind: "held", Gen: l.Gen + 1, Box: b.id, Pid: b.pid, Boot: b.boot,
		Exp: w.now + ttl, At: w.id(), Base: l.Base, BaseSum: l.BaseSum}, writer)
	if !p.putRead(k("lock"), mine, match(etag)) {
		b.owe(mine, w.marker(mine, "unused-take"), false) // it may have landed
		return
	}
	b.lease = &leaseT{lock: mine, etag: fmt.Sprintf("%#v", mine), ok: true}
	state, m, ok := haTake(p, mine)
	if !ok || !b.healthy(w) {
		if b.lease != nil {
			release(p, "failed-start") // a start that did not run
		}
		return
	}
	w.runs(b, true)
	b.db, b.files, b.env, b.sched, b.secret = state, m.Files, m.Env, m.Sched, m.Secret
	if !w.served {
		want := manifestT{Attempt: m.Attempt, Files: w.filesNow, Env: w.envNow, Sched: w.schedNow, Secret: w.secretWas}
		if state != w.truth {
			w.fail("the first HA start serves %d, the last ordinary run saved %d", state, w.truth)
		}
		if want.sum() != m.sum() {
			w.fail("the first HA start serves %+v, the last ordinary run left %+v", m, want)
		}
		w.served, w.acked = true, state
		w.event("first HA start")
	} else if !w.extends(state, w.acked) {
		w.fail("an HA start serves %d without the stored %d", state, w.acked)
	}
	w.truth = state
}

// haTake is hawake.go's order: copy the predecessor's folder to this take's
// own, restore from that, check it, restore the files, fence, switch the head.
func haTake(p *proc, mine lockT) (int, manifestT, bool) {
	w, b := p.w, p.b
	k := func(n string) string { return key(b.place, n) }
	none := manifestT{}
	head, headed, ok := p.get(k("head"))
	if !ok {
		return 0, none, false
	}
	from, hc := "c-"+mine.Base, absent
	if headed {
		hc = match(head.etag)
	}
	usesBase := !headed || w.on("base-over-head") && mine.Base != ""
	switch {
	case !usesBase:
		from = fmt.Sprintf("g-%d", head.body.(headT).Gen)
	case mine.Base == "" || w.on("copy-from-root"):
		from = "root"
	}
	if w.on("stateless-refused") {
		if ch, _, ok := p.get("channel"); !ok || ch.body.(channelT).Stateless {
			return 0, none, false
		}
	}
	src, found, ok := p.get(k(from))
	if !ok || !found {
		return 0, none, false
	}
	copied := src.body.(dataT)
	if !usesBase && copied.Only && !head.body.(headT).Snap {
		return 0, none, false // no_l0
	}
	own := k(fmt.Sprintf("g-%d", mine.Gen))
	if !p.putRead(own, copied, absent) {
		return 0, none, false
	}
	for range w.rng.Intn(60) { // a large database takes a while
		p.yield()
	}
	dst, found, ok := p.get(own)
	if !ok || !found || w.fault(3) {
		return 0, none, false // a restore that failed half way
	}
	state := dst.body.(dataT).State
	b.db = state
	if !w.tables[state] {
		return 0, none, false // lease.CheckDB
	}
	man, found, ok := p.get(k("manifest"))
	if !ok {
		return 0, none, false
	}
	if !found {
		w.fail("an HA start finds no manifest")
		return 0, none, false
	}
	m := man.body.(manifestT)
	if usesBase && !w.on("manifest-unchecked") && (m.Attempt != mine.Base || m.sum() != mine.BaseSum) {
		w.event("manifest refused")
		return 0, none, false
	}
	p.yield() // the files
	m.LockGen = mine.Gen
	if !b.healthy(w) || !p.putRead(k("manifest"), m, match(man.etag)) || !b.healthy(w) {
		return 0, none, false
	}
	return state, m, p.putRead(k("head"), headT{mine.Gen, copied.Only && !w.on("snapshot-unrecorded")}, hc)
}

// release leaves an HA marker, or owes it.
func release(p *proc, writer string) {
	w, b := p.w, p.b
	if b.lease != nil {
		b.lease.ending = true // no renewal begins, and one under way ends first
	}
	for b.has("renew") {
		p.yield()
	}
	if b.lease == nil {
		return
	}
	l := b.lease.lock
	marker := w.marker(l, writer)
	_, out := p.put(key(b.place, "lock"), marker, match(b.lease.etag), false)
	if out == unknown {
		b.owe(l, w.marker(l, "owed"), true)
	}
	b.lease = nil
}

// renew keeps a lease. It is one lease's: a later start has its own.
func renew(p *proc) {
	w, b, own := p.w, p.b, p.b.lease
	if own == nil || !b.running && !own.lock.ha() {
		return
	}
	next := own.lock
	next.Exp, next.At = w.now+ttl, w.id()
	if next.ha() {
		next = w.carries(next, "renewal")
	}
	k := key(b.place, "lock")
	until := own.lock.Exp - margin
	defer func() {
		// The loss is latched: an answer after the old deadline is good for
		// the release's condition and never makes the lease healthy again.
		if w.now >= until {
			own.ok = false
		}
	}()
	if _, out := p.put(k, next, match(own.etag), false); out != done {
		o, found, ok := p.get(k)
		if !ok {
			return
		}
		if !found || o.body != any(next) {
			own.ok = own.ok && found && o.etag == own.etag
			return
		}
	}
	own.lock, own.etag = next, fmt.Sprintf("%#v", next)
}

// upload is the replicator: the root for an ordinary run, the run's own
// folder for an HA one.
func upload(p *proc) {
	w, b := p.w, p.b
	if !b.running || b.lease == nil {
		return
	}
	state, ha := b.db, b.runHA
	name := "root"
	if ha {
		name = fmt.Sprintf("g-%d", b.lease.lock.Gen)
	}
	if _, out := p.put(key(b.place, name), dataT{State: state}, always, false); out == done && ha && w.extends(state, w.acked) {
		w.acked = state
	}
}

// secrets publishes a box's stored secret as an ordinary instance does, under
// one ordinary lease from its first check to its commit, retries included.
func secrets(p *proc) {
	w, b := p.w, p.b
	own := b.lease
	allowed := func() bool {
		return w.on("secrets-without-lease") ||
			b.lease == own && b.healthy(w) && own.lock.Kind == "ord" && !b.hold && b.running
	}
	if !b.secret || !allowed() {
		return
	}
	b.writers++
	defer func() { b.writers-- }()
	for range 3 {
		env := b.env
		man, found, ok := p.get(key(b.place, "manifest"))
		if !ok || !allowed() {
			return
		}
		m, c := manifestT{}, absent
		if found {
			m, c = man.body.(manifestT), match(man.etag)
		}
		if m.Secret && m.Env == env {
			return
		}
		m.Secret, m.Env, m.Attempt = true, env, ""
		if _, out := p.put(key(b.place, "manifest"), m, c, false); out != refused {
			return
		}
	}
}

// schedule is a schedule changed on the box that has the instance's row,
// awake or asleep.
func schedule(p *proc) {
	w, b := p.w, p.b
	if b.hold && !w.on("no-hold") {
		return
	}
	b.writers++
	defer func() { b.writers-- }()
	rec, _, ok := p.rec()
	if !ok || rec.HA || rec.State == "switching" && !w.on("no-hold") || w.last != b || b.runHA {
		return
	}
	p.yield()
	if w.last != b {
		return // the row went elsewhere
	}
	b.sched = w.id()
	w.schedNow = b.sched
}

// recovers is a restarted agent: it holds the instance's writes until the
// record says no conversion is under way.
func recovers(p *proc) {
	for {
		if rec, _, ok := p.rec(); ok && rec.State != "switching" {
			p.b.hold = false
			return
		}
	}
}

// duty is an agent that finds its box's own HA lock held after a restart, and
// takes it only to release it.
func duty(p *proc) {
	w, b := p.w, p.b
	l, etag, found, ok := p.lock(b.place)
	if !ok || !found || l.Kind != "held" || l.Box != b.id || b.lease != nil || b.has("start") {
		return
	}
	mine := w.carries(lockT{Kind: "held", Gen: l.Gen + 1, Box: b.id, Pid: b.pid, Boot: b.boot,
		Exp: w.now + ttl, At: w.id(), Base: l.Base, BaseSum: l.BaseSum}, "duty")
	if !p.putRead(key(b.place, "lock"), mine, match(etag)) {
		b.owe(mine, w.marker(mine, "unused-take"), false)
		return
	}
	w.event("duty adoption")
	_, out := p.put(key(b.place, "lock"), w.marker(mine, "duty"), match(fmt.Sprintf("%#v", mine)), false)
	if out == unknown {
		b.owe(mine, w.marker(mine, "owed"), true)
	}
}

// collect removes copies of attempts that came to nothing, and the one a
// converted instance no longer needs. A copy is old before the lock is read,
// and one the lock names is kept: a marked lock may still be switched.
func collect(p *proc) {
	w, b := p.w, p.b
	var old []string
	for _, k := range w.copies(b.place) {
		if w.now-w.objects[k].at > oldAge {
			old = append(old, k)
		}
	}
	l, _, _, ok := p.lock(b.place)
	if !ok {
		return
	}
	_, headed, ok := p.get(key(b.place, "head"))
	if !ok {
		return
	}
	for _, k := range old {
		switch {
		case l.ha() && !headed && k == key(b.place, "c-"+l.Base) && !w.on("collect-ignores-lock"):
		case k == key(b.place, "c-"+l.Convert) && !w.on("collect-ignores-mark"):
		default:
			p.put(k, nil, always, false)
			w.event("copy collected")
		}
	}
}

func (w *world) copies(place int) []string {
	var out []string
	for k := range w.objects {
		if strings.HasPrefix(k, key(place, "c-")) {
			out = append(out, k)
		}
	}
	sortStrings(out)
	return out
}
