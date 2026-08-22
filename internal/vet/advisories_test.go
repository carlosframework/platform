package vet

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// buildEchoappVariant is buildEchoapp with control over -ldflags, so the
// same real ELF binary can be shipped both unstripped and stripped.
func buildEchoappVariant(t *testing.T, stripped bool) []byte {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found; skipping debug-advisory test")
	}
	out := filepath.Join(t.TempDir(), "echoapp")
	args := []string{"build", "-o", out}
	if stripped {
		args = append(args, `-ldflags=-s -w`)
	}
	args = append(args, "./testdata/echoapp")
	cmd := exec.Command(goBin, args...)
	cmd.Dir = filepath.Join("..", "..") // module root, from internal/vet
	cmd.Env = os.Environ()
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build echoapp (stripped=%v): %v\n%s", stripped, err, msg)
	}
	bin, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read built echoapp: %v", err)
	}
	return bin
}

// shipStatic ships bytes as a one-artifact STATIC release — used to prove
// Advisories skips non-binary kinds regardless of the artifact's own
// content.
func shipStatic(t *testing.T, store release.Store, app, version string, data []byte) {
	t.Helper()
	m := release.Manifest{
		Schema: 1, App: app, Version: version, Kind: "static",
		Artifacts: map[string]release.Artifact{"site.tar.gz": {File: "site.tar.gz"}},
	}
	if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{"site.tar.gz": data}); err != nil {
		t.Fatalf("ship static %s %s: %v", app, version, err)
	}
}

func TestAdvisoriesFlagsUnstrippedBinary(t *testing.T) {
	bin := buildEchoappVariant(t, false)
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	shipBinary(t, store, "echoapp", "v1", bin)

	notes := Advisories(context.Background(), store, release.OpsAccount, "echoapp", "v1")
	if len(notes) != 1 {
		t.Fatalf("Advisories = %v, want exactly one note for an unstripped binary", notes)
	}
	if !strings.Contains(notes[0], "debug sections") || !strings.Contains(notes[0], `-ldflags="-s -w"`) {
		t.Fatalf("Advisories note = %q, want it to name the flag and debug sections", notes[0])
	}
}

func TestAdvisoriesSilentOnStrippedBinary(t *testing.T) {
	bin := buildEchoappVariant(t, true)
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	shipBinary(t, store, "echoapp", "v1", bin)

	if notes := Advisories(context.Background(), store, release.OpsAccount, "echoapp", "v1"); len(notes) != 0 {
		t.Fatalf("Advisories = %v, want none for an already-stripped binary", notes)
	}
}

func TestAdvisoriesSilentOnStaticKind(t *testing.T) {
	// Deliberately unstripped-binary-shaped bytes under a static manifest:
	// the kind gate must skip it before any ELF parsing happens.
	bin := buildEchoappVariant(t, false)
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	shipStatic(t, store, "siteapp", "v1", bin)

	if notes := Advisories(context.Background(), store, release.OpsAccount, "siteapp", "v1"); len(notes) != 0 {
		t.Fatalf("Advisories = %v, want none for kind:static", notes)
	}
}

func TestAdvisoriesSilentOnMissingRelease(t *testing.T) {
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	if notes := Advisories(context.Background(), store, release.OpsAccount, "ghost", "v9"); len(notes) != 0 {
		t.Fatalf("Advisories = %v, want none when the manifest doesn't exist", notes)
	}
}
