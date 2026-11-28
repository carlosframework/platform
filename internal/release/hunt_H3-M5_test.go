package release

import (
	"bytes"
	"context"
	"testing"
)

// hunt H3-M5 (Opus verifier). The account has digests on, so both pointers
// carry digests and the box's ratchet (ratchet.go:103) marks the channel. The
// box adopts v2. A bucket writer then puts back the stable pointer the root
// signed for v1. verifyPointer (release.go:465) checks signature, account,
// app, channel and shape, never that promoted_at advanced; the ratchet only
// refuses DIGESTLESS pointers; the bake clock already saw v1 (bake.go:271),
// so it is eligible at once. SECURE: the box stays on v2.
func TestHunt_H3_M5_ReplayedOldPointerRollsTheBoxBack(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	markerOn(t, s, priv, "bab")
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("v1: has the bug"))
	shipRelease(t, s, "bab", "shop", "v2", adoptPlatform, []byte("v2: the security fix"))

	opt := t.TempDir()
	bake := t.TempDir()
	ratchet := NewDigestRatchet(t.TempDir(), nil, false)
	reg := testRegistry(t)
	addRoute(t, reg, "shop.example.com", "shop", "", false)
	pass := func() string {
		var out bytes.Buffer
		withCapturedStdout(t, &out, func() {
			if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil },
				BakeDir(bake), WithDigestRatchet(ratchet)); err != nil {
				t.Fatalf("Pass: %v", err)
			}
		})
		return out.String()
	}

	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	saved, _, _ := s.Get(ctx, ChannelKey("bab", "shop", "stable"))
	pass()
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	pass()
	if live, _ := LiveVersion(opt, "shop.example.com"); live != "v2" {
		t.Fatalf("setup: live %q, want v2", live)
	}
	if p, _ := Channel(ctx, s, pub, "bab", "shop", "stable"); p == nil || p.Digest == "" {
		t.Fatal("setup: the v2 pointer should carry a digest")
	}

	opusOverwrite(t, s, ChannelKey("bab", "shop", "stable"), saved)
	log := pass()
	if live, _ := LiveVersion(opt, "shop.example.com"); live != "v2" {
		t.Fatalf("H3-M5: a replayed stable pointer (v1, signed before v2) moved the box from v2 to %q; pass log:\n%s", live, log)
	}
}
