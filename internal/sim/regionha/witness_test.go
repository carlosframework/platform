package regionha

import (
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hafresh"
)

// Witness scenarios, in the engines model's shape
// (internal/sim/engines/witness_test.go).
//
// The random sweep reaches some interleavings rarely. A witness is one
// fixed, hand-scheduled scenario for one rule: it forces exactly the
// interleaving the rule exists for, and draws nothing from the world's
// RNG. It must hold (no invariant violated) with the rules in place, and
// violate its named invariant when the rule's mutation is applied. Where
// the plan names the witness (Task 14), the note says so.
//
// A witness calls w.check() at each step boundary, as doStep does in the
// sweep; I5 is checked where the scenario ends (checkLiveness).

type witness struct {
	rule  string // the rule it is for
	needs string // the mutation set under which it must violate
	want  string // the invariant the first violation names
	note  string
	run   func(t *testing.T, w *world)
}

var witnesses = []witness{
	{"expiry-authorizes", "expiry-authorizes", "I1",
		"plan: a hang past the TTL, then another box's wake, is refused; taken on expiry, the new box runs beside the hung one", wHangPastTTL},
	{"keep-without-marker", "keep-without-marker", "I2",
		"A releases clean; B wakes, writes and releases clean; A takes B's marker and crashes before its restore, so its stale copy and its own release record are untouched; after a restart, the sweep and expiry, A re-takes its own lease, which carries no marker; trusting the record serves A's old copy", wMarkerlessRecovery},
	{"keep-unclean", "keep-unclean", "I2",
		"plan: a matching but unclean marker restores; the final files publish was incomplete, so keeping serves files S3 does not hold", wUncleanMarkerRestores},
	{"same-box-no-proof", "same-box-no-proof", "I1",
		"the agent crashes, its unit outlives it and the restarted agent's sweep fails; re-taking the expired lease without the proof runs a second unit beside the orphan", wSameBoxNoProof},
	{"marker-before-final", "marker-before-final", "I1",
		"a write not yet uploaded at sleep; a marker before the final sync lets that sync upload after the lease is released", wMarkerBeforeFinal},
	{"cleanup-deletes-lock", "cleanup-deletes-lock", "I5",
		"plan: a late acknowledgement leaves an unclean marker; a delete there strands the host's data behind an absent lock", wLateAckUncleanMarker},
	{"cleanup-deletes-lock", "cleanup-deletes-lock", "I5",
		"r2.1: a failure after replication starts releases through Close, with an unclean marker; a delete strands the replicated data", wFailAfterReplication},
	{"legacy-fallback-on-ha", "legacy-fallback-on-ha", "I1",
		"plan: a lock rewritten between GET and PUT is reclassified; B takes the marker C read, crashes with its unit running, and expires; litestream's AcquireLease takes it", wRewrittenBetweenGetAndPut},
	{"publisher-outlives-release", "publisher-outlives-release", "I1",
		"a snapshot is in flight at sleep; a publisher not joined commits it after the marker", wPublisherOutlivesRelease},
	{"first-wake-ignores-leftovers", "first-wake-ignores-leftovers", "I2",
		"objects under an absent lock; a first wake over them boots fresh while S3 holds another history", wFirstWakeOverLeftovers},
	{"legacy-takes-ha-lock", "legacy-takes-ha-lock", "I1",
		"r3.1: a box with a stale negative index entry wakes the host by the legacy path while its holder hangs past the TTL; the legacy acquire takes the expired HA lock", wLegacyTakesHALock},
	{"obligation-in-memory-only", "obligation-in-memory-only", "I5",
		"plan: a failed marker PUT, then an agent restart, then a retry after expiry, then another box acquires; an obligation kept in memory only is gone after the restart", wFailedMarkerRetried},
	{"recover-without-sweep", "recover-without-sweep", "I1",
		"the agent crashes and its sweep fails; the orphan is between restarts, so the slice reads empty; recovery without the sweep's proof runs beside it once systemd restarts it", wRecoverWithoutSweep},
	{"marker-before-slice-empty", "marker-before-slice-empty", "I1",
		"r3.2: a unit of the host outlives the stop; the release waits for the slice, and a marker before it lets another box run beside the straggler", wStragglerHoldsRelease},
	{"failed-wake-before-slice-empty", "failed-wake-before-slice-empty", "I1",
		"final review F1: a wake fails after replication and a replacement invocation outlives its stop; the release waits for the slice, and an unclean marker before it lets another box run beside the replacement", wFailedWakeStragglerHoldsRelease},
	{"takeover-unconfirmed", "takeover-unconfirmed", "I1",
		"A hangs past the TTL, alive; EC2 shows it running, so B refuses its expired lease; a confirmer that answers terminated lets B run beside the hung box's unit", wTakeoverUnconfirmed},
	{"takeover-before-expiry", "takeover-before-expiry", "I1",
		"A is terminated with a replica upload in flight that lands at TTL - 2; B's wake right after visibility is held; a take before expiry lets A's upload land under B's lease", wTakeoverBeforeExpiry},
	{"no-takeover", "no-takeover", "I5",
		"r2.2: A is terminated while it holds the host, and no request comes until the finalization; a survivor that never takes over leaves the host down", wNoTakeover},
}

