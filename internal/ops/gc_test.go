package ops

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func stageOld(t *testing.T, opt, ver string) string {
	t.Helper()
	if err := release.StageArtifact(opt, "bab", ver, "console", []byte("binary")); err != nil {
		t.Fatalf("StageArtifact: %v", err)
	}
	p := release.VersionPath(opt, "bab", ver, "console")
	old := time.Now().Add(-7 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	return p
}

func TestGCReportDryRunListsButDeletesNothing(t *testing.T) {
	opt := t.TempDir()
	dead := stageOld(t, opt, "vdead")

	var out bytes.Buffer
	if err := gcReport(&out, opt, nil, time.Now(), release.DefaultGCGrace, true); err != nil {
		t.Fatalf("gcReport: %v", err)
	}
	if !strings.Contains(out.String(), dead) {
		t.Errorf("dry-run did not name %s; got:\n%s", dead, out.String())
	}
	if !strings.Contains(out.String(), "would collect") {
		t.Errorf("dry-run output does not say it is a preview; got:\n%s", out.String())
	}
	if _, err := os.Stat(dead); err != nil {
		t.Errorf("dry-run DELETED %s: %v", dead, err)
	}
}

func TestGCReportCollectsWhenNotDryRun(t *testing.T) {
	opt := t.TempDir()
	dead := stageOld(t, opt, "vdead")

	var out bytes.Buffer
	if err := gcReport(&out, opt, nil, time.Now(), release.DefaultGCGrace, false); err != nil {
		t.Fatalf("gcReport: %v", err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("file survived a non-dry-run sweep: %v", err)
	}
	if !strings.Contains(out.String(), "reclaimed") {
		t.Errorf("output does not report the collection; got:\n%s", out.String())
	}
}

func TestGCReportHonoursRoutePins(t *testing.T) {
	opt := t.TempDir()
	pinned := stageOld(t, opt, "vpinned")
	routes := []registry.Route{{Host: "console.example.com", App: "console", Version: "vpinned"}}

	var out bytes.Buffer
	if err := gcReport(&out, opt, routes, time.Now(), release.DefaultGCGrace, false); err != nil {
		t.Fatalf("gcReport: %v", err)
	}
	if _, err := os.Stat(pinned); err != nil {
		t.Errorf("pinned version collected: %v", err)
	}
	if !strings.Contains(out.String(), "nothing to collect") {
		t.Errorf("output should say there was nothing to do; got:\n%s", out.String())
	}
}

func TestGCReportFailsOnCollectionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	opt := t.TempDir()
	dead := stageOld(t, opt, "vdead")

	// Make parent dir read-only to force an unlink failure
	parent := dead[:strings.LastIndex(dead, "/")]
	if err := os.Chmod(parent, 0555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	defer os.Chmod(parent, 0755)

	var out bytes.Buffer
	err := gcReport(&out, opt, nil, time.Now(), release.DefaultGCGrace, false)
	if err == nil {
		t.Errorf("gcReport should return error on collection failure")
	}
	output := out.String()
	if !strings.Contains(output, "error(s)") {
		t.Errorf("output should report error count; got:\n%s", output)
	}
	if strings.Contains(output, "collected 1") {
		t.Errorf("output should not claim 1 file collected on error; got:\n%s", output)
	}
}

func TestResolveRegistryPathRefusesAbsent(t *testing.T) {
	// The data dir is ALWAYS a temp dir here, never "": an empty data dir
	// resolves through $CARLOS_DATA_DIR or /data, and on any CARLOS box —
	// or a dev machine with the env set — /data/registry.db EXISTS, so the
	// refusal under test never fires. This repo has paid for tests that
	// reach the operator's real environment (CLAUDE.md: a logged-in laptop
	// minted 40+ production accounts running the suite once).
	dir := t.TempDir()
	_, err := resolveRegistryPath("", dir)
	if err == nil {
		t.Fatalf("resolveRegistryPath should refuse missing registry")
	}
	if !strings.Contains(err.Error(), "no registry") {
		t.Errorf("error should name the missing registry; got: %v", err)
	}
	if !strings.Contains(err.Error(), dir+"/registry.db") {
		t.Errorf("error should name the path it refused (%s/registry.db); got: %v", dir, err)
	}
}

func TestResolveRegistryPathAcceptsExistent(t *testing.T) {
	dir := t.TempDir()
	regFile := dir + "/registry.db"
	if err := os.WriteFile(regFile, []byte{}, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	rp, err := resolveRegistryPath(regFile, "")
	if err != nil {
		t.Errorf("resolveRegistryPath should accept existent registry: %v", err)
	}
	if rp != regFile {
		t.Errorf("should return path unchanged; got %s want %s", rp, regFile)
	}
}

func TestResolveRegistryPathFallsBackToData(t *testing.T) {
	dir := t.TempDir()
	regFile := dir + "/registry.db"
	if err := os.WriteFile(regFile, []byte{}, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	rp, err := resolveRegistryPath("", dir)
	if err != nil {
		t.Errorf("resolveRegistryPath should resolve from data dir: %v", err)
	}
	if rp != regFile {
		t.Errorf("should resolve to <data>/registry.db; got %s want %s", rp, regFile)
	}
}
