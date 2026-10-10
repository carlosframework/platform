package rollout

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/release"
)

// workerHarness turns the harness's hosts into always-on sidecars.
func workerHarness(t *testing.T, hosts ...string) *harness {
	h := newHarness(t, hosts...)
	for _, host := range hosts {
		r := h.rows.get(host)
		r.Kind, r.Hibernate = "sidecar", false
		h.rows.put(r)
	}
	return h
}

// Spec §7.9: a socketless attempt is ReplaceWorker on the same entry, never
// Swap and never a stop and a wake. It carries the host's good build as its
// fallback.
func TestAWorkerReleaseReplacesOnTheSameEntry(t *testing.T) {
	h := workerHarness(t, "bot")
	h.stage("v2")
	h.install("v2", "bot")
	h.pass()
	waitFor(t, "the good build to move to v2", func() bool { return h.rows.get("bot").GoodVersion == "v2" })
	if calls, _, _ := h.act.snapshot(); len(calls) != 0 {
		t.Fatal("a socketless attempt went through Swap")
	}
	r := h.act.replacements()
	if len(r) != 1 || r[0].a.Build != "v2" || r[0].fallback == nil || r[0].fallback.Version != "v1" {
		t.Fatalf("replacements %+v, want one onto v2 with the good v1 behind it", r)
	}
	if fb := r[0].fallback; fb.Digest != "sha-v1" || fb.StagedPath != release.VersionPath(h.opt, "bab", "v1", "blog") {
		t.Fatalf("fallback %+v, want the good build by its retained identity", fb)
	}
}

func TestAFailedWorkerReleaseFallsBackAndHalts(t *testing.T) {
	h := workerHarness(t, "bot")
	h.stage("v2")
	h.act.mu.Lock()
	h.act.worker = func(a activator.Attempt, fb *release.StagedIdentity) activator.SwapResult {
		return activator.SwapResult{Outcome: activator.SwapFailed, Reason: "exited within 10s of starting"}
	}
	h.act.mu.Unlock()
	h.install("v2", "bot")
	h.pass()
	waitFor(t, "a failure record", func() bool { _, ok := h.book.Lookup("bab", "blog", "v2"); return ok })
	if r := h.rows.get("bot"); r.GoodVersion != "v1" {
		t.Fatalf("good build = %q after a failed worker release", r.GoodVersion)
	}
}

// Spec §8.1 (P5 review finding 7): the fallback's held publication is
// released only after done() has recorded the failure it falls back from.
func TestAWorkerFallbackIsPublishedAfterItsFailureIsRecorded(t *testing.T) {
	h := workerHarness(t, "bot")
	h.stage("v2")
	recorded := make(chan bool, 1)
	h.act.mu.Lock()
	h.act.worker = func(a activator.Attempt, fb *release.StagedIdentity) activator.SwapResult {
		return activator.SwapResult{Outcome: activator.SwapFailed, Reason: "exited within 10s of starting"}
	}
	h.act.onHeldPublish = func(string) {
		_, ok := h.book.Lookup("bab", "blog", "v2")
		select {
		case recorded <- ok:
		default:
		}
	}
	h.act.mu.Unlock()
	h.install("v2", "bot")
	h.pass()
	select {
	case ok := <-recorded:
		if !ok {
			t.Fatal("the fallback's publication was released before v2's failure was recorded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the held publication was never released")
	}
}

// Spec §7.9: a recycle that falls due coalesces with a queued release attempt
// only when the scheduler would admit that attempt now.
func TestARecycleCoalescesOnlyWithAnAdmissibleRelease(t *testing.T) {
	q := awakeQueue(noBlocks, "a", "b")
	releaseAll(q, "v2", "a", "b")
	canary, ok := q.admitOne("a", t0)
	if !ok || !canary.Canary {
		t.Fatalf("admitOne(a) = %+v %v, want a's canary", canary, ok)
	}
	if _, ok := q.admitOne("b", t0); ok {
		t.Fatal("coalesced past swap_concurrency 1 while another worker's canary runs")
	}
	q.finish(canary, activator.SwapDone)
	if d, ok := q.admitOne("b", t0); !ok || d.ID.Build != "v2" {
		t.Fatalf("admitOne(b) = %+v %v after the canary settled", d, ok)
	}
	r := awakeQueue(noBlocks, "c")
	r.wantRestart("c", "r1", t0)
	if _, ok := r.admitOne("c", t0); ok {
		t.Fatal("a restart is not a release attempt; the recycle runs on the serving build")
	}
	h := newHarness(t, "a")
	if h.m.CoalesceRecycle("nobody") {
		t.Fatal("an unknown host coalesced")
	}
}

// Spec §7.9: while an attempt runs for the host, the recycle is skipped:
// that attempt's ReplaceWorker makes the spawn. A crash during its
// observation is the build's to report, never a recycle's to paper over.
func TestARecycleIsSkippedWhileTheHostsAttemptRuns(t *testing.T) {
	h := workerHarness(t, "bot")
	h.stage("v2")
	running := make(chan struct{})
	proceed := make(chan struct{})
	h.act.mu.Lock()
	h.act.worker = func(activator.Attempt, *release.StagedIdentity) activator.SwapResult {
		close(running)
		<-proceed
		return activator.SwapResult{Outcome: activator.SwapDone}
	}
	h.act.mu.Unlock()
	h.install("v2", "bot")
	h.pass()
	select {
	case <-running:
	case <-time.After(5 * time.Second):
		t.Fatal("the attempt never started")
	}
	if !h.m.CoalesceRecycle("bot") {
		t.Fatal("a recycle went ahead while the host's attempt was running")
	}
	close(proceed)
	waitFor(t, "the attempt to finish", func() bool { return h.rows.get("bot").GoodVersion == "v2" })
	if h.m.CoalesceRecycle("bot") {
		t.Fatal("coalesced with nothing queued or running")
	}
}

// Plan 4's contract: CoalesceRecycle is called under the activator's lock,
// so it must never call back into the activator. Here the fake's own lock
// stands in for activator.Service.mu, held across the call: a callback into
// Current, Owns or ReplaceWorker would never return.
func TestCoalesceRecycleNeverCallsTheActivator(t *testing.T) {
	h := workerHarness(t, "bot")
	h.pass() // the host is known to its scheduler
	waitFor(t, "the host's scheduler", func() bool { return h.m.schedulerOf("bot") != nil })
	answered := make(chan bool, 1)
	h.act.mu.Lock()
	go func() { answered <- h.m.CoalesceRecycle("bot") }()
	select {
	case <-answered:
	case <-time.After(2 * time.Second):
		h.act.mu.Unlock()
		t.Fatal("CoalesceRecycle waited on the activator")
	}
	h.act.mu.Unlock()
}
