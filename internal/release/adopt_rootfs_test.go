package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// stagedRootfsManifest is a valid rootfs manifest as Plan 1's ship writes one:
// kind rootfs, the artifact under RootfsArtifactKey, and never under the
// binary key. (Named apart from Plan 1's rootfsManifest() fixture in the
// same package.)
func stagedRootfsManifest(t *testing.T, image []byte) *Manifest {
	t.Helper()
	sum := sha256.Sum256(image)
	return &Manifest{Schema: 1, App: "shop", Version: "v1", Kind: KindRootfs,
		Artifacts: map[string]Artifact{RootfsArtifactKey: {File: "rootfs.squashfs", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(image))}},
		Processes: map[string]Process{ProcessWeb: {Command: []string{"/app/serve"}}}}
}

// onArm64 makes this box a linux-arm64 one for the test, the one platform a
// rootfs release names (RootfsArtifactKey). Not parallel: adoptPlatform is a
// package var.
func onArm64(t *testing.T) {
	t.Helper()
	old := adoptPlatform
	adoptPlatform = "linux-arm64"
	t.Cleanup(func() { adoptPlatform = old })
}

// putArtifact puts body at the release's artifact key, as ship leaves it.
func putArtifact(t *testing.T, s Store, acct, app, ver, file string, body []byte) {
	t.Helper()
	if _, err := s.Put(context.Background(), ArtifactKey(acct, app, ver, file), body, ""); err != nil {
		t.Fatalf("put artifact: %v", err)
	}
}

// artifactReadCounter wraps a store and counts every Get or Open of a
// release's artifact (any key under a release that is not its manifest).
type artifactReadCounter struct {
	Store
	n atomic.Int64
}

func (c *artifactReadCounter) count(key string) {
	if strings.Contains(key, "/releases/") && !strings.HasSuffix(key, "/manifest.json") {
		c.n.Add(1)
	}
}

func (c *artifactReadCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.count(key)
	return c.Store.Get(ctx, key)
}

func (c *artifactReadCounter) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	c.count(key)
	return OpenObject(ctx, c.Store, key)
}

func countArtifactReads(s Store) (Store, func() int64) {
	c := &artifactReadCounter{Store: s}
	return c, c.n.Load
}

// C2: a box from before this feature looks up Artifacts[adoptPlatform]. On a
// rootfs manifest that key must not exist, so such a box stages nothing
// (stageFrom's "no build for this platform, skipping" branch), whatever
// else it understood. Pinned on the manifest shape, not on behaviour, so a
// later change that adds a "linux-arm64" entry to a rootfs manifest fails
// here before it reaches a box.
func TestRootfsManifestNeverCarriesTheBinaryArtifactKey(t *testing.T) {
	m := stagedRootfsManifest(t, []byte("squashfs"))
	if _, ok := m.Artifacts["linux-arm64"]; ok {
		t.Fatal("a rootfs manifest carries the binary key; an old box would stage the image as a binary")
	}
	if _, ok := m.Artifacts[adoptPlatform]; ok {
		t.Fatal("a rootfs manifest carries this box's binary key")
	}
	if validateManifest(m) != nil {
		t.Fatalf("fixture is not a valid rootfs manifest: %v", validateManifest(m))
	}
}

func TestBoxArtifactPicksTheKindsOwnKey(t *testing.T) {
	m := stagedRootfsManifest(t, []byte("squashfs"))
	if a, ok := m.BoxArtifact("linux-arm64"); !ok || a.File != "rootfs.squashfs" {
		t.Errorf("BoxArtifact(rootfs) = %+v %v", a, ok)
	}
	b := &Manifest{Kind: "binary", Artifacts: map[string]Artifact{"linux-arm64": {File: "shop"}, RootfsArtifactKey: {File: "rootfs.squashfs"}}}
	if a, ok := b.BoxArtifact("linux-arm64"); !ok || a.File != "shop" {
		t.Errorf("BoxArtifact(binary) = %+v %v", a, ok)
	}
	if _, ok := b.BoxArtifact("linux-amd64"); ok {
		t.Error("BoxArtifact found a build for a platform the manifest lacks")
	}
	if _, ok := m.BoxArtifact("linux-amd64"); ok {
		t.Error("BoxArtifact found an image for a platform the manifest lacks")
	}
	if rootfsArtifactKeyFor("linux-arm64") != RootfsArtifactKey {
		t.Errorf("rootfsArtifactKeyFor(linux-arm64) = %q, want %q", rootfsArtifactKeyFor("linux-arm64"), RootfsArtifactKey)
	}
	if !m.IsRootfs() || b.IsRootfs() {
		t.Error("IsRootfs does not follow Kind")
	}
}

