package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// hunt H3-M1: a box-role writer (unconditioned s3:PutObject on the deployment
// bucket) overwrites an already-promoted version's manifest and artifact. The
// signed channel pointer is untouched. With the account's digest marker off
// (the default: emission is opt-in per account), the pointer signs no
// manifest digest, so a fresh box staging the version must refuse the bytes
// the publisher never shipped. SECURE expectation: the evil bytes are never
// staged or pointed live.
func huntSwapRelease(t *testing.T, s Store, acct, app, ver string, evil []byte) {
	t.Helper()
	ctx := context.Background()
	// Build the attacker's manifest+artifact the way any writer could, in a
	// scratch store, then write the two objects over the real keys with an
	// unconditioned (etag-matched) Put: the box role has no create-only
	// condition, only Ship does (putImmutable).
	scratch := NewDirStore(t.TempDir())
	shipRelease(t, scratch, acct, app, ver, adoptPlatform, evil)
	m, err := GetManifest(ctx, scratch, acct, app, ver)
	if err != nil {
		t.Fatal(err)
	}
	art := m.Artifacts[adoptPlatform]
	for _, key := range []string{ArtifactKey(acct, app, ver, art.File), ManifestKey(acct, app, ver)} {
		body, _, err := scratch.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		_, etag, err := s.Get(ctx, key)
		if err != nil {
			t.Fatalf("victim object %s: %v", key, err)
		}
		if _, err := s.Put(ctx, key, body, etag); err != nil {
			t.Fatalf("overwrite %s: %v", key, err)
		}
	}
}

func TestHunt_H3_M1_ManifestSwapBehindDigestlessPointer(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir() // a FRESH box: nothing staged, no ratchet marks
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "victim", "v1", adoptPlatform, []byte("the publisher's build"))
	if err := Promote(ctx, s, priv, "bab", "victim", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	ptrBefore, _, _ := s.Get(ctx, ChannelKey("bab", "victim", "canary/x"))

	evil := []byte("attacker bytes nobody shipped")
	huntSwapRelease(t, s, "bab", "victim", "v1", evil)

	// The signed pointer was not touched.
	ptrAfter, _, _ := s.Get(ctx, ChannelKey("bab", "victim", "canary/x"))
	if !bytes.Equal(ptrBefore, ptrAfter) {
		t.Fatal("test setup: pointer changed")
	}

	addRoute(t, reg, "victim.example.com", "victim", "canary/x", false)
	var restarted []string
	restart := func(h string) error { restarted = append(restarted, h); return nil }
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		// Production-shaped options: the box's digest ratchet (fresh dirs) and
		// a bake dir, as the agent's adopt loop arms them.
		if err := Pass(ctx, reg, s, pub, opt, restart,
			BakeDir(t.TempDir()),
			WithDigestRatchet(NewDigestRatchet(t.TempDir(), nil, false))); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	body, err := os.ReadFile(VersionPath(opt, "bab", "v1", "victim"))
	live, _ := LiveVersion(opt, "victim.example.com")
	if err == nil && bytes.Equal(body, evil) {
		t.Fatalf("H3-M1 CONFIRMED: the box staged attacker bytes %q behind the untouched signed pointer (live=%q, restarted=%v); pass output:\n%s",
			body, live, restarted, out.String())
	}
	if live == "v1" {
		t.Fatalf("H3-M1: the swapped release went live (staged bytes %q)", body)
	}
}

// The control: with the account's digest marker ON, the pointer signs the
// manifest digest and the same swap is refused (ErrManifestDigest). This is
// the gate that exists, and it is opt-in per account.
func TestHunt_H3_M1_ManifestSwapBehindDigestPointerIsRefused(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	markerOn(t, s, priv, "bab")

	shipRelease(t, s, "bab", "victim", "v1", adoptPlatform, []byte("the publisher's build"))
	if err := Promote(ctx, s, priv, "bab", "victim", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	evil := []byte("attacker bytes nobody shipped")
	huntSwapRelease(t, s, "bab", "victim", "v1", evil)
	addRoute(t, reg, "victim.example.com", "victim", "canary/x", false)
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(ctx, reg, s, pub, opt, nil,
			WithDigestRatchet(NewDigestRatchet(t.TempDir(), nil, false))); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	if body, err := os.ReadFile(VersionPath(opt, "bab", "v1", "victim")); err == nil && bytes.Equal(body, evil) {
		t.Fatalf("digest-bound pointer still staged the swapped bytes")
	}
	if live, _ := LiveVersion(opt, "victim.example.com"); live != "" {
		t.Fatalf("live %q under a digest-bound pointer over a swapped manifest", live)
	}
}

// ---- Opus verifier (independent of the tests above, which an earlier
// verifier run left in this file) ----------------------------------------

// opusOverwrite models the box role's unconditioned s3:PutObject: read the
// current etag and write over it.
func opusOverwrite(t *testing.T, s Store, key string, body []byte) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	if _, err := s.Put(ctx, key, body, etag); err != nil {
		t.Fatalf("overwrite %s: %v", key, err)
	}
}

