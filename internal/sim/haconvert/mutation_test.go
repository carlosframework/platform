package haconvert

import (
	"os"
	"sync"
	"testing"
)

// mutations each break one rule of the design, and the sweep must notice.
// Three rules are not here. A visitor ending the attempt (§5) is about their
// wait, not about safety. A region move refused while switching (§6) is a
// second line, since the move takes the instance's lock; the changes that
// don't take it are block-while-switching. Four more are too rare for a sweep
// and have tests of their own below. The first start's check of the manifest is a second
// line: nothing gets past the lease rule for it to find, so it is broken
// together with that rule.
//
// The rare ones take tens of thousands of seeds, and run when HACONV_SEEDS is
// set.
var rare = map[string]bool{"mark-unconfirmed": true, "base-dropped-by-owed": true}

var mutations = []struct{ name, rule string }{
	{"mark-unconfirmed", "R1: the switch is sent only after the store confirmed the mark"},
	{"switch-unconditional", "R1: the switch is conditional on the marked lock"},
	{"no-claim", "§4 step 4: the record is claimed"},
	{"old-record-writer", "§6: the floor is checked before any record write"},
	{"no-hold", "§4 step 5: the box's writers are held"},
	{"tables-unchecked", "§4 step 6: the copy passes the check an HA start runs"},
	{"secrets-unchecked", "§4 step 6: the box has every stored secret"},
	{"publish-unconditional", "§4 step 6: the files are published on the manifest that was read"},
	{"secrets-without-lease+manifest-unchecked", "R2: the manifest matches the attempt and the digest"},
	{"secrets-without-lease", "§4: an ordinary secrets publication needs an ordinary lease"},
	{"base-over-head", "§4: a valid head.json wins"},
	{"base-dropped-by-take", "§4: every lock before head.json carries carlos_base"},
	{"base-dropped-by-takeover", "§4: a take on proof carries carlos_base"},
	{"base-dropped-by-adoption", "§4: a box taking its own lock back carries carlos_base"},
	{"base-dropped-by-owed", "§4: an owed marker carries carlos_base"},
	{"base-dropped-by-unused-take", "§4: the marker of a take in doubt carries carlos_base"},
	{"base-dropped-by-duty", "§4: a take that only releases carries carlos_base"},
	{"stateless-refused", "§6: an HA instance runs a stateless build too, under its lock"},
	{"stateless-on-stale-row", "§6: a start beside the lock has read the record itself"},
	{"block-while-switching", "§6: a new blocker is refused while switching"},
	{"snapshot-unrecorded", "§4: the head says its generation began as a copied snapshot"},
	{"base-dropped-by-renewal", "§4: a renewal carries carlos_base"},
	{"base-dropped-by-failed-start", "§4: a failed start's marker carries carlos_base"},
	{"settle-unconditional", "§5: the marked lock is deleted on its exact version"},
	{"resolve-live-lock", "§5: an unexpired marked lock is left alone"},
	{"never-resolved", "§5: any box settles a record that says switching"},
	{"collect-ignores-lock", "§4: the copy a lock names is kept"},
}

func TestMutations(t *testing.T) {
	n := seeds(3000) * 10
	var wg sync.WaitGroup
	slots := make(chan struct{}, 2)
	for _, m := range mutations {
		if rare[m.name] && os.Getenv("HACONV_SEEDS") == "" {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			failed, _ := sweep(n, m.name, true)
			if len(failed) == 0 {
				t.Errorf("%-42s NOT CAUGHT in %d seeds: %s", m.name, n, m.rule)
				return
			}
			t.Logf("%-42s seed %d: %s", m.name, failed[0].seed, failed[0].bad)
		})
	}
	wg.Wait()
}

