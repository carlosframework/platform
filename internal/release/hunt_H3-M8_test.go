package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// hunt H3-M8 (Opus verifier). A pointer the root signed before the Account
// field existed (bab/blog edge -> 2.0.0) is copied by a bucket writer to
// dee/blog edge. validatePointer checks the account only when present
// (release.go:526). dee has shipped 2.0.0 of its own blog. SECURE: dee's
// boxes refuse a pointer that names no account.
func TestHunt_H3_M8_AccountlessPointerVerifiesUnderAnotherAccount(t *testing.T) {
	ctx := context.Background()
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	shipRelease(t, s, "dee", "blog", "1.0.0", adoptPlatform, []byte("dee 1.0.0"))
	shipRelease(t, s, "dee", "blog", "2.0.0", adoptPlatform, []byte("dee 2.0.0"))
	if err := Promote(ctx, s, priv, "dee", "blog", "edge", "1.0.0"); err != nil {
		t.Fatal(err)
	}

	legacy := ChannelPointer{Schema: 1, App: "blog", Channel: "edge", Version: "2.0.0",
		PromotedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	payload, _ := json.MarshalIndent(legacy, "", "  ")
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, _ := json.MarshalIndent(signedWrapper{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))}, "", "  ")
	opusOverwrite(t, s, ChannelKey("dee", "blog", "edge"), wire)

	opt := t.TempDir()
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "blog.example.com", Kind: "instance", App: "blog", Channel: "edge", Account: "dee"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	p, err := Channel(ctx, s, pub, "dee", "blog", "edge")
	live, _ := LiveVersion(opt, "blog.example.com")
	if err == nil || live == "2.0.0" {
		t.Fatalf("H3-M8: an account-less pointer verified at dee's key (%+v, err=%v) and the box went live on %q; log:\n%s",
			p, err, live, out.String())
	}
}

// The stronger variant: dee never shipped 2.0.0. The same bucket writer
// plants releases/2.0.0 under dee's prefix (Ship's create-only rule binds
// only Ship, release.go:691) and copies the account-less pointer from bab.
// A fresh box of dee's stages bytes no publisher shipped. SECURE: refused.
func TestHunt_H3_M8_AccountlessPointerPlusPlantedRelease(t *testing.T) {
	ctx := context.Background()
	priv, pub := testKeys(t)
	s := NewDirStore(t.TempDir())
	shipRelease(t, s, "dee", "blog", "1.0.0", adoptPlatform, []byte("dee 1.0.0"))
	if err := Promote(ctx, s, priv, "dee", "blog", "edge", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	// bab's pre-field pointer, as it sits in bab's prefix.
	legacy := ChannelPointer{Schema: 1, App: "blog", Channel: "edge", Version: "2.0.0",
		PromotedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	payload, _ := json.MarshalIndent(legacy, "", "  ")
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, _ := json.MarshalIndent(signedWrapper{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))}, "", "  ")

	evil := []byte("opus: planted, never shipped by dee")
	shipRelease(t, s, "dee", "blog", "2.0.0", adoptPlatform, evil) // the plant: two PutObjects
	opusOverwrite(t, s, ChannelKey("dee", "blog", "edge"), wire)

	opt := t.TempDir()
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "blog.example.com", Kind: "instance", App: "blog", Channel: "edge", Account: "dee"}); err != nil {
		t.Fatal(err)
	}
	log := opusAgentPass(t, reg, s, pub, opt)
	if live, _ := LiveVersion(opt, "blog.example.com"); live == "2.0.0" {
		t.Fatalf("H3-M8: dee's box went live on a planted 2.0.0 behind bab's account-less pointer; log:\n%s", log)
	}
}