// TestWitnesses is the deterministic half of the mutation evidence.
//
// With no mutation it proves every witness's claim in full: the scenario
// holds with every rule in place, holds under every proper subset of its
// mutation set, and under the whole set violates the invariant it names.
//
// Under RHASIM_MUTATE=m (the harness) it runs the witnesses of the rules in
// m; a witness whose set is within m must violate with its named failure.
// RHASIM_WITNESS=rule runs one rule's witnesses with their trace.
func TestWitnesses(t *testing.T) {
	only := os.Getenv("RHASIM_WITNESS")
	if mutated == "" {
		ran := 0
		for _, x := range witnesses {
			if only != "" && x.rule != only {
				continue
			}
			ran++
			check(t, x, "", false, only != "")
			for _, s := range properSubsets(x.needs) {
				check(t, x, s, false, only != "")
			}
			check(t, x, x.needs, true, only != "")
		}
		if only != "" && ran == 0 {
			t.Fatalf("no witness for rule %q", only)
		}
		return
	}
	set := mutationSet(mutated)
	for _, x := range witnesses {
		if only != "" && x.rule != only {
			continue
		}
		if !set[x.rule] {
			continue
		}
		needs := true
		for _, m := range strings.Split(x.needs, ",") {
			needs = needs && set[m]
		}
		if needs {
			check(t, x, mutated, true, only != "")
			continue
		}
		report(t, x, mutated, only != "")
	}
}

// TestWitnessRulesKnown: every witness names a rule in allRules, and every
// rule has a witness, so every mutation is caught deterministically, not
// only by a seed the sweep happens to reach.
func TestWitnessRulesKnown(t *testing.T) {
	known, has := map[string]bool{}, map[string]bool{}
	for _, r := range allRules {
		known[r] = true
	}
	for _, x := range witnesses {
		if !known[x.rule] {
			t.Errorf("witness for unknown rule %q", x.rule)
		}
		for _, m := range strings.Split(x.needs, ",") {
			if !known[m] {
				t.Errorf("witness %s needs unknown rule %q", x.rule, m)
			}
		}
		has[x.rule] = true
	}
	for _, r := range allRules {
		if !has[r] {
			t.Errorf("rule %q has no witness", r)
		}
	}
}

func report(t *testing.T, x witness, m string, trace bool) {
	saved := mutated
	mutated = m
	defer func() { mutated = saved }()
	w := newWitness()
	x.run(t, w)
	tag := "held"
	if len(w.violations) > 0 {
		tag = "violated: " + w.violations[0]
	}
	t.Logf("witness %s under %q (needs %q): %s", x.rule, m, x.needs, tag)
	if trace {
		dump(t, w)
	}
}

// check runs one witness under mutation m and fails the test unless the
// outcome is the stated one: held when no violation is expected, the named
// failure when one is.
func check(t *testing.T, x witness, m string, expectViolation bool, trace bool) {
	saved := mutated
	mutated = m
	defer func() { mutated = saved }()
	w := newWitness()
	x.run(t, w)
	violated := len(w.violations) > 0
	tag := "held"
	if violated {
		tag = "violated: " + w.violations[0]
	}
	t.Logf("witness %s under %q (needs %q): %s", x.rule, m, x.needs, tag)
	switch {
	case expectViolation && !violated:
		t.Errorf("witness %s held under %q, which it must violate", x.rule, m)
		dump(t, w)
	case expectViolation && invariantOf(w.violations[0]) != x.want:
		t.Errorf("witness %s under %q violated, but not its named failure %q", x.rule, m, x.want)
		dump(t, w)
	case !expectViolation && violated:
		t.Errorf("witness %s violated under %q, where it must hold", x.rule, m)
		dump(t, w)
	}
	if trace {
		dump(t, w)
	}
}