// TestRepeatedMark is the rule the sweep needs some 70,000 seeds to miss:
// step 3's lock is sent once. Three writes on their way, the lock's own, its
// mark and the switch, bring an attempt back after it was undone and the
// instance ran again.
func TestRepeatedMark(t *testing.T) {
	for _, repeated := range []bool{false, true} {
		w := newWorld(1, "", false)
		lock := key(0, "lock")
		own := lockT{Kind: "ord", Box: 1, Exp: 15, At: 1}
		marked := own
		marked.Convert, marked.At = "a1", 2
		taken := flight{key: lock, body: own, c: absent}
		etag, _ := w.apply(taken)
		mark := flight{key: lock, body: marked, c: match(etag)}
		etag, _ = w.apply(mark)
		change := flight{key: lock, body: lockT{Kind: "marker", Base: "a1"}, c: match(etag)}
		w.apply(flight{key: lock, c: match(etag)}) // the attempt is undone

		w.apply(taken)
		if repeated {
			w.apply(mark)
		}
		w.apply(change)
		if back := w.converted != ""; back != repeated {
			t.Errorf("mark repeated %v: the attempt came back %v", repeated, back)
		}
	}
}

// TestCollectedMark: a switch without an answer can land a day later, as long
// as nothing has taken the marked lock. The copy it names has to be there.
func TestCollectedMark(t *testing.T) {
	for _, m := range []string{"", "collect-ignores-mark"} {
		w := newWorld(1, m, false)
		w.calm = true
		b := w.boxes[0]
		etag, _ := w.apply(flight{key: key(0, "lock"), body: lockT{Kind: "ord", Box: b.id, Convert: "a1", At: 1}})
		w.apply(flight{key: key(0, "c-a1"), body: dataT{State: 0, Only: true}})
		w.now += oldAge + 1
		b.procs = nil
		w.spawn(b, "collect", collect)
		for p := b.procs[0]; !p.over; {
			p.step(true)
		}
		w.apply(flight{key: key(0, "lock"), body: lockT{Kind: "marker", Base: "a1"}, c: match(etag)})
		if _, kept := w.objects[key(0, "c-a1")]; kept != (m == "") {
			t.Errorf("mutation %q: the copy the switch names is kept: %v", m, kept)
		}
	}
}

// TestFloorAndRecord: a writer on an older release stops between its reads
// while the floor goes up, a request is made and an attempt claims the record.
func TestFloorAndRecord(t *testing.T) {
	for _, m := range []string{"", "floor-read-first"} {
		for pause := 1; pause < 5; pause++ {
			w := newWorld(1, m, false)
			w.calm = true
			w.spawn(w.console, "old writer", oldWriter)
			p := w.console.procs[0]
			for range pause {
				p.step(true)
			}
			w.apply(flight{key: "floor", body: 1})
			claimed := recordT{State: "switching", Attempt: "a1"}
			w.apply(flight{key: "record", body: claimed})
			for !p.over {
				p.step(true)
			}
			dropped := w.record() != claimed
			if dropped && m == "" {
				t.Errorf("paused after %d requests, it dropped the claim", pause-1)
			}
			if m != "" && pause == 2 && !dropped {
				t.Error("reading the floor first should drop the claim")
			}
		}
	}
}

// TestDamagedRoot: a late write of a lost run changes the root after the
// switch. The first HA start serves the copy the switch named.
func TestDamagedRoot(t *testing.T) {
	for _, m := range []string{"", "copy-from-root"} {
		w := newWorld(1, m, false)
		w.calm = true
		first := w.newState(-1)
		saved, lost := w.newState(first), w.newState(first)
		w.tables[saved], w.tables[lost] = true, true
		files := manifestT{Attempt: "a1"}
		w.apply(flight{key: "record", body: recordT{State: "switching", Attempt: "a1"}})
		w.apply(flight{key: key(0, "manifest"), body: files})
		w.apply(flight{key: key(0, "c-a1"), body: dataT{State: saved, Only: true}})
		w.apply(flight{key: key(0, "root"), body: dataT{State: saved}})
		w.apply(flight{key: key(0, "lock"), body: lockT{Kind: "marker", Base: "a1", BaseSum: files.sum()}})
		w.truth = saved
		w.apply(flight{key: key(0, "root"), body: dataT{State: lost}})

		b := w.boxes[0]
		b.procs = nil
		w.spawn(b, "start", start)
		for p := b.procs[0]; !p.over; {
			p.step(true)
		}
		if !b.running || (w.bad == "") != (m == "") {
			t.Errorf("mutation %q: running %v, %q", m, b.running, w.bad)
		}
	}
}
