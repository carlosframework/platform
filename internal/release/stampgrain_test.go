package release

import (
	"context"
	"testing"
	"time"
)

// CI fix for the release chain: every signer waits until its stamp is
// strictly after the head it replaces. At whole-second stamps that cost a
// write following another on the same channel up to a second, every time
// (the promote door's median went from about 500 ms to 993 ms, and the
// authorize simulation ran past CI's 15 minute timeout). An app pointer is
// stamped to the millisecond, so the rule still holds and the wait is at
// most a millisecond.

// Two promotes of one channel back to back: the second is stamped strictly
// after the first (the floor's ordering rule), and not pushed into the next
// whole second to get there.
func TestBackToBackPromotesAreOrderedWithoutWaitingASecond(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("v1"))
	shipRelease(t, s, "bab", "shop", "v2", adoptPlatform, []byte("v2"))
	if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	first, err := Channel(ctx, s, pub, "bab", "shop", "canary/x")
	if err != nil {
		t.Fatal(err)
	}
	if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	second, err := Channel(ctx, s, pub, "bab", "shop", "canary/x")
	if err != nil {
		t.Fatal(err)
	}
	if !second.PromotedAt.After(first.PromotedAt) {
		t.Fatalf("the second promote is stamped %s, not after the first's %s", second.PromotedAt, first.PromotedAt)
	}
	if gap := second.PromotedAt.Sub(first.PromotedAt); gap >= time.Second {
		t.Errorf("the second promote is stamped %s after the first: it waited into the next second", gap)
	}
}

// A head stamped earlier in this very second, as every pointer signed
// before the millisecond stamp is, is already in the past: the next signer
// does not wait for the second to turn.
func TestWaitPastPromotedAtDoesNotWaitForAStampAlreadyPast(t *testing.T) {
	prev := time.Now().UTC().Truncate(pointerStampGrain).Add(-pointerStampGrain)
	start := time.Now()
	if err := waitPastPromotedAt(context.Background(), "stable", prev); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took >= 500*time.Millisecond {
		t.Errorf("waited %s past a stamp a millisecond old", took)
	}
	// The system pointer keeps whole seconds, and its rule with them: a
	// stamp in the current second is not yet past.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitPastSystemStamp(ctx, "stable", time.Now().UTC().Add(time.Second).Truncate(systemStampGrain)); err == nil {
		t.Error("a system stamp in the next second was treated as past")
	}
}
