package rollout

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/status"
)

var markV2 = HoldRan{Account: "bab", App: "blog", Build: "v2"}

// Final review wave 2, N2: decideWake's rule for an instance with a
// hold-ran marker. The good build never boots in place of the installed
// build.
func TestDecideWakeWithAHoldRanMarker(t *testing.T) {
	overlap := DefaultPolicy()
	book := func(recs ...FailureRecord) *FailureBook {
		b := &FailureBook{}
		for _, r := range recs {
			b.Record(r)
		}
		b.MarkHoldRan("a", markV2)
		return b
	}
	sibV2 := FailureRecord{Account: "bab", App: "blog", Build: "v2", Host: "x", At: t0}
	sibV3 := FailureRecord{Account: "bab", App: "blog", Build: "v3", Host: "x", At: t0}

	// The marked build, blocked for the siblings: it boots, hold, no fallback.
	p, err := decideWake(inputs(wakeRoute("v2", "v1"), book(sibV2), overlap))
	if err != nil || p.Refuse != "" || p.Boot.Version != "v2" || !p.FirstWake || p.Fallback != nil || p.Mode != activator.ModeHold {
		t.Fatalf("installed is the marked build: want a hold first wake of v2 with no fallback, got %+v, %v", p, err)
	}
	// Unblocked, and its release allows overlap: still hold, no fallback.
	if p, _ := decideWake(inputs(wakeRoute("v2", "v1"), book(), overlap)); p.Boot.Version != "v2" || p.Fallback != nil || p.Mode != activator.ModeHold {
		t.Fatalf("installed is the marked build, unblocked: want hold with no fallback, got %+v", p)
	}
	// Held down on the instance: the hold-down refusal still comes first.
	down := book(FailureRecord{Account: "bab", App: "blog", Build: "v2", Host: "a", HeldDown: []string{"a"}, At: t0})
	if p, _ := decideWake(inputs(wakeRoute("v2", "v1"), down, overlap)); p.Refuse != HeldDownRefusal("v2") {
		t.Fatalf("marked build held down: want the hold-down refusal, got %+v", p)
	}
	// Another installed build held for the instance: refused, never v1.
	if p, _ := decideWake(inputs(wakeRoute("v3", "v1"), book(sibV3), overlap)); p.Refuse != HeldDownRefusal("v2") || p.Boot.StagedPath != "" {
		t.Fatalf("another held build: want the wake refused in the hold-down words, got %+v", p)
	}
	// Another, unblocked build: a first wake with no fallback, in its own mode.
	if p, _ := decideWake(inputs(wakeRoute("v3", "v1"), book(), overlap)); p.Refuse != "" || p.Boot.Version != "v3" || !p.FirstWake ||
		p.Fallback != nil || p.Mode != activator.ModeOverlap {
		t.Fatalf("another unblocked build: want an overlap first wake of v3 with no fallback, got %+v", p)
	}
	// The good build installed by hand (a rollback): what was installed boots.
	if p, _ := decideWake(inputs(wakeRoute("v1", "v1"), book(), overlap)); p.Boot.Version != "v1" || p.FirstWake || p.Refuse != "" {
		t.Fatalf("the good build installed: want its ordinary wake, got %+v", p)
	}
	// A staging refusal never boots the good build instead.
	in := inputs(wakeRoute("v2", "v1"), book(), overlap)
	in.Demand = func(string, string) (string, string, error) { return "", "", errors.New("digest mismatch") }
	if p, err := decideWake(in); err == nil || p.Refuse == "" || p.Boot.StagedPath != "" {
		t.Fatalf("a staging refusal under the marker: want the wake refused, got %+v, %v", p, err)
	}
	// Another app's marker under the same host name changes nothing.
	other := &FailureBook{}
	other.Record(sibV2)
	other.MarkHoldRan("a", HoldRan{Account: "bab", App: "other", Build: "v2"})
	if p, _ := decideWake(inputs(wakeRoute("v2", "v1"), other, overlap)); p.Boot.Version != "v1" || p.FirstWake {
		t.Fatalf("another app's marker: want the usual recovery onto v1, got %+v", p)
	}
}

