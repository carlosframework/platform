package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// pullPayload is the binary every pull test ships as shop v12.
var pullPayload = bytes.Repeat([]byte{0x42}, 1024)

// shipPullSource starts the source console and ships shop v12 to it under
// a publish credential.
func shipPullSource(t *testing.T) copyConsole {
	t.Helper()
	a := newCopyConsole(t, "shop")
	useConsole(t, a, a.token(t, "shop", svcrole.Publish))
	bin := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(bin, pullPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)
	runShip([]string{"--app", "shop", "--account", release.OpsAccount, "--version", "v12", "--label", "fixing modals", "--target", "linux-arm64", bin})
	if !strings.Contains(buf.String(), "shipped shop v12") {
		t.Fatalf("ship stdout = %q, want the shipped line", buf.String())
	}
	return a
}

// pullV12 pulls shop v12 from a into dir under a deploy credential.
func pullV12(t *testing.T, a copyConsole, dir string) error {
	t.Helper()
	useConsole(t, a, a.token(t, "shop", svcrole.Deploy))
	return runReleasesPull([]string{"v12", "--app", "shop", "--out", dir})
}

// noPartials fails when dir holds a pull's temp file (<file>.partial-*).
func noPartials(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.Contains(e.Name(), ".partial-") {
			t.Fatalf("%s left behind in %s", e.Name(), dir)
		}
	}
}

func TestReleasesPullWritesManifestAndArtifacts(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := shipPullSource(t)
	dir := filepath.Join(t.TempDir(), "release")
	buf := captureStdout(t)
	if err := pullV12(t, a, dir); err != nil {
		t.Fatalf("pull: %v", err)
	}
	if want := "pulled shop v12 into " + dir + ". every file matches its digest"; !strings.Contains(buf.String(), want) {
		t.Fatalf("pull stdout = %q, want %q", buf.String(), want)
	}
	_, raw, err := release.GetManifestRaw(context.Background(), a.rel, release.OpsAccount, "shop", "v12")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("manifest.json = %s, want the stored bytes %s", got, raw)
	}
	bin, err := os.ReadFile(filepath.Join(dir, "linux-arm64"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bin, pullPayload) {
		t.Fatalf("linux-arm64 is %d bytes, not the shipped payload", len(bin))
	}
	noPartials(t, dir)
}

func TestReleasesPullRefusesADirThatHoldsARelease(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := shipPullSource(t)
	dir := filepath.Join(t.TempDir(), "release")
	if err := pullV12(t, a, dir); err != nil {
		t.Fatalf("first pull: %v", err)
	}
	err := runReleasesPull([]string{"v12", "--app", "shop", "--out", dir})
	if err == nil || !strings.Contains(err.Error(), "already holds a release") {
		t.Fatalf("second pull = %v, want it refused as already holding a release", err)
	}
}

