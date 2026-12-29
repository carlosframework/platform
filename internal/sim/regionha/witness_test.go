package regionha

import (
	"bytes"
	"crypto/sha256"
	"fmt"

	"github.com/carlosframework/platform/internal/edge"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxchoice"

	"github.com/carlosframework/platform/internal/hafresh"
)

// Witness scenarios for the region HA model.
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
	{"sidecar-stamp-ignored", "sidecar-stamp-ignored", "I6", "stamped-synced-timer-after-termination", func(t *testing.T, w *world) { dutySidecarRecoveryWitness(w, 7) }},
	{"sidecar-ignores-served-pools", "sidecar-ignores-served-pools", "I6", "never-woken-hapair-excludes-shared-raw-winner", func(t *testing.T, w *world) { dutySidecarPoolWitness(w, 7) }},
	{"legacy-sidecar-counted-covered", "legacy-sidecar-counted-covered", "I6", "legacy-blocks-only-its-departure", func(t *testing.T, w *world) { dutyLegacySidecarWitness(w, 7) }},
	{"start-before-client", "start-before-client", "I6", "production boundary", func(t *testing.T, w *world) { dutyStartupWitness(t, w) }},
	{"started-waits-for-inventory", "started-waits-for-inventory", "I6", "production boundary", func(t *testing.T, w *world) { dutyInventoryStartupWitness(t, w) }},
	{"ack-with-dead-releaser", "ack-with-dead-releaser", "I6", "production boundary", func(t *testing.T, w *world) { dutyRescanWitness(w) }},
	{"superseded-without-bound-successor", "superseded-without-bound-successor", "I6", "production boundary", func(t *testing.T, w *world) { dutySuccessorWitness(w) }},
	{"reuse-staged-rows-without-manifest-digest", "reuse-staged-rows-without-manifest-digest", "I6", "production boundary", func(t *testing.T, w *world) { dutyManifestWitness(w) }},
	{"null-is-home", "null-is-home", "I6", "production boundary", func(t *testing.T, w *world) { dutyNullWitness(w) }},
	{"proof-cache-per-host", "proof-cache-per-host", "I6", "production boundary", func(t *testing.T, w *world) { dutyProofCacheWitness(t, w, "proof-cache-per-host") }},
	{"proof-absence-not-cached", "proof-absence-not-cached", "I6", "production boundary", func(t *testing.T, w *world) { dutyProofCacheWitness(t, w, "proof-absence-not-cached") }},
	{"proof-positive-not-cached", "proof-positive-not-cached", "I6", "production boundary", func(t *testing.T, w *world) { dutyProofCacheWitness(t, w, "proof-positive-not-cached") }},
	{"ignore-termination-event", "ignore-termination-event", "I6", "event enrollment", func(t *testing.T, w *world) { runDutyScenario(w, "event", 7) }},
	{"skip-departure-scan", "skip-departure-scan", "I6", "held", func(t *testing.T, w *world) { runDutyScenario(w, "held", 7) }},
	{"scan-owners-not-releasers", "scan-owners-not-releasers", "I6", "released", func(t *testing.T, w *world) { runDutyScenario(w, "released", 7) }},
	{"delete-before-import", "delete-before-import", "I6", "held", func(t *testing.T, w *world) { runDutyScenario(w, "held", 7) }},
	{"ack-before-import", "ack-before-import", "I6", "held", func(t *testing.T, w *world) { runDutyScenario(w, "held", 7) }},
	{"skip-age-on-unchanged-index", "skip-age-on-unchanged-index", "I6", "lost-event", func(t *testing.T, w *world) { runDutyScenario(w, "lost-event", 7) }},
	{"replay-overwrites-delivered-timer", "replay-overwrites-delivered-timer", "I6", "duplicate-import", func(t *testing.T, w *world) { runDutyScenario(w, "duplicate-import", 7) }},
	{"duty-ignores-owner", "duty-ignores-owner", "I6", "owner", func(t *testing.T, w *world) { runDutyScenario(w, "owner", 7) }},
	{"take-before-expiry", "take-before-expiry", "I6", "early", func(t *testing.T, w *world) { runDutyScenario(w, "early", 7) }},
	{"complete-import-without-marker", "complete-import-without-marker", "I6", "released", func(t *testing.T, w *world) { runDutyScenario(w, "released", 7) }},
	{"marker-keeps-dead-releaser", "marker-keeps-dead-releaser", "I6", "released", func(t *testing.T, w *world) { runDutyScenario(w, "released", 7) }},
	{"release-412-is-adopted", "release-412-is-adopted", "I6", "released", func(t *testing.T, w *world) { runDutyScenario(w, "released", 7) }},
	{"sidecar-absence-means-covered", "sidecar-absence-means-covered", "I6", "coverage", func(t *testing.T, w *world) { runDutyScenario(w, "coverage", 7) }},
	{"missing-edges-is-irrelevant", "missing-edges-is-irrelevant", "I6", "missing-edges", func(t *testing.T, w *world) { runDutyScenario(w, "missing-edges", 7) }},
	{"local-progress-overrides-new-lease", "local-progress-overrides-new-lease", "I6", "interim", func(t *testing.T, w *world) { runDutyScenario(w, "interim", 7) }},
	{"delete-denied-is-complete", "delete-denied-is-complete", "I6", "delete-denied", func(t *testing.T, w *world) { runDutyScenario(w, "delete-denied", 7) }},
	{"complete-old-inventory", "complete-old-inventory", "I6", "inventory", func(t *testing.T, w *world) { runDutyScenario(w, "inventory", 7) }},
	{"restamp-stale-recordview", "restamp-stale-recordview", "I6", "inventory", func(t *testing.T, w *world) { runDutyScenario(w, "inventory", 7) }},
	{"proof-needs-live-ec2", "proof-needs-live-ec2", "I6", "future", func(t *testing.T, w *world) { runDutyScenario(w, "future", 7) }},
	{"proof-wrong-lifetime", "proof-wrong-lifetime", "I6", "held", func(t *testing.T, w *world) { runDutyScenario(w, "held", 7) }},
	{"proof-before-expiry", "proof-before-expiry", "I6", "early", func(t *testing.T, w *world) { runDutyScenario(w, "early", 7) }},
	{"proof-authorizes-import", "proof-authorizes-import", "I6", "released", func(t *testing.T, w *world) { runDutyScenario(w, "released", 7) }},
	{"coverage-stops-consumer", "coverage-stops-consumer", "I6", "coverage", func(t *testing.T, w *world) { runDutyScenario(w, "coverage", 7) }},
	{"blocked-departure-starves-peer", "blocked-departure-starves-peer", "I6", "coverage", func(t *testing.T, w *world) { runDutyScenario(w, "coverage", 7) }},
	{"finalizer-counts-as-visitor", "finalizer-counts-as-visitor", "I6", "held", func(t *testing.T, w *world) { runDutyScenario(w, "held", 7) }},
	{"hrw-ignores-pool", "hrw-ignores-pool", "I6", "never-woken hapair", func(t *testing.T, w *world) { dutyPoolWitness(w) }},
	{"placement-ignores-expired-owner", "placement-ignores-expired-owner", "I5", "cold-wake request path", wPlacementExpiredOwner},
	{"placement-ignores-switch", "placement-ignores-switch", "I5", "cold-wake request path", wPlacementSwitch},
	{"placement-ignores-suspect-box", "placement-ignores-suspect-box", "I5", "cold-wake request path", wPlacementSuspect},
	{"placement-refusal-clears-suspect", "placement-refusal-clears-suspect", "I5", "cold-wake request path", wPlacementRefusal},
	{"placement-requires-published-self-host", "placement-requires-published-self-host", "I5", "cold-wake request path", wPlacementNewHost},
	{"placement-drops-negative-on-refusal", "placement-drops-negative-on-refusal", "budget", "cold-wake request path", wPlacementBudget},
	{"placement-ignores-releaser", "placement-ignores-releaser", "H4", "cold-wake request path", wPlacementReleaser},
	{"placement-ignores-room", "placement-ignores-room", "H4", "cold-wake request path", wPlacementRoom},
	{"placement-local-fallback", "placement-local-fallback", "hop", "cold-wake request path", wPlacementLost},
	{"placement-onward-hop", "placement-onward-hop", "hop", "cold-wake request path", wPlacementHop},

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

	// storage generations (generations_test.go), and the two acquire rules
	// restated for a generations lock under fast
	{"expiry-authorizes", "expiry-authorizes", "I1",
		"generations, fast: A hangs past the TTL, alive; B's wake over A's expired generations lock is refused as without fast; taken on expiry, B runs beside the hung box's unit", wGenHangPastTTL},
	{"takeover-before-expiry", "takeover-before-expiry", "I1",
		"generations, fast: A serves, alive; B's wake over A's unexpired generations lock is held, no proof; taken without one, B runs beside A", wGenTakeoverNeedsProof},
	{"gen-new-prefix", "gen-new-prefix", "G1",
		"A is terminated with an upload in flight; B takes at once on the proof (fast) and writes; a take that reuses A's generation writes into it, where A's upload lands", wGenLateWrite},
	{"gen-confined-writer", "gen-confined-writer", "I1g",
		"A is terminated with an upload in flight; B takes at once on the proof (fast), switches and writes; A's upload lands in A's generation, or (unconfined) in B's, which head.json names", wGenLateWrite},
	{"gen-copy", "gen-copy", "I1g",
		"A releases clean; B's take copies A's generation into its own and restores it; a start that refers to A's objects makes B's restore read two generations", wGenCopy},
	{"gen-switch-if-match", "gen-switch-if-match", "G2",
		"A's take pauses before its switch and the agent dies with the switch in flight; the restarted agent takes again (emptiness proof, fast), switches and serves; the late switch gets 412, or, unconditional, moves head.json back under the server", wGenSwitchIfMatch},
	{"gen-switch-412-abandons", "gen-switch-412-abandons", "G2",
		"A dies with its take's switch in flight; the restarted agent's take pauses; the late switch lands first, so the new switch gets 412: it abandons and retries, or (mutated) serves a generation head.json does not name", wGenSwitch412},
	{"gen-files-fence", "gen-files-fence", "I1g",
		"A is terminated with a files snapshot commit in flight; B takes at once on the proof (fast) and serves; A's commit lands after B's fence and fails its condition, or (no fence) lands under the server", wGenFilesFence},
	{"gen-min-txid", "gen-min-txid", "I2g",
		"A releases clean at txid 2 and its file is missing from the listing; B's take is refused and releases with min_txid 2; C over B's settled marker is refused too until the file is listed; without min_txid C starts at txid 1", wGenMinTXID},
	{"gen-held-bound", "gen-held-bound", "I2g",
		"A releases clean at txid 2 and its file is missing from the listing; B's take crashes before its restore, leaving its held lock; B, restarted, takes its own lock on the emptiness proof (fast) and is refused by the bound that lock carries; without it B starts at txid 1", wGenHeldBound},
	{"gen-snapshot-end", "gen-snapshot-end", "E1g",
		"A stores a snapshot at txid 2, uploads only txid 1 and is terminated; B starts at 2, dies before it uploads, and C starts at 2 from B's copy; ended at uploads, B starts at 1", wGenSnapshotEnd},
	{"gen-untrusted-snapshot", "gen-untrusted-snapshot", "E1g",
		"the same A on an older release, whose snapshot can mix two moments: B starts at txid 1, and at 2 if it believes the snapshot", wGenUntrustedSnapshot},
	{"gen-start-floor", "gen-start-floor", "E1g",
		"A on an older release leaves a snapshot at txid 1 and an upload of 2; B copies both and dies; the upload is missing from the listing, and C is refused until it is back; without the floor C starts at 1, on A's snapshot that B's head.json vouches for", wGenStartFloor},
	{"gen-start-evidence", "gen-start-evidence", "E1g",
		"the same with A's snapshot level with its upload: C is refused until the upload is back, and without the rule starts from a snapshot nobody vouches for", wGenStartEvidence},
	{"gen-retire-keeps-history", "gen-retire-keeps-history", "R8",
		"A releases clean and a day passes; B copies A's generation and switches; B's retirement pass keeps its predecessor, or (mutated) deletes the generation head.json names as predecessor and history", wGenRetireHistory},
	{"gen-retire-checks-lease", "gen-retire-checks-lease,gen-retire-below-mine,gen-retire-abandoned-age", "R8",
		"A switches lock 2, then lets go before its retirement pass runs, and B's take copies into g-3 and pauses; A's stale passes (lock 1's and lock 2's) delete a generation head.json names or B builds only with all three guards gone: the lease check, below-mine and the abandoned age each keep it alone", wGenRetireStale},
	{"gen-retire-below-mine", "gen-retire-checks-lease,gen-retire-below-mine,gen-retire-abandoned-age", "R8",
		"the stale retirement pass (as gen-retire-checks-lease)", wGenRetireStale},
	{"gen-retire-abandoned-age", "gen-retire-checks-lease,gen-retire-below-mine,gen-retire-abandoned-age", "R8",
		"the stale retirement pass (as gen-retire-checks-lease)", wGenRetireStale},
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
			if x.rule != "start-before-client" {
				check(t, x, x.needs, true, only != "")
			}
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
		if x.rule == "start-before-client" && os.Getenv("RHASIM_EXECUTABLE_MUTATION") == "" {
			continue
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
	w.advance(ttlTicks + 1) // a replicated unclean marker opens a lease term after its release (rev 6.7)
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
	// The straggler outlives a lease term, so the unsettled marker's own
	// wait (rev 6.7) is not what keeps B out: the held release is.
	r := w.req(A, wakeOpts{FailAfterRepl: true, Straggler: ttlTicks + 5})
	if r != "failed after replication" {
		t.Errorf("setup: %s", r)
	}
	w.advance(ttlTicks + 2)
	r = w.req(B, wakeOpts{})
	expect(t, "failed-wake-before-slice-empty", strings.HasPrefix(r, "refused: held"), "B while A's replacement runs: %s", r)
	w.advance(4)
	v := w.view(sh)
	expect(t, "failed-wake-before-slice-empty", v.Lock.Release != nil && !v.Lock.Release.Clean, "the held release never finished: %s", w.lockString(sh))
	w.advance(ttlTicks + 1)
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

func placementWitness(w *world) (*box, *box) {
	A, B, C := w.abc()
	C.Placement.Published = false
	A.Placement.Free = 300
	B.Placement.Free = 800
	return A, B
}
func wPlacementExpiredOwner(t *testing.T, w *world) {
	A, B := placementWitness(w)
	w.serve(t, A)
	w.crash(A)
	w.restart(A, true)
	w.advance(ttlTicks + 1)
	w.requestPlaced(B, sh, false)
	w.requirePlaced(A, sh)
}
func wPlacementSwitch(t *testing.T, w *world) {
	A, _ := placementWitness(w)
	A.Placement.Enabled = false
	A.Placement.Published = false
	w.requestPlaced(A, sh, false)
	w.requirePlaced(A, sh)
}
func wPlacementSuspect(t *testing.T, w *world) {
	placementFailureWitness(t, w, []string{"dial"})
}
func wPlacementRefusal(t *testing.T, w *world) {
	placementFailureWitness(t, w, []string{"none", "refuse", "hang", "zero", "out-of-view"})
}
func placementFailureWitness(t *testing.T, w *world, modes []string) {
	for _, clean := range []bool{false, true} {
		for _, mode := range modes {
			x := newWitness()
			A, B := placementWitness(x)
			if clean {
				x.serve(t, B)
				x.sleepNow(B, sleepOpts{})
			}
			x.peerWakeFault(B.Self.Ref, mode)
			x.requestPlaced(A, sh, false)
			if x.holds(sh) {
				x.fail("I5", "failed choice began a wake")
			}
			attempts := A.Placement.Attempts[B.Self.Ref]
			x.requestPlaced(A, sh, false)
			x.requirePlaced(A, sh)
			x.addPlacedHost("other")
			x.requestPlaced(A, "other", false)
			x.requirePlaced(A, "other")
			if A.Placement.Attempts[B.Self.Ref] != attempts {
				x.fail("I5", "suspect reference redialled before ten seconds")
			}
			w.violations = append(w.violations, x.violations...)
			w.trace = append(w.trace, x.trace...)
		}
	}
}
func wPlacementNewHost(t *testing.T, w *world) {
	A, B := placementWitness(w)
	A.Placement.Hosts[sh] = false
	B.Placement.Hosts[sh] = false
	w.requestPlaced(A, sh, false)
	w.requirePlaced(A, sh)
}
func wPlacementBudget(t *testing.T, w *world) {
	A, B := placementWitness(w)
	// Ingress observes a free lock; receiver sees an unconfirmed expired owner.
	A.Placement.BeforeForward = func() {
		w.s3[sh].Lock = w.leaseBody(1, hafresh.OwnerFor(w.boxes[2].Self, 1, true), w.now().Add(-tick))
		w.s3[sh].ETag = w.newETag()
	}
	w.requestPlaced(A, sh, false)
	if A.Placement.FrontReads != 1 || B.Placement.AcquireReads != 1 {
		w.fail("budget", "first refusal reads %d/%d", A.Placement.FrontReads, B.Placement.AcquireReads)
	}
	w.requestPlaced(A, sh, false)
	w.requestPlaced(A, sh, false)
	if A.Placement.FrontReads != 1 || A.Placement.AcquireReads != 2 {
		w.fail("budget", "negative observation lost on refusal: front=%d acquire=%d", A.Placement.FrontReads, A.Placement.AcquireReads)
	}
	w.requestOffset += 10 * time.Second
	w.requestPlaced(A, sh, false)
	if A.Placement.FrontReads != 2 {
		w.fail("budget", "original observation deadline moved")
	}
}
func wPlacementReleaser(t *testing.T, w *world) {
	A, B := placementWitness(w)
	w.serve(t, A)
	w.sleepNow(A, sleepOpts{})
	w.requestPlaced(B, sh, false)
	if A.Entries[sh] == nil {
		w.fail("H4", "eligible releaser lost to roomier peer")
	}
}
func wPlacementRoom(t *testing.T, w *world) {
	A, B := placementWitness(w)
	w.requestPlaced(A, sh, false)
	if B.Entries[sh] == nil {
		w.fail("H4", "free memory did not precede hash")
	}
}
func wPlacementLost(t *testing.T, w *world) {
	A, B := placementWitness(w)
	w.peerWakeFault(B.Self.Ref, "out-of-view")
	w.requestPlaced(A, sh, false)
	if A.Placement.Begins != 0 || w.holds(sh) {
		w.fail("hop", "lost placement fell back locally")
	}
}
func wPlacementHop(t *testing.T, w *world) {
	A, _ := placementWitness(w)
	w.requestPlaced(A, sh, true)
	if A.Placement.Hops != 0 || A.Entries[sh] == nil {
		w.fail("hop", "verified receiver forwarded onward")
	}
}
func TestPlacementPublicOrdering(t *testing.T) {
	w := newWitness()
	A, B := placementWitness(w)
	rt := placedRoute(sh)
	s := w.coldSnapshot(A, sh)
	v := hafresh.View{Absent: true}
	s.Running[B.Self.Ref] = boxchoice.Load{Apps: map[string]int{"bab/shop": 1}}
	d := activator.DecidePlacement(rt, A.Self, &v, s, true, activator.PlacementPeerView{}, w.now())
	if d.Ref != A.Self.Ref {
		t.Fatal("app spread must precede free memory", d)
	}
	s.Running = nil
	s.Serving[0].MemFreeMiB = 149
	d = activator.DecidePlacement(rt, A.Self, &v, s, true, activator.PlacementPeerView{}, w.now())
	if d.Ref != B.Self.Ref {
		t.Fatal("ineligible memory candidate chosen", d)
	}
}

func TestPlacementPublicBoundaries(t *testing.T) {
	w := newWitness()
	A, B := placementWitness(w)
	s := w.coldSnapshot(A, sh)
	v := hafresh.View{Absent: true}
	decide := func(s boxchoice.WakeSnapshot) activator.PlacementDecision {
		return activator.DecidePlacement(placedRoute(sh), A.Self, &v, s, true, activator.PlacementPeerView{}, w.now())
	}
	for _, boundary := range []struct {
		age    time.Duration
		usable bool
	}{{15 * time.Minute, true}, {15*time.Minute + time.Second, false}, {-time.Minute, true}, {-time.Minute - time.Second, false}} {
		s.Serving[1].Generation = w.now().Add(-boundary.age).Format(time.RFC3339)
		d := decide(s)
		if (d.Ref == B.Self.Ref) != boundary.usable {
			t.Fatalf("age %v: %+v", boundary.age, d)
		}
	}
	s = w.coldSnapshot(A, sh)
	s.Serving[0].MemFreeMiB, s.Serving[1].MemFreeMiB = 150, 149
	if d := decide(s); d.Ref != A.Self.Ref {
		t.Fatal("15 percent boundary", d)
	}
	s.Serving[0].DiskFreeMiB = 99
	if d := decide(s); !d.OverCapacity {
		t.Fatal("10 percent disk refusal must page the fallback", d)
	}
	s.Serving[0].DiskFreeMiB = 100
	if d := decide(s); d.Ref != A.Self.Ref || d.OverCapacity {
		t.Fatal("10 percent disk boundary", d)
	}
	s = w.coldSnapshot(A, sh)
	s.Serving[0].MemFreeMiB = s.Serving[1].MemFreeMiB
	ah, bh := sha256.Sum256([]byte(sh+"\x00"+A.Self.Ref)), sha256.Sum256([]byte(sh+"\x00"+B.Self.Ref))
	want := A.Self.Ref
	if bytes.Compare(ah[:], bh[:]) < 0 {
		want = B.Self.Ref
	}
	if d := decide(s); d.Ref != want {
		t.Fatal("greatest SHA-256 must break the memory tie", d, want)
	}
	s.Serving[0], s.Serving[1] = s.Serving[1], s.Serving[0]
	if d := decide(s); d.Ref != want {
		t.Fatal("input order changed choice", d)
	}
}
func TestPlacementEvidenceDeclinesToAcquire(t *testing.T) {
	for _, mode := range []string{"stale-own", "no-own", "no-key", "read-error", "local-route"} {
		t.Run(mode, func(t *testing.T) {
			w := newWitness()
			A, B := placementWitness(w)
			switch mode {
			case "stale-own":
				A.Placement.Generation = w.now().Add(-16 * time.Minute)
			case "no-own":
				A.Placement.Published = false
			case "no-key":
				A.Placement.Key = false
			case "read-error":
				A.Placement.ProbeError = true
			case "local-route":
				A.Placement.Hosts[sh] = false
				B.Placement.Hosts[sh] = false
			}
			w.requestPlaced(A, sh, false)
			w.requirePlaced(A, sh)
			if len(w.violations) > 0 {
				t.Fatal(w.violations)
			}
			if A.Placement.Attempts[B.Self.Ref] != 0 {
				t.Fatal("unusable peer was attempted")
			}
		})
	}
}
func TestPlacementAnswerEpochs(t *testing.T) {
	for _, named := range []bool{false, true} {
		w := newWitness()
		A, B := placementWitness(w)
		p := A.Placement
		p.Observations[sh] = placementObservation{view: hafresh.View{Absent: true}, until: w.now().Add(10 * time.Second), generation: 1}
		p.Peers[B.Self.Ref] = placementPeer{epoch: 2, until: w.now().Add(10 * time.Second)}
		p.Sequence = 2
		answer := edge.ForwardResult{Ref: B.Self.Ref, Kind: edge.Placement, Outcome: edge.ForwardDone, Status: 204}
		if named {
			answer.Holder = B.Self.Ref
			answer.Status = 503
		}
		w.notePlaced(A, sh, answer, 1, 2)
		if w.now().Before(p.Peers[B.Self.Ref].until) {
			t.Fatal("successful/holder-naming answer did not clear suspicion")
		}
		failure := edge.ForwardResult{Ref: B.Self.Ref, Kind: edge.Placement, Outcome: edge.ForwardUnreachable, Status: 503}
		w.notePlaced(A, sh, failure, 1, 2)
		if w.now().Before(p.Peers[B.Self.Ref].until) {
			t.Fatal("old failure re-poisoned newer answer")
		}
	}
	// A late failure survives observation expiry, but not local ownership or a known holder.
	for _, newer := range []string{"expired", "awake", "waking", "holder"} {
		w := newWitness()
		A, B := placementWitness(w)
		A.Placement.Peers[B.Self.Ref] = placementPeer{epoch: 1}
		A.Placement.Sequence = 1
		if newer == "awake" {
			w.serve(t, A)
		}
		if newer == "waking" {
			A.Pending[sh] = &pending{}
		}
		if newer == "holder" {
			A.Placement.Observations[sh] = placementObservation{holder: A.Self.Ref, generation: 2}
		}
		w.notePlaced(A, sh, edge.ForwardResult{Ref: B.Self.Ref, Kind: edge.Placement, Outcome: edge.ForwardUnreachable, Status: 503}, 1, 1)
		suspect := w.now().Before(A.Placement.Peers[B.Self.Ref].until)
		if suspect != (newer == "expired") {
			t.Fatalf("%s: suspect=%v", newer, suspect)
		}
	}
}
func TestPlacementExpiredOwnerRequests(t *testing.T) {
	for _, proof := range []bool{true, false} {
		for _, ingress := range []int{0, 1} {
			w := newWitness()
			A, B := placementWitness(w)
			w.serve(t, A)
			w.crash(A)
			w.restart(A, proof)
			w.advance(ttlTicks) // equality is still held
			w.requestPlaced(w.boxes[ingress], sh, false)
			if w.holds(sh) {
				t.Fatal("equality authorized recovery")
			}
			w.advance(1)
			w.requestOffset += 11 * time.Second
			w.requestPlaced(w.boxes[ingress], sh, false)
			if (A.Entries[sh] != nil) != proof || B.Entries[sh] != nil {
				t.Fatalf("proof=%v ingress=%d: %s", proof, ingress, w.boxesState())
			}
		}
	}
	w := newWitness()
	A, B := placementWitness(w)
	w.serve(t, A)
	w.terminate(A)
	w.advance(ttlTicks + 1)
	w.requestPlaced(B, sh, false) // Recovery hint fails against fresh publication.
	if w.holds(sh) {
		t.Fatal("failed recovery request fell back in the same request")
	}
	w.requestPlaced(B, sh, false)
	w.requirePlaced(B, sh)
	if len(w.violations) > 0 {
		t.Fatal(w.violations)
	}
}
func TestPlacementCompetingFoldCAS(t *testing.T) {
	w := newWitness()
	A, B := placementWitness(w)
	w.foldPlacement(A)
	w.foldPlacement(B)
	own := A.Placement.Fold[A.Self.Ref]
	own.Free = 900
	A.Placement.Fold[A.Self.Ref] = own
	av, bv := w.view(sh), w.view(sh)
	da := activator.DecidePlacement(placedRoute(sh), A.Self, &av, w.coldSnapshot(A, sh), true, activator.PlacementPeerView{}, w.now())
	db := activator.DecidePlacement(placedRoute(sh), B.Self, &bv, w.coldSnapshot(B, sh), true, activator.PlacementPeerView{}, w.now())
	if da.Ref != A.Self.Ref || db.Ref != B.Self.Ref {
		t.Fatal("setup needs divergent preferences", da, db)
	}
	if why := w.classify(A, sh, av); why != "" {
		t.Fatal(why)
	}
	if why := w.classify(B, sh, bv); why != "" {
		t.Fatal(why)
	}
	if r := w.wake(A, sh, wakeOpts{}, &pending{View: av}); r != "served" {
		t.Fatal(r)
	}
	if r := w.wake(B, sh, wakeOpts{}, &pending{View: bv}); !strings.HasPrefix(r, "refused: held") {
		t.Fatal("CAS loser failed to reclassify", r)
	}
	w.check()
	if len(w.violations) > 0 {
		t.Fatal(w.violations)
	}
}