// Final review wave 2, N2: a planned wake onto the good build made before
// the marker existed (a recovery for the blocked v2) is refused at its exec
// once the marker stands. The marker comes from a hold first wake whose
// observation was cancelled after it ran. The refusal uses existing words.
func TestAHoldRanMarkerRefusesTheGoodBuildAtTheExec(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "h")
	h.stage("v2")
	h.install("v2", "h")
	h.sleepHost("h")
	h.pass()
	h.book.Record(FailureRecord{Account: "bab", App: "blog", Build: "v2", Host: "sib", At: t0})
	h.wakeHost("h")
	recovery := h.m.Plan(ctx, h.rows.get("h"))
	if recovery.Boot.Version != "v1" || recovery.FirstWake || recovery.Check == nil {
		t.Fatalf("plan %+v: want the recovery onto the good v1 with its check (v2 is blocked, no marker yet)", recovery)
	}
	if err := recovery.Check("v1"); err != nil {
		t.Fatalf("before the marker the good build passes the check: %v", err)
	}
	h.m.OnGen(activator.GenEvent{Kind: activator.GenCancelled, Route: h.rows.get("h"), Gen: activator.Gen{Build: "v2"},
		Mode: activator.ModeHold, FirstWake: true, Executed: true})
	err := recovery.Check("v1")
	if err == nil {
		t.Fatal("the recovery onto v1 passed its exec check after a hold build ran on h")
	}
	if want := HeldDownRefusal("v2"); err.Error() != want {
		t.Fatalf("refusal %q, want the existing words %q", err, want)
	}
}

// Final review wave 2, N2: a planned hold first wake whose observation was
// cancelled after its build ran (the activator's GenCancelled, Executed)
// leaves the marker, so a sibling's failure of the build afterwards does not
// send the instance's next wake to the good build. The marker is a
// restriction on the instance, not a failure: nothing is recorded or halted.
// The instance passing on the build (a settled first wake records it good)
// clears the marker, and with it the restriction.
func TestAFirstWakeCancelledAfterItsHoldBuildRanAndItsClearingByAPass(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "s")
	h.swap = appconfig.SwapHold
	h.stage("v2", "v3")
	h.install("v2", "s")
	h.sleepHost("s")
	h.pass()
	h.wakeHost("s")
	p := h.m.Plan(ctx, h.rows.get("s"))
	if !p.FirstWake || p.Boot.Version != "v2" || p.Mode != activator.ModeHold {
		t.Fatalf("plan %+v: want a hold first wake of v2", p)
	}
	g := activator.Gen{N: 7, Build: "v2", StagedPath: p.Boot.StagedPath, Digest: p.Boot.Digest}
	h.m.OnGen(activator.GenEvent{Kind: activator.GenHealthy, Route: h.rows.get("s"), Gen: g, Mode: p.Mode, FirstWake: true, Token: p.Token})
	h.m.OnGen(activator.GenEvent{Kind: activator.GenCancelled, Route: h.rows.get("s"), Gen: g, Mode: p.Mode, FirstWake: true,
		Token: p.Token, Executed: true})
	if got, ok := h.book.HoldRanOn("s"); !ok || got != markV2 {
		t.Fatalf("marker = %+v, %v: want v2's", got, ok)
	}
	if _, ok := h.book.Lookup("bab", "blog", "v2"); ok {
		t.Fatal("a cancelled observation recorded a failure")
	}

	h.book.Record(FailureRecord{Account: "bab", App: "blog", Build: "v2", Host: "sib", At: t0})
	h.sleepHost("s")
	h.wakeHost("s")
	p = h.m.Plan(ctx, h.rows.get("s"))
	if p.Refuse != "" || p.Boot.Version != "v2" || !p.FirstWake || p.Fallback != nil || p.Mode != activator.ModeHold {
		t.Fatalf("plan %+v: want v2 again, never the good v1", p)
	}

	// It runs and settles: v2 is s's good build now, and the marker goes.
	h.act.serve("s", "v2")
	cur, _ := h.act.Current("s")
	h.m.OnGen(activator.GenEvent{Kind: activator.GenHealthy, Route: h.rows.get("s"), Gen: cur, Mode: p.Mode, FirstWake: true, Token: p.Token})
	h.m.OnGen(activator.GenEvent{Kind: activator.GenSettled, Route: h.rows.get("s"), Gen: cur, Mode: p.Mode, FirstWake: true, Token: p.Token})
	if r := h.rows.get("s"); r.GoodVersion != "v2" {
		t.Fatalf("good build %q after the settle, want v2", r.GoodVersion)
	}
	if got, ok := h.book.HoldRanOn("s"); ok {
		t.Fatalf("marker %+v survived the instance passing on a build", got)
	}
	// The usual rule again: a held v3 sends the wake to the good build.
	h.install("v3", "s")
	h.book.Record(FailureRecord{Account: "bab", App: "blog", Build: "v3", Host: "sib", At: t0})
	h.sleepHost("s")
	h.wakeHost("s")
	if p := h.m.Plan(ctx, h.rows.get("s")); p.Boot.Version != "v2" || p.FirstWake {
		t.Fatalf("plan %+v after the marker cleared: want the recovery onto the good v2", p)
	}
}

