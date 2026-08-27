package host

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestGCPassCollectsUnreferencedAndSparesLive(t *testing.T) {
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	for _, v := range []string{"vlive", "vpinned", "vdead"} {
		if err := release.StageArtifact(opt, "bab", v, "console", []byte("bin")); err != nil {
			t.Fatalf("StageArtifact %s: %v", v, err)
		}
		p := release.VersionPath(opt, "bab", v, "console")
		old := time.Now().Add(-week)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
	}
	if err := release.PointLive(opt, "console.example.com", "bab", "vlive", "console"); err != nil {
		t.Fatalf("PointLive: %v", err)
	}

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("registry.Open: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	// vpinned has NO symlink: only the reg.List -> GCEligible pin wiring
	// protects it, so this route is what asserts gcPass actually hands the
	// registry's routes to the selector. (vlive is symlink-protected either
	// way; a decorative pin on it would let a nil-routes regression pass.)
	if err := reg.Upsert(registry.Route{Account: "bab", Host: "console.example.com", App: "console", Version: "vlive", PrevVersion: "vpinned"}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	gcPass(reg, opt, release.DefaultGCGrace)

	if _, err := os.Stat(release.VersionPath(opt, "bab", "vlive", "console")); err != nil {
		t.Errorf("live version collected: %v", err)
	}
	if _, err := os.Stat(release.VersionPath(opt, "bab", "vpinned", "console")); err != nil {
		t.Errorf("registry-pinned version with no symlink collected — the reg.List pin wiring is broken: %v", err)
	}
	if _, err := os.Stat(release.VersionPath(opt, "bab", "vdead", "console")); !os.IsNotExist(err) {
		t.Errorf("unreferenced version survived the pass: %v", err)
	}
}

func TestGCPassFailsClosedWhenLiveIsUnreadable(t *testing.T) {
	// When the live symlink directory cannot be read, gcPass must fail closed:
	// eligible versions are not deleted. This tests the fail-closed property when
	// GCEligible returns an error.
	opt := t.TempDir()
	week := 7 * 24 * time.Hour
	// Stage a fixture that would otherwise be eligible for collection.
	if err := release.StageArtifact(opt, "bab", "vold", "console", []byte("bin")); err != nil {
		t.Fatalf("StageArtifact: %v", err)
	}
	p := release.VersionPath(opt, "bab", "vold", "console")
	old := time.Now().Add(-week)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	// Make the live directory unreadable by replacing it with a file.
	if err := os.WriteFile(filepath.Join(opt, "live"), []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("registry.Open: %v", err)
	}
	t.Cleanup(func() { reg.Close() })

	gcPass(reg, opt, release.DefaultGCGrace) // must not panic and must not collect when store is unreadable

	// The fixture must still exist — fail-closed means we delete nothing on error.
	if _, err := os.Stat(p); err != nil {
		t.Errorf("fixture was collected when live dir was unreadable: %v", err)
	}
}

// TestGCThisPassSweepsOnlyOnTheFullPass pins the activation matrix spec §9
// requires: the full pass sweeps, the three restricted modes do not. This is
// the entire arming decision of a destructive feature — the sweep itself is
// tested above; this holds WHO gets to run it.
func TestGCThisPassSweepsOnlyOnTheFullPass(t *testing.T) {
	cases := []struct {
		name                               string
		configOnly, stageOnly, restartOnly bool
		want                               bool
	}{
		{"full pass", false, false, false, true},
		{"-config-only", true, false, false, false},
		{"-stage-only", false, true, false, false},
		{"-restart-only", false, false, true, false},
	}
	for _, c := range cases {
		if got := gcThisPass(c.configOnly, c.stageOnly, c.restartOnly); got != c.want {
			t.Errorf("%s: gcThisPass = %v, want %v", c.name, got, c.want)
		}
	}
}
