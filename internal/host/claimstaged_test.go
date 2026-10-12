package host

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// Settings plan 4 Task 5d (ruling R-EXEC-CLAIMVERSION): the claimed launch
// names the file it hashed by one resolution of the live link, with the
// version that file is staged under, so the record before the exec names
// the bytes that run. Executable stays the live link (the launch digest and
// root's binding are unchanged), and Version is still its own read.
func TestTheClaimedLaunchNamesTheBuildItHashed(t *testing.T) {
	f := newAdminTokenFixture(t, "box-1")
	bin := filepath.Join(f.backend.OptDir, "versions", "v1", "bab", "jam")
	sum, err := release.FileSHA256(bin)
	if err != nil {
		t.Fatal(err)
	}
	want := release.StagedIdentity{Version: "v1", StagedPath: bin, Digest: sum}
	l, err := claimServingLaunchSource(f.backend, f.tokens)(t.Context(), f.rt)
	if err != nil {
		t.Fatal(err)
	}
	if l.Staged != want || l.ExecutableSHA256 != sum || l.Version != "v1" || l.Executable != filepath.Join(f.backend.OptDir, "live", adminTokenHost) {
		t.Fatalf("serving launch of %s (sha %s, version %q) staged %+v, want the live link hashed as %+v", l.Executable, l.ExecutableSHA256, l.Version, l.Staged, want)
	}
	t.Setenv("CARLOS_SECRETS_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	m, _, err := claimMoveLaunchSource(f.backend)(t.Context(), f.rt)
	if err != nil {
		t.Fatal(err)
	}
	if m.Staged != want || m.ExecutableSHA256 != sum {
		t.Fatalf("moves launch staged %+v, want %+v", m.Staged, want)
	}
	// A live link outside the version store hashes a file no build names.
	other := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.backend.OptDir, "live", adminTokenHost)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	snap, err := f.backend.SnapshotClaimLaunch(t.Context(), f.rt)
	if err == nil {
		t.Fatalf("an unversioned live link was snapshotted: %+v", snap)
	}
}