// The image is staged where a binary is (contract deviation 3), hashed on
// the way in, and never executable.
func TestStageFromStagesTheImageAtTheVersionPathReadOnly(t *testing.T) {
	onArm64(t)
	image := []byte("not really a squashfs, but the bytes are the test")
	m := stagedRootfsManifest(t, image)
	optDir := t.TempDir()
	s := NewDirStore(t.TempDir())
	putArtifact(t, s, "bab", "shop", "v1", "rootfs.squashfs", image)
	raw, _ := json.Marshal(m)
	got, err := stageFrom(context.Background(), s, optDir, "bab", "shop", "v1", "shop.example.com", stageCheck{runtime: registry.RuntimeRootfsV1}, false, m, raw, false)
	if err != nil || got == nil {
		t.Fatalf("stageFrom: %v", err)
	}
	fi, err := os.Stat(VersionPath(optDir, "bab", "v1", "shop"))
	if err != nil {
		t.Fatalf("image not at the version path: %v", err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("image mode %o, want 0644 (an image is mounted, never executed)", fi.Mode().Perm())
	}
	if sum, _ := FileSHA256(VersionPath(optDir, "bab", "v1", "shop")); !strings.EqualFold(sum, m.Artifacts[RootfsArtifactKey].SHA256) {
		t.Error("staged bytes do not hash to the manifest's digest")
	}
	// Corrupt bytes are refused and nothing is left under the name.
	putArtifact(t, s, "bab", "shop", "v2", "rootfs.squashfs", []byte("tampered"))
	m2 := stagedRootfsManifest(t, image)
	m2.Version = "v2"
	raw2, _ := json.Marshal(m2)
	if _, err := stageFrom(context.Background(), s, optDir, "bab", "shop", "v2", "shop.example.com", stageCheck{runtime: registry.RuntimeRootfsV1}, false, m2, raw2, false); !errors.Is(err, errArtifactMismatch) {
		t.Fatalf("tampered image: err = %v, want errArtifactMismatch", err)
	}
	if _, err := os.Stat(VersionPath(optDir, "bab", "v2", "shop")); err == nil {
		t.Error("a tampered image was left staged")
	}
}

// A binary keeps its executable mode: the mode follows the kind.
func TestStageFromStagesABinaryExecutable(t *testing.T) {
	onArm64(t)
	body := []byte("a binary")
	sum := sha256.Sum256(body)
	m := &Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}}}
	optDir := t.TempDir()
	s := NewDirStore(t.TempDir())
	putArtifact(t, s, "bab", "shop", "v1", "linux-arm64", body)
	raw, _ := json.Marshal(m)
	if _, err := stageFrom(context.Background(), s, optDir, "bab", "shop", "v1", "shop.example.com", stageCheck{}, false, m, raw, false); err != nil {
		t.Fatalf("stageFrom: %v", err)
	}
	fi, err := os.Stat(VersionPath(optDir, "bab", "v1", "shop"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("binary mode %o, want 0755", fi.Mode().Perm())
	}
}

// Astra R2 finding 6, the stage half: a row stages only its own kind, and
// the refusal comes before a byte is downloaded.
func TestStageFromRefusesAReleaseOfTheOtherRuntime(t *testing.T) {
	onArm64(t)
	image := []byte("squashfs")
	rfs := stagedRootfsManifest(t, image)
	bin := &Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: rfs.Artifacts[RootfsArtifactKey].SHA256, Size: int64(len(image))}}}
	for _, c := range []struct {
		name, file, runtime string
		m                   *Manifest
	}{
		{"rootfs release, binary row", "rootfs.squashfs", "", rfs},
		{"binary release, rootfs row", "linux-arm64", registry.RuntimeRootfsV1, bin},
		{"rootfs release, unknown runtime", "rootfs.squashfs", "rootfs-v2", rfs},
	} {
		optDir := t.TempDir()
		s, reads := countArtifactReads(NewDirStore(t.TempDir()))
		putArtifact(t, s, "bab", "shop", "v1", c.file, image)
		raw, _ := json.Marshal(c.m)
		before := reads()
		if _, err := stageFrom(context.Background(), s, optDir, "bab", "shop", "v1", "shop.example.com", stageCheck{runtime: c.runtime}, false, c.m, raw, false); !errors.Is(err, errRuntimeMismatch) {
			t.Errorf("%s: err = %v, want errRuntimeMismatch", c.name, err)
		}
		if reads() != before {
			t.Errorf("%s: the artifact was read before the refusal", c.name)
		}
		if _, err := os.Lstat(VersionPath(optDir, "bab", "v1", "shop")); err == nil {
			t.Errorf("%s: something was staged", c.name)
		}
	}
}