func mutationSet(m string) map[string]bool {
	set := map[string]bool{}
	for _, x := range strings.Split(m, ",") {
		if x != "" {
			set[x] = true
		}
	}
	return set
}

// properSubsets: every non-empty proper subset of a comma-separated set.
func properSubsets(needs string) []string {
	xs := strings.Split(needs, ",")
	var out []string
	for mask := 1; mask < (1<<len(xs))-1; mask++ {
		var sub []string
		for i, x := range xs {
			if mask&(1<<i) != 0 {
				sub = append(sub, x)
			}
		}
		out = append(out, strings.Join(sub, ","))
	}
	return out
}

func dump(t *testing.T, w *world) {
	for _, line := range w.trace {
		t.Log(line)
	}
	t.Logf("state: %s", w.boxesState())
}

func (w *world) boxesState() string {
	var out []string
	for _, b := range w.boxes {
		var hs []string
		for _, h := range w.hosts {
			n := 0
			for _, u := range b.Units[h] {
				if u.Running {
					n++
				}
			}
			hs = append(hs, fmt.Sprintf("%s{awake %v units %d owed %v}", h, b.Entries[h] != nil, n, b.Owed[h] != nil))
		}
		out = append(out, fmt.Sprintf("box%d(%s pid %d swept %v %s)", b.ID, b.Agent, b.PID, b.Swept, strings.Join(hs, " ")))
	}
	for _, h := range w.hosts {
		out = append(out, h+": "+w.lockString(h))
	}
	return strings.Join(out, "; ")
}

// ---- the witness world ----

const sh = "shop"

// newWitness is three nested boxes (A, B, C), one born-HA host, no stale
// index entries, every lock absent and every prefix empty. It never draws
// from its RNG.
func newWitness() *world {
	w := newWorldN(1, rand.New(rand.NewSource(1)), 3, []string{sh})
	w.scripted = true
	return w
}

func (w *world) abc() (*box, *box, *box) { return w.boxes[0], w.boxes[1], w.boxes[2] }

// req is a request's wake of the host at b, then the step boundary.
func (w *world) req(b *box, o wakeOpts) string {
	r := w.wake(b, sh, o, nil)
	w.logf("box%d: wake: %s", b.ID, r)
	w.check()
	return r
}

// serve is a wake that must serve: a witness's setup.
func (w *world) serve(t *testing.T, b *box) {
	if r := w.req(b, wakeOpts{}); r != "served" {
		t.Errorf("setup: box%d's wake: %s", b.ID, r)
	}
}

func (w *world) write(b *box, filesToo bool)  { w.tenantWrite(b, sh, filesToo); w.check() }
func (w *world) syncNow(b *box, ckpt bool)    { w.sync(b, sh, ckpt); w.check() }
func (w *world) sleepNow(b *box, o sleepOpts) { w.sleep(b, sh, o); w.check() }

// expect is an assertion about the rule's own behaviour: it applies only
// while that rule is in place (under its mutation the witness is meant to
// go wrong).
func expect(t *testing.T, rule string, ok bool, format string, args ...any) {
	if on(rule) && !ok {
		t.Errorf(rule+": "+format, args...)
	}
}

func wHangPastTTL(t *testing.T, w *world) {
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.hang(A, ttlTicks+3)
	w.advance(ttlTicks + 1)
	r := w.req(B, wakeOpts{})
	expect(t, "expiry-authorizes", r == "refused: "+hafresh.ReasonOtherExpired, "B's wake over A's expired lease: %s", r)
	w.advance(3) // A resumes: it syncs, and renews
}

