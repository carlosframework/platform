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
	for _, v := range []string{"vlive", "vdead"} {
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
	if err := reg.Upsert(registry.Route{Host: "console.example.com", App: "console", Version: "vlive"}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	gcPass(reg, opt, release.DefaultGCGrace)

	if _, err := os.Stat(release.VersionPath(opt, "bab", "vlive", "console")); err != nil {
		t.Errorf("live version collected: %v", err)
	}
	if _, err := os.Stat(release.VersionPath(opt, "bab", "vdead", "console")); !os.IsNotExist(err) {
		t.Errorf("unreferenced version survived the pass: %v", err)
	}
}

func TestGCPassSurvivesAnUnusableStore(t *testing.T) {
	// A path that is a FILE, not a directory: walking it must be reported and
	// swallowed, never panic and never take the adoption pass down.
	opt := t.TempDir()
	if err := os.WriteFile(filepath.Join(opt, "versions"), []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("registry.Open: %v", err)
	}
	t.Cleanup(func() { reg.Close() })

	gcPass(reg, opt, release.DefaultGCGrace) // must simply return
}