// binaryRowOnV1 is the adopt pass's starting point for a binary row: v1, a
// binary, staged and live on host; v2 a rootfs release promoted onto the
// channel. It returns the image's bytes.
func binaryRowOnV1(t *testing.T, s Store, priv ed25519.PrivateKey, opt string, reg *registry.Registry, host string, settings bool) []byte {
	t.Helper()
	ctx := context.Background()
	shipRelease(t, s, "bab", "shop", "v1", adoptPlatform, []byte("good"))
	if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote v1: %v", err)
	}
	if err := StageArtifact(opt, "bab", "v1", "shop", []byte("good")); err != nil {
		t.Fatal(err)
	}
	if settings {
		settingsRoute(t, reg, host, "shop", "canary/x", UpdateSettings{Updates: UpdatesAuto, Channel: "canary/x", Pin: "v2"}, BuildStateCopy{Known: true})
	} else {
		addRoute(t, reg, host, "shop", "canary/x", false)
	}
	if err := pointLive(opt, host, "bab", "v1", "shop"); err != nil {
		t.Fatal(err)
	}
	image := []byte("a rootfs image")
	putRootfsRelease(t, s, "bab", "shop", "v2", image, false)
	if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v2"); err != nil {
		t.Fatalf("Promote v2: %v", err)
	}
	return image
}

// adoptPassOut runs one adopt pass, recording restarts, and returns what it
// printed.
func adoptPassOut(t *testing.T, reg *registry.Registry, s Store, pub ed25519.PublicKey, opt string, restarted *[]string, opts ...PassOption) string {
	t.Helper()
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(context.Background(), reg, s, pub, opt, func(h string) error {
			*restarted = append(*restarted, h)
			return nil
		}, opts...); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	return out.String()
}

// refusalLine is the printed line that names host, ver and the runtime
// refusal, or "".
func refusalLine(out, host, ver string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, host) && strings.Contains(l, ver) && strings.Contains(l, "runtime") {
			return l
		}
	}
	return ""
}

// Astra R2 finding 6, at the layer that receives the row: the adopt pass.
// A binary row whose channel moves to a rootfs release keeps serving what
// it has, whether the image would arrive by a fresh stage or from a copy
// already staged and verified on the box (stageAuthorized's retained-copy
// recovery, which never passes stageFrom's check).
func TestAdoptPassRefusesARootfsReleaseForABinaryRow(t *testing.T) {
	onArm64(t)
	const host = "shop.example.com"

	t.Run("fresh", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		priv, pub := testKeys(t)
		opt, reg := t.TempDir(), testRegistry(t)
		binaryRowOnV1(t, s, priv, opt, reg, host, false)
		var restarted []string
		out := adoptPassOut(t, reg, s, pub, opt, &restarted)
		if v, _ := LiveVersion(opt, host); v != "v1" {
			t.Errorf("live = %q, want v1", v)
		}
		if _, err := os.Lstat(VersionPath(opt, "bab", "v2", "shop")); err == nil {
			t.Error("the rootfs image was staged for a binary row")
		}
		if len(restarted) != 0 {
			t.Errorf("restarted = %v, want none", restarted)
		}
		if refusalLine(out, host, "v2") == "" {
			t.Errorf("no line names %s, v2 and the runtime:\n%s", host, out)
		}
	})

	t.Run("retained copy", func(t *testing.T) {
		ctx := context.Background()
		s := NewDirStore(t.TempDir())
		priv, pub := testKeys(t)
		opt, reg := t.TempDir(), testRegistry(t)
		image := binaryRowOnV1(t, s, priv, opt, reg, host, true)
		// The box already has v2's image and its sibling, verified; the record
		// is gone (promoted "before the feature"), so the pin's evidence is
		// the retained copy alone.
		raw, _, err := s.Get(ctx, ManifestKey("bab", "shop", "v2"))
		if err != nil {
			t.Fatal(err)
		}
		if err := StageArtifact(opt, "bab", "v2", "shop", image); err != nil {
			t.Fatal(err)
		}
		if err := StageManifest(opt, "bab", "v2", "shop", raw); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, PromotionRecordKey("bab", "shop", "v2")); err != nil {
			t.Fatal(err)
		}
		if id, _ := RetainedStaged(opt, "bab", "shop", "v2"); id == nil {
			t.Fatal("fixture: the retained copy does not verify, so this case would not reach the recovery path")
		}
		var restarted []string
		out := adoptPassOut(t, reg, s, pub, opt, &restarted, WithUpdateSettings(nil, nil, true))
		if !strings.Contains(out, "recovered from this box's verified staged copy") {
			t.Fatalf("the pass did not take the retained-copy path:\n%s", out)
		}
		if v, _ := LiveVersion(opt, host); v != "v1" {
			t.Errorf("live = %q, want v1", v)
		}
		if _, err := os.Lstat(VersionPath(opt, "bab", "v2", "shop")); err != nil {
			t.Errorf("the retained copy went away: %v", err)
		}
		if len(restarted) != 0 {
			t.Errorf("restarted = %v, want none", restarted)
		}
		if refusalLine(out, host, "v2") == "" {
			t.Errorf("no line names %s, v2 and the runtime:\n%s", host, out)
		}
	})
}