// Final review wave 2, N2: `carlos instances retry` clears the host's
// marker, with or without a failure record to clear beside it.
func TestRetryHostClearsTheHoldRanMarker(t *testing.T) {
	t.Run("with a record", func(t *testing.T) {
		h := newHarness(t, "a")
		h.stage("v2")
		h.install("v2", "a")
		h.sleepHost("a")
		h.pass()
		h.book.Record(FailureRecord{Account: "bab", App: "blog", Build: "v2", Host: "sib", At: t0})
		h.book.MarkHoldRan("a", markV2)
		if !h.m.RetryHost("a") {
			t.Fatal("RetryHost reported nothing cleared")
		}
		if _, ok := h.book.HoldRanOn("a"); ok {
			t.Fatal("the marker survived the host's retry")
		}
	})
	t.Run("marker only", func(t *testing.T) {
		h := newHarness(t, "a", "b")
		h.stage("v2")
		h.install("v2", "a")
		h.sleepHost("a")
		h.pass()
		h.book.MarkHoldRan("a", markV2)
		h.book.MarkHoldRan("b", markV2)
		if !h.m.RetryHost("a") {
			t.Fatal("RetryHost reported nothing cleared with a marker standing")
		}
		if _, ok := h.book.HoldRanOn("a"); ok {
			t.Fatal("the marker survived the host's retry")
		}
		if _, ok := h.book.HoldRanOn("b"); !ok {
			t.Fatal("a's retry cleared b's marker")
		}
	})
}

// Final review wave 2, N2, the scheduler's half: which attempt outcomes set
// the marker. A hold adoption that ran and did not pass, and was not held
// down, sets it; a failed one sets it in the same save as its record. One
// that ran nothing, an overlap attempt, a restart, a hold-down and a pass do
// not.
func TestWhichAttemptOutcomesLeaveTheHoldRanMarker(t *testing.T) {
	adopt := dispatch{ID: Identity{Host: "a", Cause: activator.CauseRelease, Build: "v2"}, SchedRev: 1, Class: classAdopt, Cohort: cohortKey("v2", classAdopt)}
	restart := dispatch{ID: Identity{Host: "a", Cause: activator.CauseRestart, Build: "v1", RestartID: "r1"}, SchedRev: 1, Class: classRecover, Cohort: cohortKey("v1", classRecover)}
	for _, tc := range []struct {
		name string
		d    dispatch
		res  activator.SwapResult
		mode activator.SwapMode
		want bool
	}{
		{"hold, superseded after it ran", adopt, activator.SwapResult{Outcome: activator.SwapAbandoned, Executed: true}, activator.ModeHold, true},
		{"hold, failed after it ran, not held down", adopt, activator.SwapResult{Outcome: activator.SwapFailed, Reason: "health check failed", Executed: true}, activator.ModeHold, true},
		{"hold, abandoned before it ran", adopt, activator.SwapResult{Outcome: activator.SwapAbandoned}, activator.ModeHold, false},
		{"hold, down: held down instead", adopt, activator.SwapResult{Outcome: activator.SwapDown, Reason: "health check failed", Executed: true}, activator.ModeHold, false},
		{"overlap, superseded after it ran", adopt, activator.SwapResult{Outcome: activator.SwapAbandoned, Executed: true}, activator.ModeOverlap, false},
		{"hold restart, superseded after it ran", restart, activator.SwapResult{Outcome: activator.SwapAbandoned, Executed: true}, activator.ModeHold, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, "a")
			dir := t.TempDir()
			b, err := OpenFailureBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			h.book, h.m.d.Book = b, b
			s := h.m.scheduler(appKey{"bab", "blog"})
			s.mu.Lock()
			slot := s.q.slot("a", t0)
			slot.serving, slot.good = "v1", "v1"
			d := tc.d
			slot.running = &d
			s.q.running++
			s.mu.Unlock()
			s.done(tc.d, tc.res, tc.mode)

			again, err := OpenFailureBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := again.HoldRanOn("a")
			if ok != tc.want || (ok && got != markV2) {
				t.Fatalf("marker on disk = %+v, %v; want set %v", got, ok, tc.want)
			}
			if tc.res.Outcome == activator.SwapFailed {
				if _, ok := again.Lookup("bab", "blog", "v2"); !ok {
					t.Fatal("the failure record is not on disk beside the marker")
				}
			}
		})
	}
}

