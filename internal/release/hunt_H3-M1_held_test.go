package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// huntHeldBox is the fresh box a move's held stage runs on: an empty opt
// dir, empty ratchet dirs, the require flag off. It ships and promotes v1 of
// bab/km with the account's digest marker off (the default), so the signed
// pointer carries no digest and the promotion record Promote wrote is the
// only binding of v1's name to its bytes. The route is a held row: the
// account, the app and the move that holds it.
func huntHeldBox(t *testing.T) (ctx context.Context, s *DirStore, pub []byte, rat *DigestRatchet, opt string, rt registry.Route) {
	t.Helper()
	ctx = context.Background()
	s = NewDirStore(t.TempDir())
	priv, pub := testKeys(t)
	opt = t.TempDir()
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("the bytes the publisher shipped"))
	if err := Promote(ctx, s, priv, "bab", "km", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	p, err := Channel(ctx, s, pub, "bab", "km", "canary/x")
	if err != nil {
		t.Fatal(err)
	}
	if p.Digest != "" || p.CarriesDigests() {
		t.Fatalf("setup: marker off still produced a digest %q", p.Digest)
	}
	if rec, err := ReadPromotionRecord(ctx, s, pub, "bab", "km", "v1"); err != nil || rec.ManifestDigest != manifestDigestOf(t, s, "bab", "km", "v1") {
		t.Fatalf("setup: promotion record %+v, %v", rec, err)
	}
	rat = NewDigestRatchet(filepath.Join(t.TempDir(), "root-marks"), []string{filepath.Join(t.TempDir(), "edge-marks")}, false)
	rt = registry.Route{Host: "a.example.com", Kind: "instance", Account: "bab", App: "km", HoldOp: "op-1"}
	return ctx, s, pub, rat, opt, rt
}

// huntDropRecord removes v1's promotion record: a head promoted before
// records existed, or one a bucket writer deleted. The signed pointer still
// names v1, so HeldAuthorized admits the build on the pointer's word alone.
func huntDropRecord(t *testing.T, ctx context.Context, s *DirStore) {
	t.Helper()
	if err := s.Delete(ctx, PromotionRecordKey("bab", "km", "v1")); err != nil {
		t.Fatal(err)
	}
}

// huntHeldEntries are the held stage's entry points below the relay: the
// agent's publication (MaterializeHeld) and the claim path's verified stage
// (StageHeldVerified). Both run stageHeld.
var huntHeldEntries = map[string]func(ctx context.Context, s Store, pub []byte, rat *DigestRatchet, opt string, rt registry.Route, gate *ProofGate) (*Manifest, error){
	"MaterializeHeld": func(ctx context.Context, s Store, pub []byte, rat *DigestRatchet, opt string, rt registry.Route, gate *ProofGate) (*Manifest, error) {
		return MaterializeHeld(ctx, s, pub, rat, opt, rt, "v1", gate, openGuard)
	},
	"StageHeldVerified": func(ctx context.Context, s Store, pub []byte, rat *DigestRatchet, opt string, rt registry.Route, gate *ProofGate) (*Manifest, error) {
		return StageHeldVerified(ctx, s, pub, rat, opt, rt, "v1", gate)
	},
}

// H3-M1 third path: the held stage (HeldAuthorized -> stageHeld) binds a
// digestless held pointer to its promotion record when the record is there,
// but with the record ABSENT it admitted the build on the pointer's word and
// handed want "" to the unbound stage, which took whatever manifest and
// artifact the bucket held under the version. A bucket writer deletes the
// record and swaps manifest+artifact; the signed pointer is untouched; a
// fresh box has no retained copy. SECURE expectation: refused, nothing
// downloaded, nothing staged, live/<host> untouched, through every entry.
func TestHunt_H3_M1_HeldMaterializeRefusesNoRecordSwap(t *testing.T) {
	for name, entry := range huntHeldEntries {
		t.Run(name, func(t *testing.T) {
			ctx, s, pub, rat, opt, rt := huntHeldBox(t)
			huntDropRecord(t, ctx, s)
			evil := []byte("bytes nobody promoted")
			huntReplaceRelease(t, s, "bab", "km", "v1", evil)
			rec := &heldRecordingStore{Store: s}

			var out bytes.Buffer
			var m *Manifest
			var err error
			withCapturedStdout(t, &out, func() {
				m, err = entry(ctx, rec, pub, rat, opt, rt, offGate(t))
			})
			staged, rerr := os.ReadFile(VersionPath(opt, "bab", "v1", "km"))
			live, _ := LiveVersion(opt, rt.Host)
			if err == nil || rerr == nil || bytes.Equal(staged, evil) || live == "v1" {
				t.Fatalf("H3-M1 (%s): digestless held pointer with no promotion record admitted substituted bytes on a fresh box: err=%v manifest=%+v staged=%q live=%q\n%s",
					name, err, m, staged, live, out.String())
			}
			if errors.Is(err, ErrHeldNotAuthorized) {
				t.Fatalf("%s: the pointer names v1, so the refusal is the binding's, not ErrHeldNotAuthorized: %v", name, err)
			}
			heldNothingDownloaded(t, rec, opt, "v1")
			gone(t, LiveLink(opt, rt.Host))
		})
	}
}