func wMarkerlessRecovery(t *testing.T, w *world) {
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, true)
	w.sleepNow(A, sleepOpts{})
	w.serve(t, B)
	w.write(B, false)
	w.syncNow(B, true)
	w.sleepNow(B, sleepOpts{})
	if r := w.req(A, wakeOpts{CrashBeforeRestore: true}); r != "crashed before restore" {
		t.Errorf("setup: %s", r)
	}
	w.restart(A, true)
	w.check()
	w.advance(ttlTicks + 1)
	v := w.view(sh)
	if v.Lock.Release != nil {
		t.Errorf("setup: the lock carries a marker: %s", w.lockString(sh))
	}
	restored := w.events["restored"]
	r := w.req(A, wakeOpts{})
	if !strings.HasPrefix(r, "served") || w.events["same-box-retake"] != 1 {
		t.Errorf("setup: A's recovery of its own lease: %s", r)
	}
	expect(t, "keep-without-marker", w.events["restored"] == restored+1, "A, re-taking its own markerless lease, did not restore")
}

func wUncleanMarkerRestores(t *testing.T, w *world) {
	A, _, _ := w.abc()
	w.serve(t, A)
	w.write(A, true)
	w.syncNow(A, true)
	w.sleepNow(A, sleepOpts{FinalIncomplete: true})
	v := w.view(sh)
	expect(t, "keep-unclean", v.Lock.Release != nil && !v.Lock.Release.Clean, "the release left %s, not an unclean marker", w.lockString(sh))
	restored := w.events["restored"]
	w.req(A, wakeOpts{})
	expect(t, "keep-unclean", w.events["restored"] == restored+1, "A, under its own unclean marker, did not restore")
}

func wSameBoxNoProof(t *testing.T, w *world) {
	A, _, _ := w.abc()
	w.serve(t, A)
	w.crash(A)
	w.restart(A, false)
	w.check()
	w.advance(ttlTicks + 1)
	r := w.req(A, wakeOpts{})
	expect(t, "same-box-no-proof", r == "refused: "+hafresh.ReasonSameBoxUnsure, "A's own expired lease, unproven: %s", r)
}

func wMarkerBeforeFinal(t *testing.T, w *world) {
	A, _, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.sleepNow(A, sleepOpts{})
	v := w.view(sh)
	expect(t, "marker-before-final", v.Lock.Release != nil && v.Lock.Release.Clean && v.Lock.Release.TXID == w.s3[sh].MaxTXID,
		"the clean marker does not name the final position: %s, head %d", w.lockString(sh), w.s3[sh].MaxTXID)
}

func wLateAckUncleanMarker(t *testing.T, w *world) {
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, true)
	w.syncNow(A, false)
	w.sleepNow(A, sleepOpts{})
	w.req(B, wakeOpts{LateAck: true})
	v := w.view(sh)
	expect(t, "cleanup-deletes-lock", v.Lock.Release != nil && !v.Lock.Release.Clean && v.Lock.Release.Box == B.Self.Ref,
		"a late acknowledgement left %s, not B's unclean marker", w.lockString(sh))
	w.checkLiveness()
}

func wFailAfterReplication(t *testing.T, w *world) {
	A, _, _ := w.abc()
	r := w.req(A, wakeOpts{FailAfterRepl: true})
	if r != "failed after replication" {
		t.Errorf("setup: %s", r)
	}
	v := w.view(sh)
	expect(t, "cleanup-deletes-lock", v.Lock.Release != nil && !v.Lock.Release.Clean, "Close left %s, not an unclean marker", w.lockString(sh))
	w.checkLiveness()
}

func wRewrittenBetweenGetAndPut(t *testing.T, w *world) {
	A, B, C := w.abc()
	w.serve(t, A)
	w.sleepNow(A, sleepOpts{})
	v := w.view(sh)
	if why := w.classify(C, sh, v); why != "" {
		t.Errorf("setup: C classifies the marker: %s", why)
	}
	C.Pending[sh] = &pending{View: v, At: w.step}
	w.serve(t, B) // the lock is rewritten under C's read
	w.crash(B)    // B's unit outlives its agent
	w.check()
	w.advance(ttlTicks + 1)
	pd := C.Pending[sh]
	delete(C.Pending, sh)
	reclassified := w.events["reclassified"]
	r := w.wake(C, sh, wakeOpts{}, pd)
	w.check()
	expect(t, "legacy-fallback-on-ha", w.events["reclassified"] == reclassified+1 && r == "refused: "+hafresh.ReasonOtherExpired,
		"C's PUT over a lock rewritten since its GET: %s", r)
}

