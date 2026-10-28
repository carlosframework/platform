package rollout

// Rootfs apps Plan 3, Group R, R3: the scheduler's half of the release's
// classification. The activator answers a release that ran and failed
// (its unit proven gone) as SwapFailed under overlap and SwapDown under a
// hold; every other release outcome (unproven, cancelled, refused) is an
// abandonment, Executed when the release's unit started. The scheduler
// and the failure book, unchanged, turn those into exactly one record
// (a failure only) and the hold-ran marker (a hold that ran and did not
// pass), and a retried host's allowance is spent only by a release that
// started.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// assertFailureWord fails t unless the status report words host a's
// failure of v2 as want.
func assertFailureWord(t *testing.T, h *harness, want string) {
	t.Helper()
	for _, f := range h.m.Status().Failures {
		if f.Build == "v2" && f.Host == "a" {
			if f.Reason != want {
				t.Fatalf("status words v2's failure %q, want %q", f.Reason, want)
			}
			return
		}
	}
	t.Fatalf("status reports no failure of v2 on a: %+v", h.m.Status().Failures)
}

// releaseRows is the activator's release contract as SwapResults, one row
// per release outcome and mode (TestReleaseSwapResultsAreTheContract
// pins the activator's side).
var releaseRows = []struct {
	name     string
	mode     activator.SwapMode
	res      activator.SwapResult
	record   bool // a failure record is written
	heldDown bool // the hold is held down on the host
	marker   bool // the hold-ran marker is set
}{
	{"overlap, failed", activator.ModeOverlap,
		activator.SwapResult{Outcome: activator.SwapFailed, Reason: "release: " + (&activator.ReleaseError{Build: "v2", Exit: 1}).Error(), Executed: true},
		true, false, false},
	{"overlap, timed out", activator.ModeOverlap,
		activator.SwapResult{Outcome: activator.SwapFailed, Reason: "release timed out: " + (&activator.ReleaseError{Build: "v2", TimedOut: true}).Error(), Executed: true},
		true, false, false},
	{"overlap, unproven", activator.ModeOverlap,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "activator: a release command's unit is not proven stopped", Executed: true},
		false, false, false},
	{"overlap, cancelled after it ran", activator.ModeOverlap,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "swap: the lease was lost", Executed: true},
		false, false, false},
	{"overlap, refused", activator.ModeOverlap,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "swap: another operation is in flight"},
		false, false, false},
	{"overlap, a signal", activator.ModeOverlap,
		activator.SwapResult{Outcome: activator.SwapFailed, Reason: "release: " + (&activator.ReleaseError{Build: "v2", Signal: "9"}).Error(), Executed: true},
		true, false, false},
	// A hold's SwapDown carries the release's reason, as an overlap's
	// SwapFailed does (whole-branch review round 1, P2).
	{"hold, failed", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapDown, Reason: "release: " + (&activator.ReleaseError{Build: "v2", Exit: 1}).Error(), Executed: true},
		true, true, false},
	{"hold, timed out", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapDown, Reason: "release timed out: " + (&activator.ReleaseError{Build: "v2", TimedOut: true, Took: time.Minute}).Error(), Executed: true},
		true, true, false},
	{"hold, a signal", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapDown, Reason: "release: " + (&activator.ReleaseError{Build: "v2", Signal: "9"}).Error(), Executed: true},
		true, true, false},
	{"hold, unproven", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "start a: activator: a release command's unit is not proven stopped", Executed: true},
		false, false, true},
	{"hold, cancelled after it ran", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "start a: swap: the lease was lost", Executed: true},
		false, false, true},
	{"hold, release ran, web refused before its exec", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "start a: write the launch file: no space left on device", Executed: true},
		false, false, true},
	{"hold, cancelled before it ran", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "start a: swap: the lease was lost"},
		false, false, false},
	{"hold, refused", activator.ModeHold,
		activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "start a: rootfs refused"},
		false, false, false},
}

