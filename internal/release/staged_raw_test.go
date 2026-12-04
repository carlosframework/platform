package release

import (
	"bytes"
	"context"
	"os"
	"testing"
)

func TestGetManifestRawReturnsTheBytesItParsed(t *testing.T) {
	s := NewDirStore(t.TempDir())
	raw := putRawRelease(t, s, "bab", "km", "v1", []byte("bin"), `"swap":"hold","from_a_newer_shipper":{"x":1},`)
	m, got, err := GetManifestRaw(context.Background(), s, "bab", "km", "v1")
	if err != nil {
		t.Fatalf("GetManifestRaw: %v", err)
	}
	if !bytes.Equal(got, raw) || m.Swap != DemandHold {
		t.Fatalf("GetManifestRaw = %+v, %s; want the stored bytes and swap hold", m, got)
	}
}

// Spec §4.2: copies staged from now on are lossless. A field this binary does
// not know survives in the sibling.
func TestStagedSiblingKeepsTheCanonicalBytes(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	opt := t.TempDir()
	raw := putRawRelease(t, s, "bab", "km", "v1", []byte("bin"), `"swap":"hold","from_a_newer_shipper":{"x":1},`)
	if _, err := ensureStagedChecked(ctx, s, opt, "bab", "km", "v1", "h.example.com", stageCheck{}); err != nil {
		t.Fatalf("ensureStaged: %v", err)
	}
	got, err := os.ReadFile(StagedManifestPath(opt, "bab", "v1", "km"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("staged sibling is not the canonical bytes:\n got %s\nwant %s", got, raw)
	}
	m, err := ReadStagedManifest(opt, "bab", "v1", "km")
	if err != nil || m == nil || m.Swap != DemandHold {
		t.Fatalf("ReadStagedManifest = %+v, %v; want the canonical manifest back", m, err)
	}
}

func TestBackfilledSiblingKeepsTheCanonicalBytes(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	opt := t.TempDir()
	raw := putRawRelease(t, s, "bab", "km", "v1", []byte("bin"), `"from_a_newer_shipper":true,`)
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("bin")); err != nil {
		t.Fatal(err)
	}
	backfillManifest(ctx, s, opt, "bab", "km", "v1", "h.example.com")
	got, err := os.ReadFile(StagedManifestPath(opt, "bab", "v1", "km"))
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("back-filled sibling = %s, %v; want the canonical bytes %s", got, err, raw)
	}
}