// The other direction: a rootfs row moving to a rootfs v2 stages it at the
// version path, read-only, with its sibling, and points it live.
func TestAdoptPassStagesARootfsReleaseForARootfsRow(t *testing.T) {
	onArm64(t)
	const host = "shop.example.com"
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	priv, pub := testKeys(t)
	opt, reg := t.TempDir(), testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "shop", Channel: "canary/x", Runtime: registry.RuntimeRootfsV1}); err != nil {
		t.Fatal(err)
	}
	var restarted []string
	putRootfsRelease(t, s, "bab", "shop", "v1", []byte("image one"), false)
	if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	adoptPassOut(t, reg, s, pub, opt, &restarted)
	if v, _ := LiveVersion(opt, host); v != "v1" {
		t.Fatalf("live = %q after the first pass, want v1", v)
	}
	image := []byte("image two")
	putRootfsRelease(t, s, "bab", "shop", "v2", image, false)
	if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	out := adoptPassOut(t, reg, s, pub, opt, &restarted)
	p := VersionPath(opt, "bab", "v2", "shop")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("v2 not staged: %v\n%s", err, out)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("image mode %o, want 0644", fi.Mode().Perm())
	}
	if sum, _ := FileSHA256(p); sum != etagOf(image) {
		t.Error("staged bytes do not hash to the manifest's rootfs artifact")
	}
	sib, err := ReadStagedManifest(opt, "bab", "v2", "shop")
	if err != nil || sib == nil || sib.Kind != KindRootfs {
		t.Errorf("staged sibling = %+v, %v; want a rootfs manifest", sib, err)
	}
	if v, _ := LiveVersion(opt, host); v != "v2" {
		t.Errorf("live = %q, want v2\n%s", v, out)
	}
}

// Preflight 1.6: the sibling is root's source of truth for a rootfs start,
// so a rootfs stage whose sibling cannot be written fails; a binary stage
// with the same fault still succeeds (best-effort, as today).
func TestStageFromFailsARootfsStageWhoseSiblingCannotBeWritten(t *testing.T) {
	onArm64(t)
	body := []byte("bytes")
	sum := sha256.Sum256(body)
	rfs := stagedRootfsManifest(t, body)
	bin := &Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}}}
	for _, c := range []struct {
		name, file, runtime string
		m                   *Manifest
		staged, wantErr     bool
	}{
		{"rootfs", "rootfs.squashfs", registry.RuntimeRootfsV1, rfs, false, true},
		{"binary", "linux-arm64", "", bin, false, false},
		// The staged-copy reuse path: the bytes are already there and verify.
		{"rootfs, staged copy", "rootfs.squashfs", registry.RuntimeRootfsV1, rfs, true, true},
		{"binary, staged copy", "linux-arm64", "", bin, true, false},
	} {
		optDir := t.TempDir()
		s := NewDirStore(t.TempDir())
		putArtifact(t, s, "bab", "shop", "v1", c.file, body)
		raw, _ := json.Marshal(c.m)
		if c.staged {
			if err := StageArtifact(optDir, "bab", "v1", "shop", body); err != nil {
				t.Fatal(err)
			}
		}
		// A directory where the sibling goes: the write's rename fails.
		sibDir := StagedManifestPath(optDir, "bab", "v1", "shop")
		if err := os.MkdirAll(sibDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sibDir, "occupied"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		var err error
		var out bytes.Buffer
		withCapturedStdout(t, &out, func() {
			_, err = stageFrom(context.Background(), s, optDir, "bab", "shop", "v1", "shop.example.com", stageCheck{runtime: c.runtime}, c.staged, c.m, raw, false)
		})
		switch {
		case c.wantErr && (err == nil || !strings.Contains(err.Error(), "sibling")):
			t.Errorf("%s: err = %v, want one naming the sibling", c.name, err)
		case !c.wantErr && err != nil:
			t.Errorf("%s: err = %v, want nil (the binary sibling is best-effort)", c.name, err)
		}
	}
}

