package haconvert

import (
	"fmt"
	"slices"
)

func sortStrings(s []string) { slices.Sort(s) }

// sleep is finishStop: the app has stopped, and the box holds its lock.
func sleep(p *proc) {
	w, b := p.w, p.b
	if !b.running || b.lease == nil {
		return
	}
	b.running = false
	for b.has("renew") || b.has("upload") {
		p.yield()
	}
	if b.lease.lock.ha() {
		haSleep(p)
		return
	}
	saved := false
	for i := 0; i < 4 && !saved && b.healthy(w); i++ {
		_, out := p.put(key(b.place, "root"), dataT{State: b.db}, always, false)
		saved = out == done
	}
	if !saved {
		b.lease = nil // the lock expires; the box still has the database
		return
	}
	// A late file of a lost run can damage the root once the save is answered.
	w.clean = w.extends(w.objects[key(b.place, "root")].body.(dataT).State, b.db)
	attempt := fmt.Sprintf("a%d", w.id())
	marked, why := convert(p, attempt)
	if p.at != "" {
		p.at = "settling"
	}
	w.event("attempt: " + why)
	settle(p, attempt, marked)
}

func haSleep(p *proc) {
	w, b := p.w, p.b
	name := key(b.place, fmt.Sprintf("g-%d", b.lease.lock.Gen))
	for range 4 {
		if _, out := p.put(name, dataT{State: b.db}, always, false); out == done {
			if w.extends(b.db, w.acked) {
				w.acked = b.db
			}
			release(p, "release")
			return
		}
	}
	b.lease = nil // the lock says held; this box, or proof, takes it
}

// convert is steps 2 to 7. It answers the marked lock, if one was sent, and
// where the attempt ended.
func convert(p *proc, attempt string) (*lockT, string) {
	w, b := p.w, p.b
	k := func(n string) string { return key(b.place, n) }

	// 2. Check.
	rec, _, ok := p.rec()
	if !ok || rec.State != "asked" || rec.Blocker || rec.Place != b.place || b.visitor || b.taken {
		return nil, "not asked"
	}

	p.at = "3 mark"
	// 3. Mark the lock: the last renewal, sent once.
	marked := b.lease.lock
	marked.Convert, marked.Exp, marked.At = attempt, w.now+ttl, w.id()
	sent := w.now
	live := func() bool { return !b.visitor && w.now < sent+budget }
	etag, out := p.put(k("lock"), marked, match(b.lease.etag), !w.on("mark-may-repeat"))
	if out == unknown && w.on("mark-unconfirmed") {
		etag, out = fmt.Sprintf("%#v", marked), done
	}
	if out != done {
		return &marked, "3 mark"
	}

	p.at = "4 claim"
	// 4. Claim the record.
	if !w.on("no-claim") {
		rec, retag, ok := p.rec()
		if !ok || rec.State != "asked" || rec.Blocker || rec.Place != b.place || !live() {
			return &marked, "4 claim"
		}
		rec.State, rec.Attempt = "switching", attempt
		if !p.putRead("record", rec, match(retag)) {
			return &marked, "4 claim"
		}
	}

	p.at = "5 hold"
	// 5. Hold the box's writers, and wait for those under way.
	b.hold = true
	for b.writers > 0 && !w.on("no-hold") {
		if !live() {
			return &marked, "5 hold"
		}
		p.yield()
	}

	p.at = "6 copy"
	// 6. Copy the database, then publish the files.
	if !w.tables[b.db] && !w.on("tables-unchecked") || !live() {
		return &marked, "6 copy"
	}
	if !p.putRead(k("c-"+attempt), dataT{State: b.db, Only: true}, absent) || !live() {
		return &marked, "6 copy"
	}
	p.at = "6 files"
	m := manifestT{Attempt: attempt, Files: b.files, Env: b.env, Secret: b.secret, Sched: b.sched}
	man, found, ok := p.get(k("manifest"))
	if !ok {
		return &marked, "6 files"
	}
	c := absent
	if found {
		old := man.body.(manifestT)
		c = match(man.etag)
		m.LockGen = old.LockGen
		if (old.Secret != b.secret || old.Env != b.env) && !w.on("secrets-unchecked") {
			return &marked, "6 secrets differ"
		}
	} else if b.secret && !w.on("secrets-unchecked") {
		return &marked, "6 secrets differ"
	}
	if w.on("publish-unconditional") {
		c = always
	}
	if !p.putRead(k("manifest"), m, c) || !live() {
		return &marked, "6 files"
	}

	p.at = "7 switch"
	// 7. Switch: sent once, on the exact lock of step 3.
	marker := lockT{Kind: "marker", Clean: true, Base: attempt, BaseSum: m.sum()}
	sc := match(etag)
	if w.on("switch-unconditional") {
		sc = always
	}
	if _, out := p.put(k("lock"), marker, sc, true); out != done {
		return &marked, "7 switch"
	}
	return &marked, "switched"
}

// settle is §5: the lock says how it ended, and whatever ordinary lock this
// box still has is deleted on its exact version. With no answer it stops; the
// lock expires, and any box's pass settles the record.
func settle(p *proc, attempt string, marked *lockT) {
	w, b := p.w, p.b
	own := b.lease.lock
	for range 4 {
		l, etag, found, ok := p.lock(b.place)
		if !ok {
			continue
		}
		if found && (l == own || marked != nil && l == *marked) {
			c := match(etag)
			if w.on("settle-unconditional") {
				c = always
			}
			if _, out := p.put(key(b.place, "lock"), nil, c, false); out != done {
				continue
			}
		}
		b.lease = nil
		if marked == nil {
			return
		}
		resolve(p)
		if rec, _, ok := p.rec(); ok && rec.Attempt != attempt {
			b.hold = false
		} else {
			w.spawn(b, "recovers", recovers)
		}
		return
	}
	b.lease = nil
	if b.hold {
		w.spawn(b, "recovers", recovers)
	}
}

// resolve is any box's normal pass over a record that says switching.
func resolve(p *proc) {
	w, b := p.w, p.b
	rec, retag, ok := p.rec()
	if !ok || rec.State != "switching" || rec.Place != b.place {
		return
	}
	l, etag, found, ok := p.lock(b.place)
	if !ok {
		return
	}
	switch {
	case found && l.ha():
		rec.HA, rec.State, rec.Attempt = true, "", ""
	case found && l.Convert == rec.Attempt && l.Exp > w.now && !w.on("resolve-live-lock"):
		return
	case found && l.Convert == rec.Attempt && l.Exp <= w.now:
		p.put(key(b.place, "lock"), nil, match(etag), false)
		return
	default:
		rec.State, rec.Attempt = "asked", ""
	}
	p.put("record", rec, match(retag), false)
}