// A box that staged and verified v1 while it was recorded keeps recovering
// it from its own copy (RetainedStaged, §4.1's retained identity) after the
// record is gone and the bucket's bytes are swapped: the held release comes
// back live on the shipped bytes, and the swap is never downloaded.
func TestHunt_H3_M1_HeldMaterializeRecoversRetainedCopy(t *testing.T) {
	ctx, s, pub, rat, opt, rt := huntHeldBox(t)
	// This box's earlier, bound stage: the shipped bytes and the canonical
	// manifest beside them.
	raw, _, err := s.Get(ctx, ManifestKey("bab", "km", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := StageArtifact(opt, "bab", "v1", "km", []byte("the bytes the publisher shipped")); err != nil {
		t.Fatal(err)
	}
	if err := StageManifest(opt, "bab", "v1", "km", raw); err != nil {
		t.Fatal(err)
	}
	huntDropRecord(t, ctx, s)
	huntReplaceRelease(t, s, "bab", "km", "v1", []byte("bytes nobody promoted"))
	rec := &heldRecordingStore{Store: s}

	var out bytes.Buffer
	var m *Manifest
	withCapturedStdout(t, &out, func() {
		m, err = MaterializeHeld(ctx, rec, pub, rat, opt, rt, "v1", offGate(t), openGuard)
	})
	if err != nil {
		t.Fatalf("a retained verified copy did not recover the held release: %v\n%s", err, out.String())
	}
	if m == nil || m.Version != "v1" {
		t.Fatalf("manifest = %+v, want v1's", m)
	}
	if live, err := LiveVersion(opt, rt.Host); err != nil || live != "v1" {
		t.Fatalf("LiveVersion = %q, %v; want v1", live, err)
	}
	body, err := os.ReadFile(LiveLink(opt, rt.Host))
	if err != nil || string(body) != "the bytes the publisher shipped" {
		t.Fatalf("live binary = %q, %v; want the shipped bytes", body, err)
	}
	heldDownloadedNothingOf(t, rec, "v1")
}

// Control: with the record in place, the same digestless held pointer stages
// and publishes the shipped bytes on a fresh box, bound to the record.
func TestHunt_H3_M1_HeldMaterializeStagesRecordedBuild(t *testing.T) {
	for name, entry := range huntHeldEntries {
		t.Run(name, func(t *testing.T) {
			ctx, s, pub, rat, opt, rt := huntHeldBox(t)
			var out bytes.Buffer
			var m *Manifest
			var err error
			withCapturedStdout(t, &out, func() {
				m, err = entry(ctx, s, pub, rat, opt, rt, offGate(t))
			})
			if err != nil {
				t.Fatalf("control (%s): the recorded build was refused: %v\n%s", name, err, out.String())
			}
			if m == nil || m.Version != "v1" || m.Kind != "binary" {
				t.Fatalf("control (%s): manifest %+v", name, m)
			}
			staged, rerr := os.ReadFile(VersionPath(opt, "bab", "v1", "km"))
			if rerr != nil || string(staged) != "the bytes the publisher shipped" {
				t.Fatalf("control (%s): staged %q, %v", name, staged, rerr)
			}
		})
	}
}

// heldDownloadedNothingOf is heldNothingDownloaded without its staged-file
// check, for a box that holds the version already.
func heldDownloadedNothingOf(t *testing.T, rec *heldRecordingStore, version string) {
	t.Helper()
	rel := ReleasesPrefix("bab", "km") + version + "/"
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, c := range rec.calls {
		if strings.HasPrefix(c, "get "+rel) {
			t.Fatalf("the held stage downloaded %s", strings.TrimPrefix(c, "get "))
		}
	}
}

// Astra P1-5: the held stage serves binary rows only (its stage check names
// no runtime), and stageFrom refuses a rootfs release for one. The record
// path's recovery returned this box's retained copy straight to the caller,
// past that check: with a retained rootfs image for the version, a
// digestless pointer naming it and no promotion record, a binary held row
// was handed the image as staged. It must be refused, and nothing published.
func TestHunt_H3_M1_HeldRecoveryRefusesARetainedRootfsImageForABinaryRow(t *testing.T) {
	onArm64(t)
	for name, entry := range huntHeldEntries {
		t.Run(name, func(t *testing.T) {
			ctx, s, pub, rat, opt, rt := huntHeldBox(t)
			image := []byte("a retained rootfs image")
			sum := sha256.Sum256(image)
			m := &Manifest{Schema: 1, App: "km", Version: "v1", Kind: KindRootfs,
				Artifacts: map[string]Artifact{RootfsArtifactKey: {File: "rootfs.squashfs", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(image))}},
				Processes: map[string]Process{ProcessWeb: {Command: []string{"/app/serve"}}}}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if err := StageArtifact(opt, "bab", "v1", "km", image); err != nil {
				t.Fatal(err)
			}
			if err := StageManifest(opt, "bab", "v1", "km", raw); err != nil {
				t.Fatal(err)
			}
			if id, got := RetainedStaged(opt, "bab", "km", "v1"); id == nil || got == nil || !got.IsRootfs() {
				t.Fatal("setup: the rootfs image is not a retained copy")
			}
			huntDropRecord(t, ctx, s)
			var out bytes.Buffer
			var staged *Manifest
			withCapturedStdout(t, &out, func() {
				staged, err = entry(ctx, s, pub, rat, opt, rt, offGate(t))
			})
			if err == nil || !errors.Is(err, errRuntimeMismatch) {
				t.Fatalf("a binary held row recovered a rootfs image: manifest %+v, err %v\n%s", staged, err, out.String())
			}
			gone(t, LiveLink(opt, rt.Host))
		})
	}
}
