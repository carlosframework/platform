package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatelessManifestCompatibility(t *testing.T) {
	oldJSON := []byte(`{"schema":1,"app":"shop","version":"v1","kind":"binary","artifacts":{}}`)
	var legacy Manifest
	if err := json.Unmarshal(oldJSON, &legacy); err != nil {
		t.Fatal(err)
	}
	legacyJSON, _ := json.Marshal(legacy)
	if legacy.Stateless || !bytes.Equal(oldJSON, legacyJSON) {
		t.Fatal("legacy manifest changed")
	}
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	m := Manifest{App: "shop", Version: "v1", Kind: "binary", Stateless: true, Artifacts: map[string]Artifact{adoptPlatform: {File: "shop"}}}
	files := map[string][]byte{adoptPlatform: []byte("binary")}
	if err := Ship(ctx, s, "bab", m, files); err != nil {
		t.Fatal(err)
	}
	got, err := GetManifest(ctx, s, "bab", "shop", "v1")
	if err != nil || !got.Stateless {
		t.Fatalf("GetManifest = %v, %v", got, err)
	}
	if err := Ship(ctx, s, "bab", m, files); err != nil {
		t.Fatal(err)
	}

	opt := t.TempDir()
	if staged, err := ensureStagedChecked(ctx, s, opt, "bab", "shop", "v1", "shop.example.com", stageCheck{}); err != nil || !staged.Stateless {
		t.Fatalf("stage: %v %v", staged, err)
	}
	staged, err := ReadStagedManifest(opt, "bab", "v1", "shop")
	if err != nil || !staged.Stateless {
		t.Fatalf("staged sibling: %v %v", staged, err)
	}
	id := StagedIdentity{Version: "v1", StagedPath: VersionPath(opt, "bab", "v1", "shop"), Digest: got.Artifacts[adoptPlatform].SHA256}
	if yes, err := CanonicalStateless(ctx, s, "bab", "shop", id); err != nil || !yes {
		t.Fatalf("canonical: %v %v", yes, err)
	}
	_, raw, err := GetManifestRaw(ctx, s, "bab", "shop", "v1")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if digest, err := CanonicalManifestDigest(ctx, s, "bab", "shop", "v1"); err != nil || digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest digest: %s %v", digest, err)
	}
	priv, pub := testKeys(t)
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	other := m
	other.Version = "v2"
	if err := Ship(ctx, s, "bab", other, files); err != nil {
		t.Fatal(err)
	}
	if err := Promote(ctx, s, priv, "bab", "shop", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	markerOn(t, s, priv, "bab")
	signer := RootSigner(priv)
	plan, err := signer.PlanResign(ctx, s, "bab", "shop", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if err := signer.Resign(ctx, s, plan, "ops@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := Rollback(ctx, s, priv, "bab", "shop", "stable"); err != nil {
		t.Fatal(err)
	}
	ptr, err := Channel(ctx, s, pub, "bab", "shop", "stable")
	if err != nil {
		t.Fatal(err)
	}
	rolled, err := GetManifest(ctx, s, "bab", "shop", ptr.Version)
	if err != nil || !rolled.Stateless || ptr.Version != "v1" {
		t.Fatalf("rollback: %v %v", rolled, err)
	}
	m.Stateless = false
	if err := Ship(ctx, s, "bab", m, files); !errors.Is(err, ErrStorageDeclarationConflict) {
		t.Fatalf("storage declaration conflict: %v", err)
	}
}
func TestStatelessFloorsArePinned(t *testing.T) {
	if StatelessRuntimeFloor != "v0.34.0" || StatelessReplicasFloor != "v0.35.0" {
		t.Fatal("stateless floors changed")
	}
}

func TestCanonicalStatelessRefusesUnverifiedEvidence(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	body := []byte("binary")
	m := Manifest{App: "shop", Version: "v1", Kind: "binary", Stateless: true, Artifacts: map[string]Artifact{adoptPlatform: {File: "shop"}}}
	if err := Ship(ctx, s, "bab", m, map[string][]byte{adoptPlatform: body}); err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/shop"
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	id := StagedIdentity{Version: "v1", StagedPath: path, Digest: etagOf(body)}
	for _, tc := range []struct {
		name  string
		store Store
		id    StagedIdentity
	}{
		{"missing canonical", NewDirStore(t.TempDir()), id},
		{"unreadable canonical", unreadableStore{s}, id},
		{"wrong retained digest", s, StagedIdentity{Version: "v1", StagedPath: path, Digest: strings.Repeat("0", 64)}},
		{"missing path", s, StagedIdentity{Version: "v1", Digest: id.Digest}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if yes, err := CanonicalStateless(ctx, tc.store, "bab", "shop", tc.id); err == nil || yes {
				t.Fatalf("accepted unverifiable identity: %v %v", yes, err)
			}
			if yes, digest, err := CanonicalStatelessDigest(ctx, tc.store, "bab", "shop", tc.id); err == nil || yes || digest != "" {
				t.Fatalf("returned target for unverifiable identity: %v %q %v", yes, digest, err)
			}
		})
	}
	// Matching retained bytes must also match the canonical artifact.
	alternate := []byte("other binary")
	if err := os.WriteFile(path, alternate, 0600); err != nil {
		t.Fatal(err)
	}
	id.Digest = etagOf(alternate)
	if yes, err := CanonicalStateless(ctx, s, "bab", "shop", id); err == nil || yes {
		t.Fatalf("accepted different canonical artifact: %v %v", yes, err)
	}
}
func TestStatelessRootfsCompatibility(t *testing.T) {
	onArm64(t)
	for _, hibernate := range []bool{false, true} {
		s := NewDirStore(t.TempDir())
		m := rootfsManifest()
		m.Hibernate, m.Stateless = hibernate, true
		m.Artifacts = map[string]Artifact{RootfsArtifactKey: {File: RootfsArtifactFile}}
		files := map[string][]byte{RootfsArtifactKey: []byte("image")}
		if err := Ship(context.Background(), s, "bab", *m, files); err != nil {
			t.Fatal(err)
		}
		opt := t.TempDir()
		got, err := ensureStagedChecked(context.Background(), s, opt, "bab", "shop", m.Version, "shop.example.com", stageCheck{runtime: "rootfs-v1"})
		if err != nil || !got.Stateless {
			t.Fatalf("rootfs stage: %v %v", got, err)
		}
	}
}