func wPublisherOutlivesRelease(t *testing.T, w *world) {
	A, _, _ := w.abc()
	w.serve(t, A)
	w.write(A, true)
	w.startSnapshot(A, sh, 2)
	w.sleepNow(A, sleepOpts{})
	w.advance(2)
	expect(t, "publisher-outlives-release", len(A.Strays) == 0 && w.s3[sh].Files == A.Local[sh].Files,
		"the manifest holds %+v, the released tree %+v", w.s3[sh].Files, A.Local[sh].Files)
}

func wFirstWakeOverLeftovers(t *testing.T, w *world) {
	A, _, _ := w.abc()
	w.plant(sh)
	r := w.req(A, wakeOpts{})
	expect(t, "first-wake-ignores-leftovers", r == "refused: leftover data", "a first wake over leftovers: %s", r)
}

func wLegacyTakesHALock(t *testing.T, w *world) {
	A, B, _ := w.abc()
	B.StaleNeg[sh] = true
	w.serve(t, A)
	w.hang(A, ttlTicks+3)
	w.advance(ttlTicks + 1)
	r := w.req(B, wakeOpts{})
	expect(t, "legacy-takes-ha-lock", !B.StaleNeg[sh] && r == "refused: "+hafresh.ReasonOtherExpired,
		"B's stale index over an HA lock: %s (still stale %v)", r, B.StaleNeg[sh])
	w.advance(3)
}

func wFailedMarkerRetried(t *testing.T, w *world) {
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, true)
	w.sleepNow(A, sleepOpts{MarkerFails: true})
	w.crash(A)
	w.restart(A, true)
	w.check()
	w.advance(ttlTicks + 1)
	if ob := A.Owed[sh]; ob != nil {
		w.retryObligation(A, ob, false) // the sweep's retry, after expiry
		w.check()
	}
	r := w.req(B, wakeOpts{})
	expect(t, "obligation-in-memory-only", r == "served", "B after the owed marker's retry: %s", r)
	w.checkLiveness()
}

func wRecoverWithoutSweep(t *testing.T, w *world) {
	A, _, _ := w.abc()
	w.serve(t, A)
	w.crash(A)
	for _, u := range A.Units[sh] {
		u.Running, u.BackAt = false, 1<<30 // between restarts: the slice reads empty
	}
	w.restart(A, false)
	w.check()
	w.advance(ttlTicks + 1)
	r := w.req(A, wakeOpts{})
	expect(t, "recover-without-sweep", r == "refused: "+hafresh.ReasonSameBoxUnsure, "A's recovery without its sweep: %s", r)
	for _, u := range A.Units[sh] {
		if u.Orphan && !u.Running {
			u.Running = true // systemd restarts the orphan
			w.logf("box%d: %s: systemd restarts the orphan unit", A.ID, sh)
		}
	}
	w.check()
}

func wStragglerHoldsRelease(t *testing.T, w *world) {
	A, B, _ := w.abc()
	w.serve(t, A)
	w.sleepNow(A, sleepOpts{Straggler: 5})
	r := w.req(B, wakeOpts{})
	expect(t, "marker-before-slice-empty", strings.HasPrefix(r, "refused: held"), "B while A's straggler runs: %s", r)
	w.advance(6)
	expect(t, "marker-before-slice-empty", w.view(sh).Lock.Release != nil, "the held release never finished: %s", w.lockString(sh))
}

func wFailedWakeStragglerHoldsRelease(t *testing.T, w *world) {
	A, B, _ := w.abc()
	r := w.req(A, wakeOpts{FailAfterRepl: true, Straggler: 5})
	if r != "failed after replication" {
		t.Errorf("setup: %s", r)
	}
	r = w.req(B, wakeOpts{})
	expect(t, "failed-wake-before-slice-empty", strings.HasPrefix(r, "refused: held"), "B while A's replacement runs: %s", r)
	w.advance(6)
	v := w.view(sh)
	expect(t, "failed-wake-before-slice-empty", v.Lock.Release != nil && !v.Lock.Release.Clean, "the held release never finished: %s", w.lockString(sh))
	w.checkLiveness()
}

