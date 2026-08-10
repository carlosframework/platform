package host

import (
	"context"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// stampKey writes key into the DirStore and pins its mtime, versions_test's
// modStamp recipe (that helper is package release; this is the host-side twin).
func stampKey(t *testing.T, s *release.DirStore, dir, key string, mod time.Time) {
	t.Helper()
	if _, err := s.Put(context.Background(), key, []byte(`x`), ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, filepath.FromSlash(key)), mod, mod); err != nil {
		t.Fatal(err)
	}
}

func retentionKeys(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	seedB64, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seedB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	return priv, pub
}

func TestRetentionPassPrunesEligibleAndProtectsBoxPins(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := release.NewDirStore(dir)
	now := time.Now()
	base := now.Add(-30 * 24 * time.Hour)
	vname := func(i int) string { return "v" + string(rune('0'+i/10)) + string(rune('0'+i%10)) }
	for i := 1; i <= 25; i++ {
		stampKey(t, s, dir, release.ManifestKey("bab", "kass", vname(i)), base.Add(time.Duration(i)*time.Hour))
		stampKey(t, s, dir, release.ArtifactKey("bab", "kass", vname(i), "linux-arm64"), base.Add(time.Duration(i)*time.Hour))
	}
	_, pub := retentionKeys(t)
	if err := release.SetRetention(ctx, s, "bab", "kass", 20, "test", now); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	// This box runs kass at v03 (previous v02): both are pins, even though
	// both rank outside keep-20.
	if err := reg.Upsert(registry.Route{
		Host: "kass.example.com", Kind: "instance", App: "kass", Account: "bab",
		Version: "v03", PrevVersion: "v02", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}

	if err := retentionPass(ctx, s, pub, reg); err != nil {
		t.Fatal(err)
	}

	// keep-20 protects v06..v25; pins protect v02, v03 → v01, v04, v05 gone.
	for _, gone := range []string{"v01", "v04", "v05"} {
		if _, _, err := s.Get(ctx, release.ManifestKey("bab", "kass", gone)); err == nil {
			t.Fatalf("%s still present, want pruned", gone)
		}
	}
	for _, kept := range []string{"v02", "v03", "v06", "v25"} {
		if _, _, err := s.Get(ctx, release.ManifestKey("bab", "kass", kept)); err != nil {
			t.Fatalf("%s pruned, want kept: %v", kept, err)
		}
	}
}

func TestRetentionPassSkipsAppsWithoutAPolicy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := release.NewDirStore(dir)
	base := time.Now().Add(-30 * 24 * time.Hour)
	for i := 1; i <= 25; i++ {
		v := "v" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		stampKey(t, s, dir, release.ManifestKey("bab", "kass", v), base.Add(time.Duration(i)*time.Hour))
	}
	_, pub := retentionKeys(t)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(registry.Route{
		Host: "kass.example.com", Kind: "instance", App: "kass", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}
	if err := retentionPass(ctx, s, pub, reg); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, release.ManifestKey("bab", "kass", "v01")); err != nil {
		t.Fatalf("no policy, yet v01 was pruned: %v", err)
	}
}
