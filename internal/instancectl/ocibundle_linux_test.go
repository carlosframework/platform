//go:build linux

package instancectl

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/release"
)

func TestGVisorBundleExecutable(t *testing.T) {
	host := "demo.example"
	root := t.TempDir()
	s := &Server{ExeRoot: filepath.Join(root, "exe"), OptDir: filepath.Join(root, "opt"), SandboxEffective: execsandbox.EffectiveGVisor, HostApp: func(string) (string, string, error) { return release.OpsAccount, "demo", nil }}
	x := StagedExe{Path: release.VersionPath(s.OptDir, release.OpsAccount, "v1", "demo"), Version: "v1"}
	x.Digest = writeStaged(t, x.Path, "staged build")
	// Only these fixture readers replace the root ownership requirement.
	check := func(path string) error {
		if path == LiveDir {
			return nil
		}
		st, err := os.Lstat(path)
		if err == nil && !st.IsDir() {
			t.Fatalf("not directory %s", path)
		}
		return err
	}
	var reads []string
	open := func(path string) (*os.File, error) { reads = append(reads, path); return os.Open(path) }
	if err := s.ensureHostExeAt(host, x); err != nil {
		t.Fatal(err)
	}
	app, live, err := s.gvisorExecutable(host, RoleRun, check, open)
	if err != nil || app != x.Path || live != filepath.Join(s.ExeRoot, host, "live") {
		t.Fatal(app, live, err)
	}
	in := gvisorInputs{User: execsandbox.User{UID: 1000, GID: 1000}, NOFILE: execsandbox.Rlimit{Type: "RLIMIT_NOFILE", Soft: 1024, Hard: 524288}, App: app, Live: live}
	before, _, err := gvisorBundlePlan(host, RoleRun, 0, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"launch.run.json", "source.go", "app.db"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("tenant changed bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	app, live, err = s.gvisorExecutable(host, RoleRun, check, open)
	if err != nil {
		t.Fatal(err)
	}
	in.App, in.Live = app, live
	after, _, _ := gvisorBundlePlan(host, RoleRun, 0, in)
	if !bytes.Equal(before, after) {
		t.Fatal("tenant bytes changed bundle")
	}
	for _, p := range reads {
		if p != x.Path {
			t.Fatalf("unexpected root file open %s", p)
		}
	}
	if err := os.WriteFile(x.Path, []byte("changed build"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.gvisorExecutable(host, RoleRun, check, open); err == nil {
		t.Fatal("changed staged target accepted")
	}
	x.Digest = writeStaged(t, x.Path, "staged build")
	s.gvisorStaged.Delete(host)
	if _, _, err := s.gvisorExecutable(host, RoleRun, check, open); err == nil {
		t.Fatal("unvalidated staged target accepted")
	}
	// A live start must retain the existing native link source, not a staged cache.
	if err := s.ensureHostExeAt(host, StagedExe{}); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(filepath.Join(s.ExeRoot, host, "app")); err != nil || link != filepath.Join(LiveDir, host) {
		t.Fatal(link, err)
	}
	// Supply the fixed live link through a private resolver seam; no host writes.
	app, live, err = s.gvisorExecutableWith(host, RoleRun, check, open, func(p string) (string, error) {
		if p == filepath.Join(s.ExeRoot, host, "app") {
			return x.Path, nil
		}
		return filepath.EvalSymlinks(p)
	})
	if err != nil || app != x.Path {
		t.Fatal(app, live, err)
	}
	if err := os.Remove(x.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(x.Path, 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.gvisorExecutableWith(host, RoleRun, check, open, func(string) (string, error) { return x.Path, nil }); err == nil {
		t.Fatal("directory executable accepted")
	}
}