func TestReleasesPullFinishesAnIncompleteDir(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := shipPullSource(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "linux-arm64"), []byte("junk from an interrupted pull"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pullV12(t, a, dir); err != nil {
		t.Fatalf("pull into an incomplete dir: %v", err)
	}
	bin, err := os.ReadFile(filepath.Join(dir, "linux-arm64"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bin, pullPayload) {
		t.Fatalf("linux-arm64 = %q, want the shipped payload", bin)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	noPartials(t, dir)
}

// noLock fails when dir still holds a pull's lock.
func noLock(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, pullLockName)); !os.IsNotExist(err) {
		t.Fatalf("%s left behind in %s (stat: %v)", pullLockName, dir, err)
	}
}

// A lock already in the directory refuses the pull before anything is
// written, and the lock is left as it was.
func TestReleasesPullRefusesALockedDir(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := shipPullSource(t)
	dir := t.TempDir()
	lock := filepath.Join(dir, pullLockName)
	held := []byte("held by another pull")
	if err := os.WriteFile(lock, held, 0o644); err != nil {
		t.Fatal(err)
	}
	err := pullV12(t, a, dir)
	want := "another pull is writing to " + dir + ". if none is running, remove " + lock + " and pull again"
	if err == nil || err.Error() != want {
		t.Fatalf("pull into a locked dir = %v, want %q", err, want)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != pullLockName {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("%s holds %v after a refused pull, want only the lock", dir, names)
	}
	if got, _ := os.ReadFile(lock); !bytes.Equal(got, held) {
		t.Fatalf("lock = %q, want it untouched", got)
	}
}

func TestReleasesPullRemovesItsLock(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := shipPullSource(t)
	dir := filepath.Join(t.TempDir(), "release")
	if err := pullV12(t, a, dir); err != nil {
		t.Fatalf("pull: %v", err)
	}
	noLock(t, dir)
	// A refused second pull takes the lock, finds the manifest and lets go.
	err := runReleasesPull([]string{"v12", "--app", "shop", "--out", dir})
	if err == nil || !strings.Contains(err.Error(), "already holds a release") {
		t.Fatalf("second pull = %v, want it refused as already holding a release", err)
	}
	noLock(t, dir)
}

func TestReleasesPullRemovesACorruptDownload(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := shipPullSource(t)
	obj := filepath.Join(a.storeDir, release.ArtifactKey(release.OpsAccount, "shop", "v12", "linux-arm64"))
	corrupt := bytes.Clone(pullPayload)
	corrupt[100] ^= 0xff
	if err := os.WriteFile(obj, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err := pullV12(t, a, dir)
	if err == nil || !strings.Contains(err.Error(), "the partial file was removed") {
		t.Fatalf("pull of a corrupt artifact = %v, want the partial-removed refusal", err)
	}
	for _, name := range []string{"linux-arm64", "linux-arm64.partial", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s is in %s after a refused pull (stat: %v)", name, dir, err)
		}
	}
	noPartials(t, dir)
	noLock(t, dir)
}

// A <file>.partial symlink left in the directory is never followed: the
// file it points at keeps its bytes, and the pull still succeeds.
func TestReleasesPullLeavesAPartialSymlinkAlone(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := shipPullSource(t)
	outside := filepath.Join(t.TempDir(), "precious")
	want := []byte("not yours to truncate")
	if err := os.WriteFile(outside, want, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "linux-arm64.partial")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if err := pullV12(t, a, dir); err != nil {
		t.Fatalf("pull beside a partial symlink: %v", err)
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the symlink's target now holds %d bytes %q, want it untouched", len(got), got)
	}
	bin, err := os.ReadFile(filepath.Join(dir, "linux-arm64"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bin, pullPayload) {
		t.Fatalf("linux-arm64 is %d bytes, not the shipped payload", len(bin))
	}
	noPartials(t, dir)
}

func TestReleasesPullNeedsAConsole(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	err := runReleasesPull([]string{"v12", "--app", "shop", "--out", t.TempDir()})
	if err == nil || err.Error() != releasesPullNeedsConsole {
		t.Fatalf("pull in bucket mode = %v, want %q", err, releasesPullNeedsConsole)
	}
}

func TestPulledFileKeyCollides(t *testing.T) {
	if pulledFileKey("linux-arm64") != pulledFileKey("Linux-ARM64. ") {
		t.Fatalf("pulledFileKey keeps %q and %q apart; Windows would not", "linux-arm64", "Linux-ARM64. ")
	}
}

func TestValidPulledFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"linux-arm64", true},
		{"site.tar.gz", true},
		{"rootfs.squashfs", true},
		{"", false},
		{".", false},
		{"..", false},
		{"../x", false},
		{"a/b", false},
		{`a\b`, false},
		{"manifest.json", false},
		{"linux-arm64.partial", false},
		{"Manifest.JSON", false},
		{"linux-arm64.PARTIAL", false},
		{"linux-arm64.partial-123", false},
		{".carlos-pull.lock", false},
		{".Carlos-Pull.LOCK", false},
		{"manifest.json.", false},
		{"manifest.json ", false},
		{"linux-arm64.", false},
		{"linux-arm64 ", false},
		{"a<b", false},
		{"a>b", false},
		{"a:b", false},
		{`a"b`, false},
		{"a|b", false},
		{"a?b", false},
		{"a*b", false},
		{"a\x00b", false},
		{"a\x1fb", false},
		{"a\tb", false},
		{"con", false},
		{"PRN", false},
		{"Aux", false},
		{"nul", false},
		{"nul.txt", false},
		{"NUL.tar.gz", false},
		{"COM1.tar", false},
		{"com9", false},
		{"lpt1", false},
		{"LPT9.log", false},
		{"com0", true},
		{"com10", true},
		{"console", true},
		{"nullable.bin", true},
		{"auxiliary", true},
		{".hidden", true},
		{"linux_amd64-v2.bin", true},
		{"COM¹", false},
		{"lpt³.txt", false},
		{"LPT²", false},
		{"café", false},
		{"a b", false},
		{"a+b", false},
	} {
		if got := validPulledFile(tc.name); got != tc.want {
			t.Errorf("validPulledFile(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// publishNoReplace refuses a destination that already exists: its bytes
// stay as they were, the error matches fs.ErrExist, and the temp file is
// gone.
func TestPublishNoReplaceRefusesAnExistingFile(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(dst, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "manifest.json.partial-1")
	if err := os.WriteFile(tmp, []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishNoReplace(tmp, dst); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("publishNoReplace over an existing file = %v, want fs.ErrExist", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "first" {
		t.Fatalf("dst = %q, want it unchanged", got)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("temp file still there (stat: %v)", err)
	}
}

// With no destination, publishNoReplace publishes and leaves no temp file.
func TestPublishNoReplacePublishes(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "manifest.json")
	tmp := filepath.Join(dir, "manifest.json.partial-1")
	if err := os.WriteFile(tmp, []byte("only"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishNoReplace(tmp, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "only" {
		t.Fatalf("dst = %q, want the temp file's bytes", got)
	}
	noPartials(t, dir)
}