// opusSwapArtifact rewrites the shipped manifest in place so this platform's
// artifact names evil's sha256 and size, then replaces the artifact bytes.
// Every other manifest field is the publisher's.
func opusSwapArtifact(t *testing.T, s Store, acct, app, ver string, evil []byte) {
	t.Helper()
	m, _, err := GetManifestRaw(context.Background(), s, acct, app, ver)
	if err != nil {
		t.Fatal(err)
	}
	a := m.Artifacts[adoptPlatform]
	a.SHA256, a.Size = etagOf(evil), int64(len(evil))
	m.Artifacts[adoptPlatform] = a
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	opusOverwrite(t, s, ArtifactKey(acct, app, ver, a.File), evil)
	opusOverwrite(t, s, ManifestKey(acct, app, ver), raw)
}

// opusAgentPass runs Pass with the options internal/host/agent.go:1323 arms
// that matter here: BakeDir and the digest ratchet with the require flag off
// (the default, ratchet.go:47).
func opusAgentPass(t *testing.T, reg *registry.Registry, s Store, pub ed25519.PublicKey, opt string) string {
	t.Helper()
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(context.Background(), reg, s, pub, opt, func(string) error { return nil },
			BakeDir(t.TempDir()),
			WithDigestRatchet(NewDigestRatchet(t.TempDir(), nil, false))); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	return out.String()
}

// Stable, the channel every route follows by default (adopt.go:1340), on a
// fresh box. SECURE: bytes the publisher never shipped are never staged.
func TestHunt_H3_M1_OpusStableSwapFreshBox(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("publisher build v1"))
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	evil := []byte("opus: build nobody shipped")
	opusSwapArtifact(t, s, "bab", "shop", "v1", evil)

	opt := t.TempDir()
	reg := testRegistry(t)
	addRoute(t, reg, "shop.example.com", "shop", "", false)
	log := opusAgentPass(t, reg, s, pub, opt)
	body, _ := os.ReadFile(VersionPath(opt, "bab", "v1", "shop"))
	live, _ := LiveVersion(opt, "shop.example.com")
	if bytes.Equal(body, evil) || live == "v1" {
		t.Fatalf("H3-M1 (stable): staged %q, live %q, behind a pointer the attacker never touched; pass log:\n%s", body, live, log)
	}
}

// Digests on for the account, but a pointer the account signed before the
// marker is put back (M5) on a box that has never seen a digested pointer for
// the channel. The ratchet is per box (ratchet.go:103), so a fresh box admits
// it, and the swap behind it lands. SECURE: refused.
func TestHunt_H3_M1_OpusMarkerOnReplayToFreshBox(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("publisher build v1"))
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Get(ctx, ChannelKey("bab", "shop", "stable"))
	// Emission goes on; the next promotion carries a digest.
	markerOn(t, s, priv, "bab")
	shipRelease(t, s, "bab", "shop", "v2", adoptPlatform, []byte("publisher build v2"))
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	if p, err := Channel(ctx, s, pub, "bab", "shop", "stable"); err != nil || p.Digest == "" {
		t.Fatalf("setup: stable should carry a digest now: %+v, %v", p, err)
	}
	// The attacker: put the pre-marker pointer back and swap v1's bytes.
	opusOverwrite(t, s, ChannelKey("bab", "shop", "stable"), old)
	evil := []byte("opus: build nobody shipped")
	opusSwapArtifact(t, s, "bab", "shop", "v1", evil)

	opt := t.TempDir()
	reg := testRegistry(t)
	addRoute(t, reg, "shop.example.com", "shop", "", false)
	log := opusAgentPass(t, reg, s, pub, opt)
	body, _ := os.ReadFile(VersionPath(opt, "bab", "v1", "shop"))
	live, _ := LiveVersion(opt, "shop.example.com")
	if bytes.Equal(body, evil) || live == "v1" {
		t.Fatalf("H3-M1 (marker on, replay): staged %q, live %q on a fresh box; pass log:\n%s", body, live, log)
	}
}