// Preflight 1.7: retained-copy recovery finds a staged image by its own key,
// and only while its bytes still hash to the sibling's digest.
func TestRetainedStagedFindsAStagedRootfsImage(t *testing.T) {
	onArm64(t)
	opt := t.TempDir()
	image := []byte("a staged image")
	m := stagedRootfsManifest(t, image)
	raw, _ := json.Marshal(m)
	if err := StageArtifact(opt, "bab", "v1", "shop", image); err != nil {
		t.Fatal(err)
	}
	if err := StageManifest(opt, "bab", "v1", "shop", raw); err != nil {
		t.Fatal(err)
	}
	id, got := RetainedStaged(opt, "bab", "shop", "v1")
	if id == nil || got == nil {
		t.Fatal("RetainedStaged found no staged image")
	}
	if id.Digest != etagOf(image) {
		t.Errorf("digest = %q, want the image's sha256", id.Digest)
	}
	if !got.IsRootfs() {
		t.Error("the recovered manifest is not a rootfs one")
	}
	if err := os.WriteFile(VersionPath(opt, "bab", "v1", "shop"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if id, _ := RetainedStaged(opt, "bab", "shop", "v1"); id != nil {
		t.Error("RetainedStaged vouched for bytes that no longer match")
	}
}

// Preflight 1.7: the proof gate reads a rootfs release's digest, so an
// unproven image is held like an unproven binary.
func TestProofGateHoldsAnUnprovenRootfsRelease(t *testing.T) {
	onArm64(t)
	e := newProofEnv(t)
	image := []byte("bad image")
	// "new" becomes a rootfs release: its binary manifest goes, the image's
	// comes.
	if err := e.store.Delete(e.ctx, ManifestKey("bab", "console", "new")); err != nil {
		t.Fatal(err)
	}
	putRootfsRelease(t, e.store, "bab", "console", "new", image, false)
	if err := Promote(e.ctx, e.store, e.priv, "bab", "console", "canary/x", "new"); err != nil {
		t.Fatalf("Promote new: %v", err)
	}
	if err := e.reg.Delete(proofHost); err != nil {
		t.Fatal(err)
	}
	if err := e.reg.Upsert(registry.Route{Host: proofHost, Kind: "instance", App: "console", Channel: "canary/x", Runtime: registry.RuntimeRootfsV1}); err != nil {
		t.Fatal(err)
	}
	e.requireDev(t)
	out := e.pass(t, e.store)
	if !strings.Contains(out, "is not proven on dev; staying on old") {
		t.Fatalf("printed %q, want the not-proven line", out)
	}
	if e.live() != "old" {
		t.Errorf("live = %q, want old", e.live())
	}
	if w := e.gate.Waits(); len(w) != 1 || w[0].SHA256 != etagOf(image) {
		t.Errorf("waits = %+v, want one naming the image's sha256", w)
	}
}

func TestFleetOwnerKey(t *testing.T) {
	if got := FleetOwnerKey("acct1", "pi"); got != "accounts/acct1/fleets/pi.json" {
		t.Errorf("FleetOwnerKey = %q", got)
	}
}

// An image's sibling is what root validates its start against, so a staged
// image reused under an older same-name sibling naming another digest gets
// its own manifest written over it; when that write cannot happen, the
// stage fails rather than leave the image beside a manifest that does not
// describe it.
func TestStageFromReplacesAStaleRootfsSibling(t *testing.T) {
	onArm64(t)
	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only version dir this test relies on")
	}
	image := []byte("the image")
	m := stagedRootfsManifest(t, image)
	raw, _ := json.Marshal(m)
	older, _ := json.Marshal(stagedRootfsManifest(t, []byte("an older image under the same name")))
	optDir := t.TempDir()
	s := NewDirStore(t.TempDir())
	putArtifact(t, s, "bab", "shop", "v1", RootfsArtifactFile, image)
	if err := StageArtifact(optDir, "bab", "v1", "shop", image); err != nil {
		t.Fatal(err)
	}
	stale := func() {
		t.Helper()
		if err := StageManifest(optDir, "bab", "v1", "shop", older); err != nil {
			t.Fatal(err)
		}
	}
	stage := func() error {
		var err error
		var out bytes.Buffer
		withCapturedStdout(t, &out, func() {
			_, err = stageFrom(context.Background(), s, optDir, "bab", "shop", "v1", "shop.example.com", stageCheck{runtime: registry.RuntimeRootfsV1}, true, m, raw, false)
		})
		return err
	}

	stale()
	if err := stage(); err != nil {
		t.Fatalf("stageFrom over a stale sibling: %v", err)
	}
	sib, err := ReadStagedManifest(optDir, "bab", "v1", "shop")
	if err != nil || sib == nil || sib.Artifacts[RootfsArtifactKey].SHA256 != m.Artifacts[RootfsArtifactKey].SHA256 {
		t.Fatalf("sibling after the stage = %+v, %v; want the image's own manifest", sib, err)
	}

	stale()
	dir := filepath.Dir(VersionPath(optDir, "bab", "v1", "shop"))
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if err := stage(); err == nil || !errors.Is(err, errArtifactMismatch) || !strings.Contains(err.Error(), "sibling") {
		t.Fatalf("stale sibling that cannot be replaced: err = %v, want a sibling error wrapping errArtifactMismatch", err)
	}
}

// A stale sibling naming the SAME image digest but another process
// declaration or jit is still stale: root takes the processes and jit from
// the sibling, so the reused image's sibling must be exactly the authorised
// manifest's bytes. A sibling the stage cannot replace fails the stage,
// even when its digest matches (Astra census escalation 3, task 11 fix F1).
func TestStageFromRequiresARootfsSiblingEqualToTheAuthorisedManifest(t *testing.T) {
	onArm64(t)
	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only version dir this test relies on")
	}
	image := []byte("the image")
	m := stagedRootfsManifest(t, image)
	m.JIT = true
	m.Processes = map[string]Process{ProcessWeb: {Command: []string{"/app/serve", "--fast"}}}
	raw, _ := json.Marshal(m)
	// The same image digest, the old process declaration and no jit.
	older, _ := json.Marshal(stagedRootfsManifest(t, image))
	for _, staged := range []bool{true, false} {
		optDir := t.TempDir()
		s := NewDirStore(t.TempDir())
		putArtifact(t, s, "bab", "shop", "v1", RootfsArtifactFile, image)
		if err := StageArtifact(optDir, "bab", "v1", "shop", image); err != nil {
			t.Fatal(err)
		}
		stale := func() {
			t.Helper()
			if err := StageManifest(optDir, "bab", "v1", "shop", older); err != nil {
				t.Fatal(err)
			}
		}
		chk := stageCheck{runtime: registry.RuntimeRootfsV1}
		if staged {
			// The pass's verified map already vouches for the bytes, so the
			// reuse closure runs without rehashing.
			chk.verified = map[string]string{VersionPath(optDir, "bab", "v1", "shop"): m.Artifacts[RootfsArtifactKey].SHA256}
		}
		stage := func() error {
			var err error
			var out bytes.Buffer
			withCapturedStdout(t, &out, func() {
				_, err = stageFrom(context.Background(), s, optDir, "bab", "shop", "v1", "shop.example.com", chk, true, m, raw, false)
			})
			return err
		}

		stale()
		if err := stage(); err != nil {
			t.Fatalf("verified=%v: stageFrom over a same-digest stale sibling: %v", staged, err)
		}
		if cur, err := os.ReadFile(StagedManifestPath(optDir, "bab", "v1", "shop")); err != nil || !bytes.Equal(cur, raw) {
			t.Fatalf("verified=%v: sibling after the stage = %q, %v; want the authorised manifest's bytes", staged, cur, err)
		}

		stale()
		dir := filepath.Dir(VersionPath(optDir, "bab", "v1", "shop"))
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		err := stage()
		_ = os.Chmod(dir, 0o755)
		if err == nil || !strings.Contains(err.Error(), "sibling") {
			t.Fatalf("verified=%v: same-digest stale sibling that cannot be replaced: err = %v, want a sibling error", staged, err)
		}
	}
}