func TestReleaseOutcomesThroughTheScheduler(t *testing.T) {
	for _, tc := range releaseRows {
		t.Run("the book, "+tc.name, func(t *testing.T) {
			// The whole path: the scheduler admits the adoption of v2,
			// hands it to the fake activator, which answers the row.
			h := newHarness(t, "a")
			b, err := OpenFailureBook(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			h.book, h.m.d.Book = b, b
			h.stage("v2")
			res := tc.res
			h.act.mu.Lock()
			h.act.outcome = func(a activator.Attempt) activator.SwapOutcome {
				if a.Build == "v2" {
					return res.Outcome
				}
				return activator.SwapDone
			}
			h.act.executed = func(activator.Attempt, activator.SwapOutcome) bool { return res.Executed }
			h.act.reason, h.act.mode = res.Reason, tc.mode
			h.act.mu.Unlock()
			h.install("v2", "a")
			h.pass()
			waitFor(t, "the adoption", func() bool { calls, _, _ := h.act.snapshot(); return len(calls) >= 1 })
			waitFor(t, "a's slot to free", func() bool { return !h.m.attemptRunning("a") })

			rec, ok := h.book.Lookup("bab", "blog", "v2")
			if ok != tc.record {
				t.Fatalf("failure record %+v, %v; want written %v", rec, ok, tc.record)
			}
			if held := ok && len(rec.HeldDown) == 1 && rec.HeldDown[0] == "a"; held != tc.heldDown {
				t.Fatalf("the record's hold-down %v; want held down %v", rec.HeldDown, tc.heldDown)
			}
			if _, marked := h.book.HoldRanOn("a"); marked != tc.marker {
				t.Fatalf("the hold-ran marker is set %v; want %v", marked, tc.marker)
			}
			if tc.record {
				// Status words the failure as the release's, never as an
				// exit or a failed health check.
				want := status.ReasonRelease
				if strings.HasPrefix(tc.res.Reason, "release timed out") {
					want = status.ReasonReleaseTimeout
				}
				assertFailureWord(t, h, want)
			}
		})
	}
	// A retried host's allowance is spent only by an attempt whose build
	// ran: a release that started counts, abandoned or not; one refused
	// before its unit started gives the allowance back.
	for _, tc := range releaseRows {
		if tc.res.Outcome != activator.SwapAbandoned {
			continue
		}
		t.Run("the retry allowance, "+tc.name, func(t *testing.T) {
			h := newHarness(t, "a")
			s := h.m.scheduler(appKey{"bab", "blog"})
			d := dispatch{ID: Identity{Host: "a", Cause: activator.CauseRetry, Build: "v2"}, SchedRev: 1, Class: classAdopt,
				Cohort: cohortKey("v2", classAdopt), Canary: true, Forced: true}
			s.mu.Lock()
			slot := s.q.slot("a", t0)
			slot.serving, slot.good = "v1", "v1"
			slot.running = &d
			s.q.running++
			s.mu.Unlock()
			s.done(d, tc.res, tc.mode)
			s.mu.Lock()
			rearmed := s.q.hosts["a"].forceBuilds["v2"]
			s.mu.Unlock()
			if rearmed != !tc.res.Executed {
				t.Fatalf("the retry allowance came back %v; want %v (executed %v)", rearmed, !tc.res.Executed, tc.res.Executed)
			}
		})
	}
}

// Astra R3 round 1, P1 1, through the real planner and failure book: a
// rootfs hold first wake whose release passed and whose web was then
// refused before its exec ends as the activator reports it, GenCancelled
// with Executed (w.bootRan counts the release). That leaves the hold-ran
// marker, so a later failure of the build elsewhere in its cohort refuses
// the next wake instead of booting the good build on the build's migrated
// database. Executed false (the bug) would have booted v1.
func TestAPlannedHoldReleaseThenRefusedWebKeepsTheMarker(t *testing.T) {
	for _, tc := range []struct {
		name     string
		executed bool
	}{
		{"the release ran (the activator's report)", true},
		{"nothing ran (control)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, "a")
			r := h.rows.get("a")
			r.Runtime = registry.RuntimeRootfsV1
			h.rows.put(r)
			h.mu.Lock()
			h.demands["v2"] = "hold"
			h.mu.Unlock()
			h.onDisk()
			h.stage("v2")
			h.install("v2", "a")
			h.wakeHost("a")
			row := h.rows.get("a")
			p := h.m.Plan(context.Background(), row)
			if !p.FirstWake || p.Boot.Version != "v2" || p.Mode != activator.ModeHold {
				t.Fatalf("plan %+v: want a hold first wake of v2", p)
			}
			h.m.OnGen(activator.GenEvent{Kind: activator.GenCancelled, Route: row, Mode: p.Mode, FirstWake: true, At: h.clock(),
				Executed: tc.executed, Token: p.Token, ConfigRev: p.ConfigRev,
				Gen: activator.Gen{Build: p.Boot.Version, StagedPath: p.Boot.StagedPath, Digest: p.Boot.Digest, Demand: p.Boot.Demand}})
			mark, marked := h.book.HoldRanOn("a")
			if marked != tc.executed || (marked && mark.Build != "v2") {
				t.Fatalf("hold-ran marker %+v, %v; want set %v", mark, marked, tc.executed)
			}
			// A later failure of v2 elsewhere in its cohort.
			h.book.Record(FailureRecord{Account: "bab", App: "blog", Build: "v2", Host: "x", At: h.clock()})
			h.advance(time.Second)
			h.wakeHost("a")
			next := h.m.Plan(context.Background(), h.rows.get("a"))
			if tc.executed {
				if next.Refuse == "" || next.Boot.Version == "v1" {
					t.Fatalf("after a hold's release ran: plan %+v; want the wake refused, never the good build", next)
				}
				return
			}
			if next.Boot.Version != "v1" {
				t.Fatalf("control: plan %+v; want the good build v1", next)
			}
		})
	}
}