func wTakeoverUnconfirmed(t *testing.T, w *world) {
	A, B, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.hang(A, ttlTicks+3)
	w.advance(ttlTicks + 1)
	r := w.req(B, wakeOpts{})
	expect(t, "takeover-unconfirmed", r == "refused: "+hafresh.ReasonOtherExpired, "B's wake over the hung A's expired lease: %s", r)
	w.advance(3) // A resumes and renews
}

func wTakeoverBeforeExpiry(t *testing.T, w *world) {
	A, B, _ := w.abc()
	w.serve(t, A) // the lease's last renewal: this step
	w.write(A, false)
	w.lateUpload(A, sh, true, w.step+ttlTicks-2)
	w.terminate(A)
	w.check()
	w.advance(w.visibleAt[A.Self.IID] - w.step)
	r := w.req(B, wakeOpts{})
	expect(t, "takeover-before-expiry", strings.HasPrefix(r, "refused: held"), "B's wake right after visibility, before expiry: %s", r)
	w.advance(ttlTicks + 1 - w.step) // A's upload lands; the lease expires
	if on("takeover-before-expiry") {
		r = w.req(B, wakeOpts{})
		expect(t, "takeover-before-expiry", r == "served" && w.events["takeover"] == 1, "B's wake after expiry: %s", r)
	}
}

func wNoTakeover(t *testing.T, w *world) {
	A, _, _ := w.abc()
	w.serve(t, A)
	w.write(A, false)
	w.syncNow(A, false)
	w.terminate(A)
	w.check()
	w.final()
	expect(t, "no-takeover", w.events["takeover"] == 1, "no survivor took the terminated A's host: %s", w.lockString(sh))
}

// TestKnownGapReusedHostnameLegacyWake documents a known gap, not a rule:
// with hostnames reused (#199's never-reuse rule not in force), a box whose
// lifetime index still holds a negative entry from the name's earlier
// legacy lifetime wakes the re-created born-HA host before any HA lock
// exists. Production's acquireClassified then takes lease.Acquire, which
// creates a legacy lease; the box runs the host by the legacy path and its
// legacy sleep deletes the lock. Every HA box then refuses the host
// (leftover data). The test asserts that outcome: single writer holds (no
// I1, no I2), and the host ends stranded (I5). It runs with every rule in
// place; the sweep runs with ReuseHostnames off.
func TestKnownGapReusedHostnameLegacyWake(t *testing.T) {
	saved := mutated
	mutated = ""
	defer func() { mutated = saved }()
	w := newWitness()
	w.ReuseHostnames = true
	A, B, C := w.abc()
	B.StaleNeg[sh] = true
	if r := w.req(B, wakeOpts{}); r != "legacy served" {
		t.Fatalf("B's wake by its stale index over an absent lock: %s", r)
	}
	if v := w.view(sh); v.HAOn() {
		t.Fatalf("B wrote an HA-format lock: %s", w.lockString(sh))
	}
	for _, x := range []*box{A, C} {
		if r := w.req(x, wakeOpts{}); r != "refused: "+hafresh.ReasonLeftoverLock {
			t.Errorf("box%d while B holds a legacy lease: %s", x.ID, r)
		}
	}
	w.write(B, true)
	w.syncNow(B, true)
	w.sleepNow(B, sleepOpts{})
	if !w.view(sh).Absent {
		t.Fatalf("B's legacy sleep left %s, not an absent lock", w.lockString(sh))
	}
	for _, x := range []*box{A, C} {
		if r := w.req(x, wakeOpts{}); r != "refused: leftover data" {
			t.Errorf("box%d after B's legacy sleep: %s", x.ID, r)
		}
	}
	w.checkLiveness()
	if len(w.violations) != 1 || invariantOf(w.violations[0]) != "I5" {
		dump(t, w)
		t.Fatalf("want exactly the stranded host (I5), got %v", w.violations)
	}
	t.Logf("known gap, as asserted: %s", w.violations[0])

	// The same sequence with hostnames never reused: the stale entry is
	// not consulted while no lock exists, and B takes the HA path.
	w = newWitness()
	_, B, _ = w.abc()
	B.StaleNeg[sh] = true
	if r := w.req(B, wakeOpts{}); r != "served" || !w.view(sh).HAOn() {
		t.Fatalf("never-reuse: B's wake: %s, lock %s", r, w.lockString(sh))
	}
}