// Task 11 fix E1, the invariant through stageAuthorized: for a rootfs
// version, every path that hands back a staged identity (a fresh download,
// the staged copy reused, retained-copy recovery) yields a sibling
// byte-equal to the manifest the record just authorised. A retained copy
// whose sibling is known to conflict with it (the same image digest,
// another jit and process declaration, its replacement failed) is refused,
// never recovered; with no record readable, nothing conflicts and the
// verified copy is still recovered (Astra round 1 finding 7's rule).
func TestStageAuthorizedNeverRecoversARootfsSiblingTheRecordContradicts(t *testing.T) {
	onArm64(t)
	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only version dir this test relies on")
	}
	ctx := context.Background()
	priv, pub := testKeys(t)
	image := []byte("the image")
	setup := func(t *testing.T) (Store, string, []byte) {
		t.Helper()
		s := NewDirStore(t.TempDir())
		putArtifact(t, s, "bab", "shop", "v1", RootfsArtifactFile, image)
		m := stagedRootfsManifest(t, image)
		m.JIT = true
		m.Processes = map[string]Process{ProcessWeb: {Command: []string{"/app/serve", "--fast"}}}
		raw, _ := json.Marshal(m)
		if _, err := s.Put(ctx, ManifestKey("bab", "shop", "v1"), raw, ""); err != nil {
			t.Fatal(err)
		}
		if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v1"); err != nil {
			t.Fatal(err)
		}
		opt := t.TempDir()
		if err := StageArtifact(opt, "bab", "v1", "shop", image); err != nil {
			t.Fatal(err)
		}
		// The box's sibling: the same image, the old declaration, no jit.
		older, _ := json.Marshal(stagedRootfsManifest(t, image))
		if err := StageManifest(opt, "bab", "v1", "shop", older); err != nil {
			t.Fatal(err)
		}
		return s, opt, raw
	}
	stage := func(s Store, opt string) (*Manifest, error) {
		var m *Manifest
		var err error
		var out bytes.Buffer
		withCapturedStdout(t, &out, func() {
			m, err = stageAuthorized(ctx, s, pub, opt, "bab", "shop", "v1", "shop.example.com", stageCheck{runtime: registry.RuntimeRootfsV1})
		})
		return m, err
	}

	// The replacement fails: no identity, the error surfaced.
	s, opt, _ := setup(t)
	dir := filepath.Dir(VersionPath(opt, "bab", "v1", "shop"))
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	m, err := stage(s, opt)
	_ = os.Chmod(dir, 0o755)
	if err == nil || m != nil || !strings.Contains(err.Error(), "sibling") {
		t.Fatalf("a retained sibling the record contradicts: m = %+v, err = %v; want no manifest and the sibling error", m, err)
	}

	// The same conflict when the manifest cannot be fetched: the record
	// names a digest the retained sibling does not hash to, so it is not
	// recovered either.
	s, opt, _ = setup(t)
	blip := failingGets{Store: s, fail: map[string]bool{ManifestKey("bab", "shop", "v1"): true}, err: errors.New("s3: 503 slow down")}
	if m, err := stage(blip, opt); err == nil || m != nil {
		t.Fatalf("manifest GET fails, retained sibling conflicts with the record: m = %+v, err = %v; want a refusal", m, err)
	}

	// Writable: the sibling becomes the authorised bytes.
	s, opt, raw := setup(t)
	if m, err := stage(s, opt); err != nil || m == nil || !m.JIT {
		t.Fatalf("writable: m = %+v, err = %v; want the authorised manifest", m, err)
	}
	if cur, err := os.ReadFile(StagedManifestPath(opt, "bab", "v1", "shop")); err != nil || !bytes.Equal(cur, raw) {
		t.Fatalf("writable: sibling = %q, %v; want the authorised bytes", cur, err)
	}
	// Now consistent: with the manifest GET failing, the retained copy
	// agrees with the record and is recovered.
	blip = failingGets{Store: s, fail: map[string]bool{ManifestKey("bab", "shop", "v1"): true}, err: errors.New("s3: 503 slow down")}
	if m, err := stage(blip, opt); err != nil || m == nil || !m.JIT {
		t.Fatalf("consistent retained copy, manifest GET fails: m = %+v, err = %v; want it recovered", m, err)
	}
	// No record readable: nothing contradicts the verified copy.
	blip = failingGets{Store: s, fail: map[string]bool{PromotionRecordKey("bab", "shop", "v1"): true}, err: errors.New("s3: 503 slow down")}
	if m, err := stage(blip, opt); err != nil || m == nil {
		t.Fatalf("record GET fails, verified copy: m = %+v, err = %v; want it recovered", m, err)
	}
}