// Whole-branch review round 1, P2, the planned wake's half: a first wake
// whose release failed reports the failure with the release's reason
// (activator spawnPlannedRelease, releaseFailureReason), and status words
// it as the release's, whether the good build fell back or nothing did.
func TestAPlannedWakeReleaseFailureIsWordedAsTheRelease(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   activator.GenEventKind
		reason string
		want   string
	}{
		{"failed, an exit", activator.GenFailed, "release: " + (&activator.ReleaseError{Build: "v2", Exit: 1}).Error(), status.ReasonRelease},
		{"failed, a signal", activator.GenFailed, "release: " + (&activator.ReleaseError{Build: "v2", Signal: "9"}).Error(), status.ReasonRelease},
		{"failed, timed out", activator.GenFailed, "release timed out: " + (&activator.ReleaseError{Build: "v2", TimedOut: true, Took: time.Minute}).Error(), status.ReasonReleaseTimeout},
		{"fell back, an exit", activator.GenFellBack, "release: " + (&activator.ReleaseError{Build: "v2", Exit: 1}).Error(), status.ReasonRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, "a")
			r := h.rows.get("a")
			r.Runtime = registry.RuntimeRootfsV1
			h.rows.put(r)
			h.onDisk()
			h.stage("v2")
			h.install("v2", "a")
			h.wakeHost("a")
			row := h.rows.get("a")
			p := h.m.Plan(context.Background(), row)
			if !p.FirstWake || p.Boot.Version != "v2" {
				t.Fatalf("plan %+v: want a first wake of v2", p)
			}
			ev := activator.GenEvent{Kind: tc.kind, Route: row, Mode: p.Mode, FirstWake: true, At: h.clock(),
				Failed: p.Boot, Reason: tc.reason, Token: p.Token, ConfigRev: p.ConfigRev, FailedUnder: p.FailedUnder}
			if tc.kind == activator.GenFellBack {
				ev.Gen = activator.Gen{Build: "v1"}
			}
			h.m.OnGen(ev)
			assertFailureWord(t, h, tc.want)
		})
	}
}
