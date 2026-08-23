package registry

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func openTimersReg(t *testing.T) *Registry {
	t.Helper()
	r, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestTimersUpsertPreservesRunnerFields(t *testing.T) {
	r := openTimersReg(t)
	if err := r.UpsertTimer(Timer{Host: "h", Name: "sync", Kind: "schedule", Spec: "every 6h0m0s", Path: "/jobs/sync", NextAt: 100, CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkTimerFired("h", "sync", 100, "204", 300, 0, 21700); err != nil {
		t.Fatal(err)
	}
	// Converge sees the same declaration again: spec/path unchanged, next_at
	// passed along as "whatever it is now" (0 here means "don't touch").
	if err := r.UpsertTimer(Timer{Host: "h", Name: "sync", Kind: "schedule", Spec: "every 6h0m0s", Path: "/jobs/sync", NextAt: 0, CreatedAt: 99}); err != nil {
		t.Fatal(err)
	}
	got, err := r.GetTimer("h", "sync")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastAt != 100 || got.LastStatus != "204" || got.LastMs != 300 || got.NextAt != 21700 || got.CreatedAt != 1 {
		t.Fatalf("runner fields clobbered: %+v", got)
	}
	// A changed spec DOES move next_at.
	if err := r.UpsertTimer(Timer{Host: "h", Name: "sync", Kind: "schedule", Spec: "every 12h0m0s", Path: "/jobs/sync", NextAt: 43200}); err != nil {
		t.Fatal(err)
	}
	got, _ = r.GetTimer("h", "sync")
	if got.NextAt != 43200 || got.Spec != "every 12h0m0s" || got.LastStatus != "204" {
		t.Fatalf("after spec change: %+v", got)
	}
	if err := r.UpsertTimer(Timer{Host: "h", Name: "sync", Kind: "once", Spec: "at 5", Path: "/p", NextAt: 5}); !errors.Is(err, ErrTimerKind) {
		t.Fatalf("kind change = %v, want ErrTimerKind", err)
	}
}

func TestTimersDueOrderingAndFireNow(t *testing.T) {
	r := openTimersReg(t)
	for _, tm := range []Timer{
		{Host: "b", Name: "late", Kind: "schedule", Spec: "every 1h0m0s", Path: "/p", NextAt: 500},
		{Host: "a", Name: "soon", Kind: "once", Spec: "at 10", Path: "/p", NextAt: 10},
		{Host: "a", Name: "done", Kind: "once", Spec: "at 1", Path: "/p", NextAt: 0},
		{Host: "c", Name: "future", Kind: "schedule", Spec: "every 1h0m0s", Path: "/p", NextAt: 9999},
	} {
		if err := r.UpsertTimer(tm); err != nil {
			t.Fatal(err)
		}
	}
	due, err := r.DueTimers(600, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 || due[0].Name != "soon" || due[1].Name != "late" {
		t.Fatalf("due = %+v", due)
	}
	if due, _ := r.DueTimers(600, 1); len(due) != 1 {
		t.Fatal("limit ignored")
	}
	if err := r.FireTimerNow("c", "future", 600); err != nil {
		t.Fatal(err)
	}
	if due, _ := r.DueTimers(600, 10); len(due) != 3 {
		t.Fatalf("after FireTimerNow: %d due", len(due))
	}
	if err := r.FireTimerNow("nope", "x", 600); err != nil {
		t.Fatalf("FireTimerNow on absent = %v, want nil", err)
	}
}

func TestTimersPruneAndExcept(t *testing.T) {
	r := openTimersReg(t)
	for _, tm := range []Timer{
		{Host: "alive", Name: "s1", Kind: "schedule", Spec: "every 1h0m0s", Path: "/p", NextAt: 1},
		{Host: "alive", Name: "s2", Kind: "schedule", Spec: "every 1h0m0s", Path: "/p", NextAt: 1},
		{Host: "alive", Name: "o1", Kind: "once", Spec: "at 1", Path: "/p", NextAt: 0, LastAt: 10},
		{Host: "alive", Name: "o2", Kind: "once", Spec: "at 1", Path: "/p", NextAt: 0, LastAt: 500},
		{Host: "gone", Name: "s1", Kind: "schedule", Spec: "every 1h0m0s", Path: "/p", NextAt: 1},
	} {
		if err := r.UpsertTimer(tm); err != nil {
			t.Fatal(err)
		}
	}
	// o1 has last_at=10 via insert — MarkTimerFired is the real path but insert suffices to seed.
	n, err := r.PruneTimers(map[string]bool{"alive": true}, 100)
	if err != nil || n != 2 { // gone/s1 and alive/o1
		t.Fatalf("prune = %d %v", n, err)
	}
	n, err = r.DeleteTimersExcept("alive", "schedule", map[string]bool{"s2": true})
	if err != nil || n != 1 {
		t.Fatalf("except = %d %v", n, err)
	}
	left, _ := r.TimersFor("alive")
	if len(left) != 2 || left[0].Name != "o2" || left[1].Name != "s2" {
		t.Fatalf("left = %+v", left)
	}
	if c, _ := r.CountTimers("alive", "once"); c != 1 {
		t.Fatalf("count = %d", c)
	}
	if _, err := r.GetTimer("gone", "s1"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gone = %v", err)
	}
	if err := r.DeleteTimer("alive", "s2"); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteTimer("alive", "s2"); err != nil {
		t.Fatal("delete not idempotent")
	}
}