// Controller ruling R-a (task 11 fix E5): a rootfs version reached through
// ensureStagedChecked's no-digest fallback (a pointer with no digest, or a
// held stage with want "", and a manifest fetch that fails) is refused,
// never handed back from the sibling on disk: rootfs staging needs the
// authorised bytes (stageFrom) or the record-based retained recovery. A
// binary keeps today's fallback.
func TestNoDigestFallbackRefusesARootfsSibling(t *testing.T) {
	onArm64(t)
	const host = "shop.example.com"
	ctx := context.Background()
	blip := errors.New("s3: 503 slow down")

	t.Run("adopt pass", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		priv, pub := testKeys(t)
		opt, reg := t.TempDir(), testRegistry(t)
		if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "shop", Channel: "canary/x", Runtime: registry.RuntimeRootfsV1}); err != nil {
			t.Fatal(err)
		}
		var restarted []string
		putRootfsRelease(t, s, "bab", "shop", "v1", []byte("image one"), false)
		if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v1"); err != nil {
			t.Fatal(err)
		}
		adoptPassOut(t, reg, s, pub, opt, &restarted)
		if v, _ := LiveVersion(opt, host); v != "v1" {
			t.Fatalf("live = %q after the first pass, want v1", v)
		}
		// v2's image and sibling are on the box already; its pointer has no
		// digest (the marker is off) and its manifest cannot be fetched.
		image := []byte("image two")
		raw := putRootfsRelease(t, s, "bab", "shop", "v2", image, false)
		if err := Promote(ctx, s, priv, "bab", "shop", "canary/x", "v2"); err != nil {
			t.Fatal(err)
		}
		if p, err := Channel(ctx, s, pub, "bab", "shop", "canary/x"); err != nil || p.DigestOf("v2") != "" {
			t.Fatalf("fixture: the pointer carries a digest (%v), so this would not reach the fallback", err)
		}
		if err := StageArtifact(opt, "bab", "v2", "shop", image); err != nil {
			t.Fatal(err)
		}
		if err := StageManifest(opt, "bab", "v2", "shop", raw); err != nil {
			t.Fatal(err)
		}
		failing := failingGets{Store: s, fail: map[string]bool{ManifestKey("bab", "shop", "v2"): true}, err: blip}
		out := adoptPassOut(t, reg, failing, pub, opt, &restarted)
		if v, _ := LiveVersion(opt, host); v != "v1" {
			t.Errorf("live = %q, want v1: the rootfs sibling was handed back on a failed manifest fetch\n%s", v, out)
		}
		if !strings.Contains(out, "v2") || !strings.Contains(out, "rootfs") {
			t.Errorf("no line names v2 and the rootfs refusal:\n%s", out)
		}
	})

	t.Run("held stage", func(t *testing.T) {
		s := NewDirStore(t.TempDir())
		opt := t.TempDir()
		image := []byte("held image")
		raw := putRootfsRelease(t, s, "bab", "shop", "v3", image, false)
		if err := StageArtifact(opt, "bab", "v3", "shop", image); err != nil {
			t.Fatal(err)
		}
		if err := StageManifest(opt, "bab", "v3", "shop", raw); err != nil {
			t.Fatal(err)
		}
		failing := failingGets{Store: s, fail: map[string]bool{ManifestKey("bab", "shop", "v3"): true}, err: blip}
		var m *Manifest
		var err error
		var out bytes.Buffer
		withCapturedStdout(t, &out, func() {
			m, err = materializeHeldStage(ctx, failing, opt, "bab", "shop", "v3", host, "")
		})
		if err == nil || m != nil {
			t.Fatalf("held stage, want \"\": m = %+v, err = %v; want a refusal", m, err)
		}
		// A binary's fallback is unchanged: its sibling is handed back.
		shipRelease(t, s, "bab", "km", "v4", adoptPlatform, []byte("bin"))
		binRaw, _, _ := s.Get(ctx, ManifestKey("bab", "km", "v4"))
		if err := StageArtifact(opt, "bab", "v4", "km", []byte("bin")); err != nil {
			t.Fatal(err)
		}
		if err := StageManifest(opt, "bab", "v4", "km", binRaw); err != nil {
			t.Fatal(err)
		}
		failing.fail[ManifestKey("bab", "km", "v4")] = true
		withCapturedStdout(t, &out, func() {
			m, err = materializeHeldStage(ctx, failing, opt, "bab", "km", "v4", host, "")
		})
		if err != nil || m == nil || m.IsRootfs() {
			t.Fatalf("binary fallback: m = %+v, err = %v; want its sibling", m, err)
		}
	})
}

