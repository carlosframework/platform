package release

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// stamped is a pointer with a promoted_at, the shape every verified pointer
// has by the time the ratchet sees it.
func stamped(ch, version string, at time.Time, history ...string) *ChannelPointer {
	return &ChannelPointer{App: "km", Channel: ch, Version: version, PromotedAt: at, History: history}
}

// The watermark (hunt H3-M5): once a box has followed a pointer, one signed
// before it is a replay and is refused, whether or not it carries digests.
// The pointer already admitted keeps being admitted, every pass re-reads it.
func TestWatermarkRefusesAnOlderPointer(t *testing.T) {
	r := NewDigestRatchet(t.TempDir(), nil, false)
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	if err := r.Admit("bab", stamped("stable", "v1", t0)); err != nil {
		t.Fatal(err)
	}
	if err := r.Admit("bab", stamped("stable", "v2", t0.Add(time.Minute), "v1")); err != nil {
		t.Fatal(err)
	}
	if err := r.Admit("bab", stamped("stable", "v2", t0.Add(time.Minute), "v1")); err != nil {
		t.Fatalf("the pointer already followed: %v", err)
	}
	err := r.Admit("bab", stamped("stable", "v1", t0))
	if !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("a pointer signed before the one followed: %v, want ErrPointerReplayed", err)
	}
	// Digests do not buy a replay anything: a saved pointer with digests is
	// still a saved pointer.
	if err := r.Admit("bab", &ChannelPointer{App: "km", Channel: "stable", Version: "v1", PromotedAt: t0, Digest: dA}); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("a replayed pointer with digests: %v", err)
	}
	if err := r.Admit("bab", stamped("beta", "v1", t0)); err != nil {
		t.Fatalf("another channel has its own floor: %v", err)
	}
	if err := r.Admit("cdf", stamped("stable", "v1", t0)); err != nil {
		t.Fatalf("another account has its own floor: %v", err)
	}
}

// At the floor's own stamp only the pointer the floor records passes, read
// again (fix round 1). History is no evidence of order: Astra's case, v1
// listing v2 and then v2 listing v1 and v2 in one second, would have let the
// saved v1 back in under the old same-second rule.
func TestWatermarkAtTheSameSecondAdmitsOnlyThePointerItRecords(t *testing.T) {
	r := NewDigestRatchet(t.TempDir(), nil, false)
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	v2 := stamped("stable", "v2", at, "v1", "v2")
	if err := r.Admit("bab", v2); err != nil {
		t.Fatal(err)
	}
	if err := r.Admit("bab", stamped("stable", "v2", at, "v1", "v2")); err != nil {
		t.Fatalf("the admitted pointer read again: %v", err)
	}
	for name, p := range map[string]*ChannelPointer{
		"a saved v1 listing the admitted v2 (Astra P1-1)": stamped("stable", "v1", at, "v2"),
		"the admitted version in another pointer":         stamped("stable", "v2", at, "v1"),
		"a stranger": stamped("stable", "v0", at),
	} {
		if err := r.Admit("bab", p); !errors.Is(err, ErrPointerReplayed) {
			t.Fatalf("%s at the floor's stamp: %v, want ErrPointerReplayed", name, err)
		}
	}
	// And from disk, in a new process: the identity is part of the floor.
	if err := NewDigestRatchet(r.own, nil, false).Admit("bab", stamped("stable", "v1", at, "v2")); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("a new process admitted the same-second v1: %v", err)
	}
}

// Real publications: promote, rollback and promote of one channel as fast as
// they can be written, the ping-pong Fable named. Each signer waits past the
// head it replaces (waitPastPromotedAt), so the stamps strictly increase,
// every write is followed in turn, and none of the earlier pointers, put
// back afterwards, is admitted again.
func TestWatermarkThreeWritesInASecondCannotBeReplayed(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("v1"))
	shipRelease(t, s, "bab", "shop", "v2", adoptPlatform, []byte("v2"))
	r := NewDigestRatchet(t.TempDir(), nil, false)
	var followed []*ChannelPointer
	follow := func(what string) {
		t.Helper()
		p, err := Channel(ctx, s, pub, "bab", "shop", "stable")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Admit("bab", p); err != nil {
			t.Fatalf("%s (%s promoted %s): %v", what, p.Version, p.PromotedAt, err)
		}
		followed = append(followed, p)
	}
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	follow("first promote")
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	follow("promote")
	if err := Rollback(ctx, s, priv, "bab", "shop", "stable"); err != nil {
		t.Fatalf("Rollback right after the promote: %v", err)
	}
	follow("rollback")
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	follow("promote after the rollback")
	for i := 1; i < len(followed); i++ {
		if !followed[i].PromotedAt.After(followed[i-1].PromotedAt) {
			t.Fatalf("write %d stamped %s, not after %s", i, followed[i].PromotedAt, followed[i-1].PromotedAt)
		}
	}
	for i, p := range followed[:len(followed)-1] {
		if err := r.Admit("bab", p); !errors.Is(err, ErrPointerReplayed) {
			t.Fatalf("write %d (%s promoted %s) put back: %v, want ErrPointerReplayed", i, p.Version, p.PromotedAt, err)
		}
	}
}

