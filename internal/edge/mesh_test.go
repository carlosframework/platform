package edge

import (
	"bytes"
	"context"
	"encoding/hex"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// meshTestStore is a fresh directory-backed store, the same DirStore every
// other edge test in this package uses in place of live S3.
func meshTestStore(t *testing.T) release.Store {
	t.Helper()
	return release.NewDirStore(t.TempDir())
}

func TestMintMeshKeyIsCreateOnly(t *testing.T) {
	s := meshTestStore(t)
	if err := mintMeshKey(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	first, _, _ := s.Get(context.Background(), meshKeyKey)
	if err := mintMeshKey(context.Background(), s); err != nil {
		t.Fatalf("second mint must be success-by-other: %v", err)
	}
	second, _, _ := s.Get(context.Background(), meshKeyKey)
	if !bytes.Equal(first, second) {
		t.Fatal("second mint replaced the key")
	}
}

// The exported wrapper is the seam internal/host's housekeeper duty calls
// through — prove it actually reaches the same key, not a copy of the logic.
func TestMintMeshKeyExportedWrapperMintsTheSameKey(t *testing.T) {
	s := meshTestStore(t)
	if err := MintMeshKey(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), meshKeyKey)
	if err != nil {
		t.Fatalf("get %s: %v", meshKeyKey, err)
	}
	if len(body) != meshKeyBytes*2 { // hex-encoded
		t.Fatalf("mesh key body length = %d, want %d (hex of %d random bytes)", len(body), meshKeyBytes*2, meshKeyBytes)
	}
}

func TestHopSignatureRoundTripsAndBoundsSkew(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_766_000_000, 0)
	h := signHop(key, "app.example.com", now)
	if !verifyHop(key, "app.example.com", h, now.Add(29*time.Second)) {
		t.Fatal("within skew must verify")
	}
	if verifyHop(key, "app.example.com", h, now.Add(31*time.Second)) {
		t.Fatal("past skew must refuse")
	}
	if verifyHop(key, "other.example.com", h, now) {
		t.Fatal("host is bound into the mac")
	}
	if verifyHop([]byte("wrong-key-wrong-key-wrong-key-00"), "app.example.com", h, now) {
		t.Fatal("wrong key must refuse")
	}
}

// Skew is bounded in both directions — a clock that runs fast must be
// refused exactly like one that runs slow.
func TestHopSignatureRefusesFutureSkewToo(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_766_000_000, 0)
	h := signHop(key, "app.example.com", now)
	if verifyHop(key, "app.example.com", h, now.Add(-31*time.Second)) {
		t.Fatal("verifying 31s before the signature's timestamp must refuse")
	}
	if !verifyHop(key, "app.example.com", h, now.Add(-29*time.Second)) {
		t.Fatal("verifying 29s before the signature's timestamp must still verify")
	}
}

// A malformed header (no ":", a non-numeric timestamp, non-hex mac) must
// refuse, never panic — it arrives off the wire from a hop this box does not
// control.
func TestVerifyHopRefusesMalformedHeaders(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_766_000_000, 0)
	for _, header := range []string{
		"",
		"nocolon",
		"notanumber:deadbeef",
		"1766000000:not-hex-zzzz",
		"1766000000:",
	} {
		if verifyHop(key, "app.example.com", header, now) {
			t.Fatalf("verifyHop(%q) = true, want false", header)
		}
	}
}

// ---- rotation dual-accept (plan's global constraint: the READ side ships
// now — verifyHopEitherKey and signingKey are what Task 3/4's request path
// calls once it has loaded both mirrored keys) --------------------------------

func TestSignHopPrefersNextKeyWhenPresent(t *testing.T) {
	current := []byte("current-key-current-key-current")
	next := []byte("next-key-next-key-next-key-next")
	if got := signingKey(current, next); !bytes.Equal(got, next) {
		t.Fatal("signingKey must prefer .next when it exists")
	}
	if got := signingKey(current, nil); !bytes.Equal(got, current) {
		t.Fatal("signingKey must fall back to current when there is no .next")
	}
}

func TestVerifyHopEitherKeyAcceptsSignaturesUnderCurrentOrNext(t *testing.T) {
	current := []byte("current-key-current-key-current")
	next := []byte("next-key-next-key-next-key-next-")
	wrong := []byte("wrong-key-wrong-key-wrong-key-00")
	now := time.Unix(1_766_000_000, 0)
	host := "app.example.com"

	// sign with .next -> verifies
	hNext := signHop(signingKey(current, next), host, now)
	if !verifyHopEitherKey(current, next, host, hNext, now) {
		t.Fatal("a signature made with .next must verify while .next exists")
	}

	// sign with old key while .next exists -> still verifies (dual-accept)
	hOld := signHop(current, host, now)
	if !verifyHopEitherKey(current, next, host, hOld, now) {
		t.Fatal("a signature made with the pre-rotation key must still verify while .next exists")
	}

	// wrong key -> refuses
	hWrong := signHop(wrong, host, now)
	if verifyHopEitherKey(current, next, host, hWrong, now) {
		t.Fatal("a signature made with neither key must refuse")
	}

	// no rotation in flight (next is nil): only current verifies.
	if !verifyHopEitherKey(current, nil, host, hOld, now) {
		t.Fatal("current key must verify with no rotation in flight")
	}
	if verifyHopEitherKey(current, nil, host, hNext, now) {
		t.Fatal("a .next signature must not verify once .next is gone")
	}
}

func TestLoadMeshKeysReadsBothMirroredObjects(t *testing.T) {
	ctx := context.Background()
	s := meshTestStore(t)

	// Before the housekeeper's first tick: neither object exists, and that
	// is quiet — not an error.
	current, next, err := loadMeshKeys(ctx, s)
	if err != nil {
		t.Fatalf("loadMeshKeys before minting: %v", err)
	}
	if current != nil || next != nil {
		t.Fatalf("loadMeshKeys before minting = (%x, %x), want (nil, nil)", current, next)
	}

	if err := mintMeshKey(ctx, s); err != nil {
		t.Fatal(err)
	}
	current, next, err = loadMeshKeys(ctx, s)
	if err != nil {
		t.Fatalf("loadMeshKeys after minting: %v", err)
	}
	if len(current) != meshKeyBytes {
		t.Fatalf("current key length = %d, want %d raw bytes", len(current), meshKeyBytes)
	}
	if next != nil {
		t.Fatal("next key must be nil outside a rotation window")
	}

	// A rotation in flight: .next mirrored alongside the current key.
	nextBody := []byte(hex.EncodeToString(bytes.Repeat([]byte{0xab}, meshKeyBytes)))
	if _, err := s.Put(ctx, meshKeyNextKey, nextBody, ""); err != nil {
		t.Fatal(err)
	}
	current, next, err = loadMeshKeys(ctx, s)
	if err != nil {
		t.Fatalf("loadMeshKeys during rotation: %v", err)
	}
	if len(current) != meshKeyBytes || len(next) != meshKeyBytes {
		t.Fatalf("key lengths = (%d, %d), want both %d", len(current), len(next), meshKeyBytes)
	}
}
