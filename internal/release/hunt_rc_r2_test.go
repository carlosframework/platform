package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Fix round 2 of the release chain (Astra round 2). The floors admit, at
// their own stamp, only the exact pointer they recorded.

// P2-3: a pointer's identity is the exact signed object it was read from.
// Two signed payloads that decode to the same struct (one carries a signed
// field this build does not know) are two pointers, not one; re-marshalling
// the decoded struct named them the same.
func TestPointerIdentityIsTheExactSignedObject(t *testing.T) {
	priv, pub := testKeys(t)
	sg := RootSigner(priv)
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	base := map[string]any{"schema": 1, "account": "bab", "app": "km", "channel": "stable", "version": "v2", "promoted_at": at}
	sign := func(extra map[string]any) []byte {
		t.Helper()
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		payload, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := signRootPayload(sg, payload)
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	plain, extra := sign(nil), sign(map[string]any{"note": "a signed field this build ignores"})
	a, err := verifyPointer(pub, plain, "bab", "km", "stable")
	if err != nil {
		t.Fatal(err)
	}
	again, err := verifyPointer(pub, plain, "bab", "km", "stable")
	if err != nil {
		t.Fatal(err)
	}
	b, err := verifyPointer(pub, extra, "bab", "km", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if PointerIdentity(a) != PointerIdentity(again) {
		t.Fatal("two reads of one signed pointer have different identities")
	}
	if PointerIdentity(a) == PointerIdentity(b) {
		t.Fatal("two different signed pointers share an identity")
	}
	// The floor holds that line: with a recorded, the other is a replay.
	r := NewDigestRatchet(t.TempDir(), nil, false)
	if err := r.Admit("bab", a); err != nil {
		t.Fatal(err)
	}
	if err := NewDigestRatchet(r.own, nil, false).Admit("bab", b); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("the other signed pointer at the floor's stamp: %v, want ErrPointerReplayed", err)
	}
	if err := NewDigestRatchet(r.own, nil, false).Admit("bab", again); err != nil {
		t.Fatalf("the recorded pointer read again: %v", err)
	}
}

// P1-1 (partly): a floor on disk with no identity at its stamp admits
// nothing there. It cannot tell the pointer it followed from a saved one
// signed in the same second, so only a strictly later stamp is news.
func TestWatermarkWithNoIdentityAdmitsNothingAtItsStamp(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("v1"))
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	p, err := Channel(ctx, s, pub, "bab", "shop", "stable")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := watermarkPath(dir, "bab", "shop", "stable")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"promoted_at": p.PromotedAt, "version": p.Version})
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := NewDigestRatchet(dir, nil, false).Admit("bab", p); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("a pointer at an identity-less floor's stamp: %v, want ErrPointerReplayed", err)
	}
}

// P2-3: a cancellation fence is a new head with a stamp strictly after the
// pointer it restores, so a box that followed that pointer admits the fence
// as news and nothing at the old stamp but the old pointer itself. Every
// retry of the cancellation writes exactly the same bytes.
func TestCancelSystemPublicationFenceIsStampedAfterWhatItRestores(t *testing.T) {
	ctx := context.Background()
	priv, pub := testKeys(t)
	sg := RootSigner(priv)
	s := NewDirStore(t.TempDir())
	rel := func(v string) SystemRelease {
		return SystemRelease{Version: v, Artifacts: map[string]SystemArtifact{
			"linux-arm64": {Key: SystemArtifactKey(v, "linux-arm64"), SHA256: "aa" + string(bytes.Repeat([]byte("0"), 62))}}}
	}
	if _, err := PromoteSystem(ctx, s, sg, SystemComponentRouter, "stable", rel("v1"), SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	before, _, err := GetSystemPointer(ctx, s, pub, SystemComponentRouter, "stable")
	if err != nil {
		t.Fatal(err)
	}
	pub2, err := PrepareSystemPromotion(ctx, s, sg, SystemComponentRouter, "stable", rel("v2"), SystemPromoteOptions{}, "act-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := CancelSystemPublication(ctx, s, sg, pub2); err != nil {
		t.Fatal(err)
	}
	key := SystemPointerKey(SystemComponentRouter, "stable")
	first, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	fence, _, err := GetSystemPointer(ctx, s, pub, SystemComponentRouter, "stable")
	if err != nil {
		t.Fatal(err)
	}
	if fence.CancellationID != "act-1" || fence.Current.Version != "v1" {
		t.Fatalf("fence = %+v", fence)
	}
	if !fence.PromotedAt.After(before.PromotedAt) {
		t.Fatalf("fence stamped %s, not after the pointer it restores (%s)", fence.PromotedAt, before.PromotedAt)
	}
	if SystemPointerIdentity(fence) == SystemPointerIdentity(before) {
		t.Fatal("the fence and the pointer it restores share an identity")
	}
	if err := CancelSystemPublication(ctx, s, sg, pub2); err != nil {
		t.Fatalf("retry of the cancellation: %v", err)
	}
	if again, _, _ := s.Get(ctx, key); !bytes.Equal(again, first) {
		t.Fatal("a retry of the cancellation wrote different bytes")
	}
}
