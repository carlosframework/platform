package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// stageImageWithManifest stages body as a rootfs image of acct/app at ver,
// with a rootfs manifest sibling naming its sha256, as root's staging
// leaves a verified image.
func stageImageWithManifest(t *testing.T, optDir, acct, app, ver string, body []byte) {
	t.Helper()
	if err := release.StageArtifact(optDir, acct, ver, app, body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	m := release.Manifest{Schema: 1, App: app, Version: ver, Kind: release.KindRootfs,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}},
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/app/serve"}}}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := release.StageManifest(optDir, acct, ver, app, raw); err != nil {
		t.Fatal(err)
	}
}

// heldOnV2 makes a.example.com a held route whose decided target is v2,
// re-inserted with runtime first (Runtime is fixed at insert).
func heldOnV2(t *testing.T, b *buildStates, reg *registry.Registry, runtime string) {
	t.Helper()
	rt, err := reg.Get("a.example.com")
	if err != nil || rt == nil {
		t.Fatalf("route: %v", err)
	}
	if err := reg.Delete("a.example.com"); err != nil {
		t.Fatal(err)
	}
	rt.Runtime = runtime
	if err := reg.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	setSettings(t, reg, release.UpdateSettings{Updates: release.UpdatesManual, Channel: "stable"})
	setCopy(t, reg, release.BuildStateCopy{Known: true, Replica: true, State: &release.BuildState{LastExecuted: "v2"}})
	decided(t, b, release.Consumed{Reason: string(release.ReasonManual), Desired: "v2"})
}

// C2 at the held wake: the retained copy a held wake offers (and the
// direct wake path records and runs, activator wakecheck) is only ever one
// of the kind the row runs. A rootfs image a sibling rootfs row staged
// under the same version is never a binary row's build, and a binary is
// never a rootfs row's image. The box platform is linux-arm64 (b.platform)
// so the image's key is this box's whatever the test machine is.
func TestARetainedCopyOfTheOtherKindIsNotOffered(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, runtime string
		image, want   bool
	}{
		{"binary row, rootfs image staged", "", true, false},
		{"rootfs row, binary staged", registry.RuntimeRootfsV1, false, false},
		{"rootfs row, rootfs image staged", registry.RuntimeRootfsV1, true, true},
		{"binary row, binary staged", "", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b, _, reg := testBuildStates(t)
			b.platform = "linux-arm64"
			heldOnV2(t, b, reg, c.runtime)
			if c.image {
				stageImageWithManifest(t, b.optDir, "bab", "km", "v2", []byte("an image"))
			} else {
				m := release.Manifest{Schema: 1, App: "km", Version: "v2", Kind: "binary",
					Artifacts: map[string]release.Artifact{"linux-arm64": {File: "km", SHA256: fileSHAOf([]byte("a binary")), Size: 8}}}
				raw, _ := json.Marshal(m)
				if err := release.StageArtifact(b.optDir, "bab", "v2", "km", []byte("a binary")); err != nil {
					t.Fatal(err)
				}
				if err := release.StageManifest(b.optDir, "bab", "v2", "km", raw); err != nil {
					t.Fatal(err)
				}
			}
			// The copy itself verifies: only its kind can keep it from the wake.
			if id, _ := release.RetainedStagedOn("linux-arm64", b.optDir, "bab", "km", "v2"); id == nil {
				t.Fatal("fixture: the staged copy does not verify")
			}
			h := b.heldTarget("a.example.com")
			if !h.Held || h.Target != "v2" {
				t.Fatalf("heldTarget = %+v; want held on v2", h)
			}
			if got := h.Staged != nil; got != c.want {
				t.Fatalf("Staged = %+v; want offered = %v", h.Staged, c.want)
			}
		})
	}
}

func fileSHAOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
