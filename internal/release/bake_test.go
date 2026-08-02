package release

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Jitter is in [0, 0.25), so a hold of H is eligible somewhere in
// [firstSeen+H, firstSeen+1.25H). 91h is safely past stable's worst case
// (72h * 1.25 = 90h); 71h is safely inside the best case.
const (
	insideStableHold = 71 * time.Hour
	pastStableHold   = 91 * time.Hour
)

func TestBakeHoldBlocksNewStableUntilHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first-seen.json")
	st := LoadFirstSeen(path)
	t0 := time.Now()
	if !st.Observe("myapp", "stable", "v1", t0) {
		t.Fatalf("first Observe reported no change")
	}
	if hold := Hold(st, "myapp", "stable", "v1", DefaultHolds, false, t0); hold == "" {
		t.Fatalf("brand-new stable head not held")
	}
	if hold := Hold(st, "myapp", "stable", "v1", DefaultHolds, false, t0.Add(insideStableHold)); hold == "" {
		t.Fatalf("stable head released before its 72h window")
	}
	if hold := Hold(st, "myapp", "stable", "v1", DefaultHolds, false, t0.Add(pastStableHold)); hold != "" {
		t.Fatalf("stable head still held past its window: %s", hold)
	}
	// A version with NO first-seen record fails closed.
	if hold := Hold(st, "myapp", "stable", "vGhost", DefaultHolds, false, t0.Add(pastStableHold)); hold == "" {
		t.Fatalf("unseen version not held (must fail closed)")
	}
	// The local root-only override releases immediately.
	if hold := Hold(st, "myapp", "stable", "v1", DefaultHolds, true, t0); hold != "" {
		t.Fatalf("ignore=true still held: %s", hold)
	}
	// canary/* has no window: eligible the moment it is first seen.
	st.Observe("myapp", "canary/x", "v1", t0)
	if hold := Hold(st, "myapp", "canary/x", "v1", DefaultHolds, false, t0); hold != "" {
		t.Fatalf("canary held: %s", hold)
	}
}

// TestRollbackNeverBakes is THE key property: a pointer moved BACK to a
// previously-seen version applies immediately — its first-seen record
// predates the hold (that's how it got installed the first time), and
// Observe never resets an existing timestamp. Evacuating a bad release must
// never itself sit in a bake window.
func TestRollbackNeverBakes(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "myapp", "v1", "linux-amd64", []byte("one"))
	shipRelease(t, s, "bab", "myapp", "v2", "linux-amd64", []byte("two"))

	st := LoadFirstSeen(filepath.Join(t.TempDir(), "first-seen.json"))
	t0 := time.Now()

	// v1 promoted to stable; the box first sees it at t0, bakes, installs.
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatalf("Promote v1: %v", err)
	}
	ptr, err := Channel(ctx, s, pub, "bab", "myapp", "stable")
	if err != nil {
		t.Fatalf("Channel: %v", err)
	}
	st.Observe("myapp", "stable", ptr.Version, t0)

	// Time passes; v1's window elapses; v2 is promoted and first seen NOW.
	t1 := t0.Add(pastStableHold)
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v2"); err != nil {
		t.Fatalf("Promote v2: %v", err)
	}
	ptr, _ = Channel(ctx, s, pub, "bab", "myapp", "stable")
	st.Observe("myapp", "stable", ptr.Version, t1)
	if hold := Hold(st, "myapp", "stable", ptr.Version, DefaultHolds, false, t1); hold == "" {
		t.Fatalf("fresh v2 not held")
	}

	// v2 turns out bad — rollback. The pointer is back at v1, and v1 applies
	// IMMEDIATELY: its first-seen record is t0, long past the hold. Observe
	// must not reset it.
	if err := Rollback(ctx, s, priv, "bab", "myapp", "stable"); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	ptr, err = Channel(ctx, s, pub, "bab", "myapp", "stable")
	if err != nil {
		t.Fatalf("Channel after rollback: %v", err)
	}
	if ptr.Version != "v1" {
		t.Fatalf("rollback pointer = %s, want v1", ptr.Version)
	}
	st.Observe("myapp", "stable", ptr.Version, t1) // re-seen at head: no reset
	if hold := Hold(st, "myapp", "stable", ptr.Version, DefaultHolds, false, t1); hold != "" {
		t.Fatalf("rolled-back v1 held: %s (evacuation must never bake)", hold)
	}
	// And v2 stays held — the rollback didn't launder it.
	if hold := Hold(st, "myapp", "stable", "v2", DefaultHolds, false, t1); hold == "" {
		t.Fatalf("bad v2 no longer held after rollback")
	}
}

func TestLoadFirstSeenCorruptFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first-seen.json")
	if err := os.WriteFile(path, []byte("{ this is not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := LoadFirstSeen(path)
	// A corrupt file is an empty clock: everything bakes from now — a wiped
	// clock delays updates, it never lets one through early.
	if hold := Hold(st, "myapp", "stable", "v1", DefaultHolds, false, time.Now()); hold == "" {
		t.Fatalf("corrupt clock did not fail closed")
	}
	// Missing file: same.
	st2 := LoadFirstSeen(filepath.Join(t.TempDir(), "absent.json"))
	if hold := Hold(st2, "myapp", "stable", "v1", DefaultHolds, false, time.Now()); hold == "" {
		t.Fatalf("missing clock did not fail closed")
	}
}

func TestFirstSeenSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first-seen.json")
	st := LoadFirstSeen(path)
	t0 := time.Now()
	st.Observe("myapp", "stable", "v1", t0)
	if st.Jitter < 0 || st.Jitter >= 0.25 {
		t.Fatalf("minted jitter %v outside [0, 0.25)", st.Jitter)
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	st2 := LoadFirstSeen(path)
	if st2.Jitter != st.Jitter {
		t.Fatalf("jitter not persisted: %v != %v", st2.Jitter, st.Jitter)
	}
	at, ok := st2.EligibleAt("myapp", "stable", "v1", DefaultHolds)
	if !ok {
		t.Fatalf("first-seen record lost on reload")
	}
	want := t0.UTC().Truncate(time.Second).Add(time.Duration(float64(72*time.Hour) * (1 + st.Jitter)))
	if !at.Equal(want) {
		t.Fatalf("EligibleAt = %v, want %v", at, want)
	}
}

func TestHoldForWildcardAndUnknown(t *testing.T) {
	if d := HoldFor(DefaultHolds, "canary/any-branch"); d != 0 {
		t.Fatalf("canary/* = %v, want 0", d)
	}
	if d := HoldFor(DefaultHolds, "beta"); d != 24*time.Hour {
		t.Fatalf("beta = %v, want 24h", d)
	}
	if d := HoldFor(DefaultHolds, "stable"); d != 72*time.Hour {
		t.Fatalf("stable = %v, want 72h", d)
	}
	// An unknown channel fails closed to the longest standard window.
	if d := HoldFor(DefaultHolds, "mystery"); d != 72*time.Hour {
		t.Fatalf("unknown channel = %v, want 72h (fail closed)", d)
	}
	// A per-deployment override map replaces the defaults wholesale.
	custom := map[string]time.Duration{"stable": time.Hour}
	if d := HoldFor(custom, "stable"); d != time.Hour {
		t.Fatalf("override stable = %v, want 1h", d)
	}
}