// byteCountingStore counts the bytes read from every streamed object.
type byteCountingStore struct {
	Store
	n atomic.Int64
}

type countedReader struct {
	io.ReadCloser
	n *atomic.Int64
}

func (r countedReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.n.Add(int64(n))
	return n, err
}

func (c *byteCountingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	rc, etag, err := OpenObject(ctx, c.Store, key)
	if err != nil {
		return nil, "", err
	}
	return countedReader{rc, &c.n}, etag, nil
}

// A store serving more bytes than the manifest names is read for at most
// one byte past that size, and the stage fails on the hash, so an oversized
// object never fills the version store.
func TestStageFromBoundsTheDownloadByTheManifestSize(t *testing.T) {
	onArm64(t)
	body := []byte("the bytes the manifest names")
	oversized := append(append([]byte{}, body...), bytes.Repeat([]byte{'x'}, 1<<20)...)
	sum := sha256.Sum256(body)
	rfs := stagedRootfsManifest(t, body)
	bin := &Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}}}
	for _, c := range []struct {
		name, file, runtime string
		m                   *Manifest
	}{
		{"rootfs", RootfsArtifactFile, registry.RuntimeRootfsV1, rfs},
		{"binary", "linux-arm64", "", bin},
	} {
		optDir := t.TempDir()
		s := &byteCountingStore{Store: NewDirStore(t.TempDir())}
		putArtifact(t, s, "bab", "shop", "v1", c.file, oversized)
		raw, _ := json.Marshal(c.m)
		_, err := stageFrom(context.Background(), s, optDir, "bab", "shop", "v1", "shop.example.com", stageCheck{runtime: c.runtime}, false, c.m, raw, false)
		if !errors.Is(err, errArtifactMismatch) {
			t.Errorf("%s: err = %v, want errArtifactMismatch", c.name, err)
		}
		if got, max := s.n.Load(), int64(len(body))+1; got > max {
			t.Errorf("%s: read %d bytes of the stream, want at most %d", c.name, got, max)
		}
		if _, err := os.Lstat(VersionPath(optDir, "bab", "v1", "shop")); err == nil {
			t.Errorf("%s: the oversized object was staged", c.name)
		}
	}
}