func TestStatelessShipConflictKeepsManifest(t *testing.T) {
	for _, spooled := range []bool{false, true} {
		for _, stateless := range []bool{false, true} {
			t.Run(fmt.Sprintf("spooled=%t/stateless=%t", spooled, stateless), func(t *testing.T) {
				ctx := context.Background()
				s := NewDirStore(t.TempDir())
				m := rootfsManifest()
				m.Stateless = stateless
				m.Artifacts = map[string]Artifact{RootfsArtifactKey: {File: RootfsArtifactFile}}
				body := []byte("image")
				path := filepath.Join(t.TempDir(), RootfsArtifactFile)
				if err := os.WriteFile(path, body, 0600); err != nil {
					t.Fatal(err)
				}
				ship := func() error {
					if spooled {
						return ShipSpooled(ctx, s, "bab", *m, map[string]string{RootfsArtifactKey: path})
					}
					return Ship(ctx, s, "bab", *m, map[string][]byte{RootfsArtifactKey: body})
				}
				if err := ship(); err != nil {
					t.Fatal(err)
				}
				_, before, err := GetManifestRaw(ctx, s, "bab", m.App, m.Version)
				if err != nil {
					t.Fatal(err)
				}
				m.Stateless = !stateless
				if err := ship(); !errors.Is(err, ErrStorageDeclarationConflict) {
					t.Fatalf("storage declaration conflict: %v", err)
				}
				got, after, err := GetManifestRaw(ctx, s, "bab", m.App, m.Version)
				if err != nil || got.Stateless != stateless || !bytes.Equal(before, after) {
					t.Fatalf("conflict changed served manifest: %v %v", got, err)
				}
			})
		}
	}
}