// Final review wave 2, N2: status shows an instance with a marker as held,
// in the existing words (HeldBy, AttemptDown), never new ones.
func TestStatusShowsAHoldRanInstanceAsHeld(t *testing.T) {
	h := newHarness(t, "a", "b")
	h.stage("v2", "v3")
	h.install("v2", "a")
	h.install("v3", "b")
	h.sleepHost("a")
	h.sleepHost("b")
	h.pass()
	h.book.MarkHoldRan("a", markV2)
	h.book.MarkHoldRan("b", markV2)
	h.book.Record(FailureRecord{Account: "bab", App: "blog", Build: "v3", Host: "sib", Reason: "exited early", At: t0})
	r := h.m.Status()
	if got := r.Hosts["a"]; got.HeldBy != "v2" || got.Attempt != "" {
		t.Fatalf("a = %+v: want held by v2 (its wake boots v2, nothing else)", got)
	}
	if got := r.Hosts["b"]; got.HeldBy != "v3" || got.Attempt != status.AttemptDown || got.Reason != status.ReasonExit {
		t.Fatalf("b = %+v: want down, held by v3 (its wakes are refused, not fallen back)", got)
	}
}

// Final review wave 2, N2: the markers survive a reopen; a record written
// with MarkHoldRan carries its marker in the same file and never stores the
// instruction; a clear is saved too.
func TestTheHoldRanMarkerSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.MarkHoldRan("a.example.com", markV2); err != nil {
		t.Fatal(err)
	}
	r := rec("v3", "c.example.com")
	r.MarkHoldRan = true
	if _, err := b.Record(r); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, FailureFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "markholdran") || strings.Contains(string(raw), "mark_hold_ran") {
		t.Fatalf("the instruction was stored:\n%s", raw)
	}
	again, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := again.HoldRanOn("a.example.com"); !ok || got != markV2 {
		t.Fatalf("a's marker after reopen = %+v, %v", got, ok)
	}
	if got, ok := again.HoldRanOn("c.example.com"); !ok || got.Build != "v3" {
		t.Fatalf("c's marker (set with its record) after reopen = %+v, %v", got, ok)
	}
	if rec, _ := again.Lookup("bab", "blog", "v3"); rec.MarkHoldRan {
		t.Fatal("a record came back carrying the instruction")
	}
	if cleared, err := again.ClearHoldRan("a.example.com"); !cleared || err != nil {
		t.Fatalf("ClearHoldRan = %v, %v", cleared, err)
	}
	third, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := third.HoldRanOn("a.example.com"); ok {
		t.Fatal("the clear was not saved")
	}
	if _, ok := third.HoldRanOn("c.example.com"); !ok {
		t.Fatal("clearing a's marker dropped c's")
	}
}

// Final review wave 2, N2: the markers are additive to schema 1. A file an
// older agent wrote (no hold_ran key) opens with no markers. A file with
// markers still parses as an older agent reads it: plain encoding/json into
// the old shape, which skips the unknown key, and every record intact.
func TestTheHoldRanMarkerIsSchemaAdditive(t *testing.T) {
	dir := t.TempDir()
	old := `{"schema": 1, "records": [{"account": "bab", "app": "blog", "build": "v2", "host": "a", "cause": "release",
	  "mode": "hold", "reason": "health check failed", "promoted_at": "2023-11-14T22:13:20Z", "at": "2023-11-14T22:13:20Z"}]}`
	if err := os.WriteFile(filepath.Join(dir, FailureFile), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatalf("an older agent's file: %v", err)
	}
	if _, ok := b.HoldRanOn("a"); ok {
		t.Fatal("a file without markers came back with one")
	}
	if !b.Blocks("bab", "blog", "v2", "x", false) {
		t.Fatal("the older file's record was lost")
	}
	if err := b.MarkHoldRan("a", markV2); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, FailureFile))
	if err != nil {
		t.Fatal(err)
	}
	// The schema 1 shape an agent before the markers decodes into.
	var older struct {
		Schema  int             `json:"schema"`
		Records []FailureRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &older); err != nil {
		t.Fatalf("an older agent cannot parse the file with markers: %v", err)
	}
	if older.Schema != 1 || len(older.Records) != 1 || older.Records[0].Build != "v2" {
		t.Fatalf("older agent's view = %+v: want schema 1 and the one record", older)
	}
	if !strings.Contains(string(raw), `"hold_ran"`) {
		t.Fatalf("the marker is not in the file:\n%s", raw)
	}
}