// The floor is a file, and it outlives the process, in whichever of the
// ratchet's directories wrote it.
func TestWatermarkSurvivesARestartAndIsReadFromEveryDir(t *testing.T) {
	root, agent := t.TempDir(), t.TempDir()
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	if err := NewDigestRatchet(root, []string{agent}, false).Admit("bab", stamped("stable", "v2", t0.Add(time.Minute), "v1")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(watermarkPath(root, "bab", "km", "stable")); err != nil {
		t.Fatalf("the floor was not written beside the marks: %v", err)
	}
	if err := NewDigestRatchet(root, []string{agent}, false).Admit("bab", stamped("stable", "v1", t0)); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("a new process forgot the floor: %v", err)
	}
	// The agent reads root's floor as its own. (Root reads only its own
	// directory, so this half is the agent's: pinned for a run as root.)
	old := ratchetIsRoot
	t.Cleanup(func() { ratchetIsRoot = old })
	ratchetIsRoot = func() bool { return false }
	if err := NewDigestRatchet(agent, []string{root}, false).Admit("bab", stamped("stable", "v1", t0)); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("the other process's floor was not read: %v", err)
	}
	if err := NewDigestRatchet(agent, []string{root}, false).Admit("bab", stamped("stable", "v2", t0.Add(time.Minute), "v1")); err != nil {
		t.Fatalf("the pointer at the floor, read from the other dir: %v", err)
	}
}

// A floor that cannot be written refuses the pointer, as an unpersisted mark
// does: admitting it would leave the box replayable after a restart. The
// refusal is remembered in memory, so the replay is refused in-process too.
func TestWatermarkThatCannotBePersistedRefuses(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write a 0555 directory")
	}
	ro := filepath.Join(t.TempDir(), "ro")
	if err := os.MkdirAll(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	r := NewDigestRatchet(ro, nil, false)
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	if err := r.Admit("bab", stamped("stable", "v2", t0.Add(time.Minute), "v1")); !errors.Is(err, ErrWatermarkUnpersisted) {
		t.Fatalf("Admit = %v, want ErrWatermarkUnpersisted", err)
	}
	if err := r.Admit("bab", stamped("stable", "v1", t0)); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("the replay after a failed write: %v, want ErrPointerReplayed", err)
	}
}

// A floor that cannot be read refuses, and the refusal is the retryable kind
// the held stage recognises, exactly as for an unreadable mark.
func TestWatermarkThatCannotBeReadRefusesRetryably(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(watermarkPath(dir, "bab", "km", "stable"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := NewDigestRatchet(dir, nil, false).Admit("bab", stamped("stable", "v1", time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)))
	if err == nil || !errors.Is(err, errRatchetMarkUnreadable) {
		t.Fatalf("Admit = %v, want an unreadable (retryable) refusal", err)
	}
}

// The property the brief insists on: a real rollback still works. Rollback
// re-signs the channel with a fresh promoted_at, so the pointer that puts v1
// back is newer than the floor v2 raised (Rollback waits past it if it must,
// so this one, run straight after the promote, is the same-second case end to
// end) and the box follows it, while the saved v1
// pointer a bucket writer puts back is refused. The two look alike to every
// check but this one.
func TestWatermarkLetsARollbackThroughAndRefusesTheReplay(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("v1"))
	shipRelease(t, s, "bab", "shop", "v2", adoptPlatform, []byte("v2"))

	opt := t.TempDir()
	ratchet := NewDigestRatchet(t.TempDir(), nil, false)
	reg := testRegistry(t)
	addRoute(t, reg, "shop.example.com", "shop", "", false)
	pass := func() string {
		var out bytes.Buffer
		withCapturedStdout(t, &out, func() {
			if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil },
				BakeDir(t.TempDir()), WithDigestRatchet(ratchet)); err != nil {
				t.Fatalf("Pass: %v", err)
			}
		})
		return out.String()
	}
	live := func() string {
		v, _ := LiveVersion(opt, "shop.example.com")
		return v
	}

	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	saved, _, _ := s.Get(ctx, ChannelKey("bab", "shop", "stable"))
	pass()
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	if log := pass(); live() != "v2" {
		t.Fatalf("setup: live %q, want v2; log:\n%s", live(), log)
	}

	// The saved v1 pointer, put back: refused, the box stays on v2.
	opusOverwrite(t, s, ChannelKey("bab", "shop", "stable"), saved)
	if log := pass(); live() != "v2" {
		t.Fatalf("replayed v1 pointer moved the box to %q; log:\n%s", live(), log)
	}
	// The operator's rollback, re-signed now: followed, the box goes to v1.
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v2"); err != nil {
		t.Fatal(err) // restore the head the writer overwrote, as the console would show it
	}
	if err := Rollback(ctx, s, priv, "bab", "shop", "stable"); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if log := pass(); live() != "v1" {
		t.Fatalf("a real rollback to v1 was refused; live %q; log:\n%s", live(), log)
	}
	// And the rollback's own pointer keeps being admitted on the next pass.
	if log := pass(); live() != "v1" {
		t.Fatalf("the rollback pointer was refused on re-read; live %q; log:\n%s", live(), log)
	}
}
