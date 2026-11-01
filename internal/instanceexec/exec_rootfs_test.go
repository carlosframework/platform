//go:build linux

package instanceexec

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/rootfsimage"
)

// rootfsExecFixture is one rootfs launch: the tenant half in the instance
// directory, root's half at rootLaunch, and a fake image root whose paths
// the root half names directly (the test runs outside the namespace, so
// "/" is the host's and the image is a directory under it).
type rootfsExecFixture struct {
	dataDir, imageRoot, rootLaunch string
	host, iid, digest              string
	tenant                         instancectl.Launch
	root                           instancectl.RootfsLaunch
	// ownedByRoot is what the test's rootLaunchOwned answers.
	ownedByRoot error
}

func newRootfsExecFixture(t *testing.T) *rootfsExecFixture {
	t.Helper()
	host := "shop.example.com"
	f := &rootfsExecFixture{
		dataDir:    t.TempDir(),
		imageRoot:  t.TempDir(),
		rootLaunch: filepath.Join(t.TempDir(), "launch.json"),
		host:       host,
		iid:        provision.InstanceID(host),
		digest:     strings.Repeat("ab", 32),
	}
	f.tenant = instancectl.Launch{
		Schema: instancectl.LaunchSchemaRootfs, Host: host, Runtime: registry.RuntimeRootfsV1, Process: "web",
		Env: []string{"PATH=/tenant/bin", "RAILS_ENV=production", "CARLOS_SOCKET=/run/carlos/instances/" + host + "/app.sock", "CARLOS_DB=/data/instances/" + host + "/" + host + ".db"},
	}
	f.plantImageExecutable(t, "app/serve")
	f.plantImageExecutable(t, "usr/bin/bundle")
	f.plantImageFile(t, "app/config.yml", 0o644)
	f.writeTenant(t)

	// execRootfsLaunch chdirs to a launch's working_dir; put the test's
	// cwd back whatever happens.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(wd); err != nil {
			t.Errorf("restoring cwd: %v", err)
		}
	})
	// Root ownership cannot be faked without root; the real check has its
	// own test (TestRealRootLaunchOwnedRefusesAFileNotOwnedByRoot).
	prev := rootLaunchOwned
	rootLaunchOwned = func(string) error { return f.ownedByRoot }
	t.Cleanup(func() { rootLaunchOwned = prev })
	return f
}

// goodRootLaunch is a root half that matches the fixture's tenant half.
func goodRootLaunch(f *rootfsExecFixture) instancectl.RootfsLaunch {
	return instancectl.RootfsLaunch{
		Schema: instancectl.RootfsLaunchSchema, Host: f.host, Process: "web",
		Argv:    []string{"serve", "-p", "3000"},
		Env:     map[string]string{"PATH": f.imagePath("app") + ":" + f.imagePath("usr/bin")},
		Version: "v1", Digest: f.digest,
	}
}

func (f *rootfsExecFixture) imagePath(rel string) string { return f.imageRoot + "/" + rel }

func (f *rootfsExecFixture) plantImageFile(t *testing.T, rel string, mode os.FileMode) {
	t.Helper()
	p := f.imagePath(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // past the umask
		t.Fatal(err)
	}
}

func (f *rootfsExecFixture) plantImageExecutable(t *testing.T, rel string) {
	t.Helper()
	f.plantImageFile(t, rel, 0o755)
}

// plantTenantExecutable puts an executable named name in a directory of
// the tenant's own and points the tenant launch's PATH at it, so a
// resolution that read the tenant's PATH would find it.
func (f *rootfsExecFixture) plantTenantExecutable(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	for i, kv := range f.tenant.Env {
		if strings.HasPrefix(kv, "PATH=") {
			f.tenant.Env[i] = "PATH=" + dir
		}
	}
}

func (f *rootfsExecFixture) writeTenant(t *testing.T) {
	t.Helper()
	writeLaunch(t, filepath.Join(f.dataDir, "instances", f.iid), instancectl.RoleRun, f.tenant)
}

func (f *rootfsExecFixture) writeRoot(t *testing.T, l instancectl.RootfsLaunch) {
	t.Helper()
	f.root = l
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.rootLaunch, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *rootfsExecFixture) writeBoth(t *testing.T) {
	t.Helper()
	f.writeTenant(t)
	f.writeRoot(t, f.root)
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func duplicateKeys(env []string) []string {
	seen := map[string]bool{}
	var dups []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if seen[k] {
			dups = append(dups, k)
		}
		seen[k] = true
	}
	return dups
}

func TestRootfsLaunchExecsTheRootCommandWithTheMergedEnv(t *testing.T) {
	f := newRootfsExecFixture(t)
	f.writeRoot(t, instancectl.RootfsLaunch{Schema: 1, Host: f.host, Process: "web", Argv: []string{"serve", "-p", "3000"}, Env: map[string]string{"PATH": f.imagePath("app") + ":" + f.imagePath("usr/bin"), "RAILS_LOG_TO_STDOUT": "1", "RAILS_ENV": "development"}, Version: "v1", Digest: f.digest})
	var c captured
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err != nil {
		t.Fatal(err)
	}
	if c.argv0 != f.imagePath("app/serve") {
		t.Errorf("argv0 = %q, want the command resolved along the MANIFEST's PATH", c.argv0)
	}
	if !reflect.DeepEqual(c.argv, []string{"serve", "-p", "3000"}) {
		t.Errorf("argv = %v (argv[0] stays as the manifest wrote it)", c.argv)
	}
	env := envMap(c.env)
	if env["RAILS_ENV"] != "production" {
		t.Errorf("tenant env does not win over the manifest's: RAILS_ENV=%q", env["RAILS_ENV"])
	}
	if env["RAILS_LOG_TO_STDOUT"] != "1" || env["CARLOS_SOCKET"] == "" || env["CARLOS_DB"] == "" {
		t.Errorf("merged env lost an entry: %v", env)
	}
	if env["PATH"] != "/tenant/bin" {
		t.Errorf("the process PATH is the tenant's (%q); only RESOLUTION ignores it", env["PATH"])
	}
	if dups := duplicateKeys(c.env); len(dups) > 0 {
		t.Errorf("duplicate env keys %v (codex R1-16)", dups)
	}
}

// C4: the tenant half names no command, and a command that appears there
// is a refusal, not an argv. Each case rewrites one field of a good pair.
func TestRootfsLaunchRefusesEveryWayATenantCouldNameTheCommand(t *testing.T) {
	cases := map[string]func(f *rootfsExecFixture){
		"tenant argv":            func(f *rootfsExecFixture) { f.tenant.Argv = []string{"/data/instances/" + f.iid + "/evil"} },
		"tenant schema 1":        func(f *rootfsExecFixture) { f.tenant.Schema = 1 },
		"tenant runtime":         func(f *rootfsExecFixture) { f.tenant.Runtime = "" },
		"tenant host":            func(f *rootfsExecFixture) { f.tenant.Host = "blog.example.com" },
		"tenant process":         func(f *rootfsExecFixture) { f.tenant.Process = "jobs" },
		"tenant env not KEY=val": func(f *rootfsExecFixture) { f.tenant.Env = append(f.tenant.Env, "NOEQUALS") },
		"root schema":            func(f *rootfsExecFixture) { f.root.Schema = 2 },
		"root host":              func(f *rootfsExecFixture) { f.root.Host = "blog.example.com" },
		"root empty argv":        func(f *rootfsExecFixture) { f.root.Argv = nil },
		"root not root-owned":    func(f *rootfsExecFixture) { f.ownedByRoot = errors.New("uid 1000") },
		"working dir missing":    func(f *rootfsExecFixture) { f.root.WorkingDir = f.imagePath("nowhere") },
		"working dir relative":   func(f *rootfsExecFixture) { f.root.WorkingDir = "app" },
		"command not executable": func(f *rootfsExecFixture) { f.root.Argv = []string{f.imagePath("app/config.yml")} },
		"command absent":         func(f *rootfsExecFixture) { f.root.Argv = []string{"/app/missing"} },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRootfsExecFixture(t)
			f.root = goodRootLaunch(f)
			mut(f)
			f.writeBoth(t)
			var c captured
			err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec)
			if err == nil || c.calls != 0 {
				t.Fatalf("launched (%d calls, err %v)", c.calls, err)
			}
			if !errors.Is(err, errRootfsLaunchRefused) {
				t.Errorf("err = %v, want errRootfsLaunchRefused", err)
			}
		})
	}
	// The tenant's PATH is never a lookup path: with no PATH from root,
	// a bare command resolves along DefaultImagePath only, so an
	// executable on the tenant's PATH is not found and nothing runs.
	t.Run("tenant PATH for lookup", func(t *testing.T) {
		f := newRootfsExecFixture(t)
		f.root = goodRootLaunch(f)
		f.root.Env = nil
		f.root.Argv = []string{"carlos-test-evil"}
		f.plantTenantExecutable(t, "carlos-test-evil")
		f.writeBoth(t)
		var c captured
		err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec)
		if err == nil || c.calls != 0 || !errors.Is(err, errRootfsLaunchRefused) {
			t.Fatalf("the tenant's PATH found the command (%d calls, err %v, argv0 %q)", c.calls, err, c.argv0)
		}
	})
}

// C4: a tenant file that tries to steer the launch through fields the
// rootfs shape does not have, or through its environment, changes
// nothing root decided: the same binary, argv and working dir run.
func TestRootfsLaunchTenantEnvCannotChangeArgvWorkingDirOrBinary(t *testing.T) {
	f := newRootfsExecFixture(t)
	root := goodRootLaunch(f)
	root.WorkingDir = f.imagePath("app")
	f.root = root
	f.plantTenantExecutable(t, "serve") // the tenant's PATH holds its own serve
	f.writeBoth(t)
	// Rewrite the tenant file by hand with extra keys a binary or rootfs
	// launch never reads.
	dir := filepath.Join(f.dataDir, "instances", f.iid)
	raw, err := os.ReadFile(filepath.Join(dir, instancectl.LaunchFileName(instancectl.RoleRun)))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["working_dir"] = f.dataDir
	m["command"] = []string{"/bin/sh"}
	m["env"] = append(f.tenant.Env, "PWD="+f.dataDir, "SHELL=/bin/sh")
	raw, _ = json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, instancectl.LaunchFileName(instancectl.RoleRun)), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var c captured
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err != nil {
		t.Fatal(err)
	}
	if c.argv0 != f.imagePath("app/serve") {
		t.Errorf("binary = %q, want root's %q", c.argv0, f.imagePath("app/serve"))
	}
	if !reflect.DeepEqual(c.argv, root.Argv) {
		t.Errorf("argv = %v, want root's %v", c.argv, root.Argv)
	}
	if wd, _ := os.Getwd(); wd != f.imagePath("app") {
		t.Errorf("cwd = %q, want root's working_dir %q", wd, f.imagePath("app"))
	}
}

// The tenant half is read beneath the instance directory, never through
// a symlink, as the binary shape reads its launch file.
func TestRootfsLaunchRefusesASymlinkedTenantFile(t *testing.T) {
	f := newRootfsExecFixture(t)
	f.root = goodRootLaunch(f)
	f.writeBoth(t)
	dir := filepath.Join(f.dataDir, "instances", f.iid)
	name := instancectl.LaunchFileName(instancectl.RoleRun)
	elsewhere := filepath.Join(t.TempDir(), name)
	if err := os.Rename(filepath.Join(dir, name), elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	var c captured
	err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec)
	if err == nil || c.calls != 0 || !errors.Is(err, errRootfsLaunchRefused) || !errors.Is(err, errSymlinkOrEscape) {
		t.Errorf("symlinked tenant file: err = %v, calls = %d", err, c.calls)
	}
}

func TestRootfsLaunchChdirsToTheManifestWorkingDir(t *testing.T) {
	f := newRootfsExecFixture(t)
	root := goodRootLaunch(f)
	root.WorkingDir = f.imagePath("app")
	root.Argv = []string{"bin/rails", "server"}
	f.plantImageExecutable(t, "app/bin/rails")
	f.root = root
	f.writeBoth(t)
	var c captured
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err != nil {
		t.Fatal(err)
	}
	if c.argv0 != f.imagePath("app/bin/rails") {
		t.Errorf("a slashed relative command resolves against working_dir; got %q", c.argv0)
	}
	if wd, _ := os.Getwd(); wd != f.imagePath("app") {
		t.Errorf("cwd = %q, want the manifest's working_dir", wd)
	}
}

// rootfsTree builds TestResolveRootfsCommand's tree under t.TempDir():
// usr/bin/bundle 0755, app/bin/rails 0755, app/README 0644,
// opt/x/bundle 0755, app/sub/bin/rails 0755, app/link -> sub/deep
// (relative), app/sub/deep/ (a directory), app/bin/node 0755.
func rootfsTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]os.FileMode{
		"usr/bin/bundle":    0o755,
		"app/bin/rails":     0o755,
		"app/README":        0o644,
		"opt/x/bundle":      0o755,
		"app/sub/bin/rails": 0o755,
		"app/bin/node":      0o755,
	}
	for rel, mode := range files {
		p := root + "/" + rel
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(root+"/app/sub/deep", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/deep", root+"/app/link"); err != nil {
		t.Fatal(err)
	}
	return root
}

// Plan 1's path rule (preflight 2.15, 2.16, 6.1, 6.3): candidates are never
// cleaned and the kernel resolves them. The test runs over a real tree with
// RELATIVE symlinks and a stat that prefixes the tree's root by string
// concatenation (never filepath.Join), so the kernel's walk is what decides.
// Tree: usr/bin/bundle 0755, app/bin/rails 0755, app/README 0644,
// opt/x/bundle 0755, app/sub/bin/rails 0755, app/link -> sub/deep (relative),
// app/sub/deep/ (a directory), app/bin/node 0755.
func TestResolveRootfsCommand(t *testing.T) {
	root := rootfsTree(t) // builds the tree above under t.TempDir()
	stat := func(p string) (os.FileInfo, error) { return os.Stat(root + p) }
	cases := []struct {
		argv0, path string
		pathSet     bool
		wd, want    string
		err         bool
	}{
		{"/usr/bin/bundle", "", false, "", "/usr/bin/bundle", false},
		{"bundle", "/opt/x:/usr/bin", true, "", "/opt/x/bundle", false},           // the manifest's PATH wins, first hit
		{"bundle", "", false, "", "/usr/bin/bundle", false},                       // PATH unset: DefaultImagePath, which holds /usr/bin
		{"bundle", "", true, "", "", true},                                        // PATH="" is one empty entry, ".", from "/": no /bundle
		{"rails", "", true, "/app/bin", "/app/bin/./rails", false},                // PATH="": "." is the working dir
		{"rails", "bin:/usr/bin", true, "/app", "/app/bin/rails", false},          // a relative entry is taken from the working dir
		{"rails", "", false, "", "", true},                                        // nowhere on the default PATH
		{"bin/rails", "", false, "/app", "/app/bin/rails", false},                 // a slash: relative to working_dir
		{"README", "/app", true, "", "", true},                                    // on the PATH but not executable
		{"../bin/rails", "", false, "/app/x", "", true},                           // /app/x is missing: ENOENT past it, never a lexical /app/bin/rails
		{"../bin/rails", "", false, "/app/link", "/app/link/../bin/rails", false}, // ".." after the symlink: /app/sub/bin/rails
		{"", "", false, "", "", true},
		{"app/bin/rails", "", false, "", "/app/bin/rails", false}, // a slash and no working_dir: from "/", never the unit's cwd
		{"bin", "/app", true, "", "", true},                       // a directory is not a command
		{"rails", "/:bin", true, "", "", true},                    // "/" has no rails, and "bin" from "/" has none either
	}
	for _, c := range cases {
		got, err := ResolveRootfsCommand(c.argv0, c.path, c.pathSet, c.wd, stat)
		if (err != nil) != c.err || got != c.want {
			t.Errorf("ResolveRootfsCommand(%q, %q, %v, %q) = %q, %v; want %q, err=%v", c.argv0, c.path, c.pathSet, c.wd, got, err, c.want, c.err)
		}
	}
	// The symlink case resolves to the file the kernel finds, not the
	// lexical one (app/bin/rails exists too, as a decoy).
	a, _ := os.Stat(root + "/app/link/../bin/rails")
	b, _ := os.Stat(root + "/app/sub/bin/rails")
	if a == nil || b == nil || !os.SameFile(a, b) {
		t.Error("the candidate does not resolve through the symlink first")
	}
}

func TestMergeRootfsEnvKeepsOneEntryPerKeyTenantOnTop(t *testing.T) {
	got := MergeRootfsEnv(
		map[string]string{"B": "manifest", "A": "manifest", "C": "manifest"},
		[]string{"C=tenant", "D=agent", "C=tenant-last"},
	)
	want := []string{"A=manifest", "B=manifest", "C=tenant-last", "D=agent"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MergeRootfsEnv = %v, want %v", got, want)
	}
}

// Preflight 2.17: the production ownership check, unreplaced, on a file this
// (non-root) test owns, refuses it.
func TestRealRootLaunchOwnedRefusesAFileNotOwnedByRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: every file the test makes is root's")
	}
	p := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := realRootLaunchOwned(p); err == nil {
		t.Fatal("a launch file owned by the test's uid passed the root-ownership check")
	}
}

// The real check on a file root does own passes; a symlink to it does
// not (the check is on the path itself, never what it points at).
func TestRealRootLaunchOwnedTakesRootsFileAndNotALinkToIt(t *testing.T) {
	good := ""
	for _, p := range []string{"/etc/passwd", "/etc/hostname", "/etc/os-release"} {
		if err := realRootLaunchOwned(p); err == nil {
			good = p
			break
		}
	}
	if good == "" {
		t.Skip("no root-owned, not world-writable regular file under /etc")
	}
	link := filepath.Join(t.TempDir(), "launch.json")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if err := realRootLaunchOwned(link); err == nil {
		t.Error("a symlink passed the root-ownership check")
	}
}

// fakeInfo is an os.FileInfo with a chosen owner and mode, for the rule
// the real check applies to the file and to its parent.
type fakeInfo struct {
	os.FileInfo
	mode os.FileMode
	uid  uint32
}

func (f fakeInfo) Mode() os.FileMode { return f.mode }
func (f fakeInfo) Sys() any          { return &syscall.Stat_t{Uid: f.uid} }

func TestRootOwnedRuleRefusesAnotherOwnerWorldWriteAndTheWrongKind(t *testing.T) {
	cases := []struct {
		name string
		fi   fakeInfo
		dir  bool
		ok   bool
	}{
		{"root file 0644", fakeInfo{mode: 0o644}, false, true},
		{"root dir 0755", fakeInfo{mode: os.ModeDir | 0o755}, true, true},
		{"file of uid 1000", fakeInfo{mode: 0o644, uid: 1000}, false, false},
		{"dir of uid 1000", fakeInfo{mode: os.ModeDir | 0o755, uid: 1000}, true, false},
		{"world-writable file", fakeInfo{mode: 0o646}, false, false},
		{"world-writable dir", fakeInfo{mode: os.ModeDir | 0o757}, true, false},
		{"sticky world-writable dir", fakeInfo{mode: os.ModeDir | os.ModeSticky | 0o777}, true, false},
		{"symlink as the file", fakeInfo{mode: os.ModeSymlink | 0o777}, false, false},
		{"directory as the file", fakeInfo{mode: os.ModeDir | 0o755}, false, false},
		{"file as the parent", fakeInfo{mode: 0o644}, true, false},
	}
	for _, c := range cases {
		err := rootOwnedNotWorldWritable(c.fi, c.dir)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

// Preflight 1.1: worker is a rootfs role only, on both commands.
func TestWorkerRoleNeedsRootfs(t *testing.T) {
	// parseExecArgs and parseExitArgs are RunExec's and RunExit's flag and
	// role parsing, factored out so the rule is testable without exiting.
	if _, err := parseExecArgs([]string{"worker", "shop.example.com:jobs"}); err == nil {
		t.Error("instance-exec took worker without --rootfs")
	}
	if c, err := parseExecArgs([]string{"--rootfs", "worker", "shop.example.com:jobs"}); err != nil || !c.rootfs || c.role != instancectl.RoleWorker || c.inst != "shop.example.com:jobs" {
		t.Errorf("instance-exec --rootfs worker: %+v, %v", c, err)
	}
	if _, err := parseExitArgs([]string{"worker", "shop.example.com:jobs"}); err == nil {
		t.Error("instance-exit took worker without --rootfs")
	}
	if c, err := parseExitArgs([]string{"--rootfs", "worker", "shop.example.com:jobs"}); err != nil || c.role != instancectl.RoleWorker {
		t.Errorf("instance-exit --rootfs worker: %+v, %v", c, err)
	}
	for _, role := range []string{"run", "seed", "sidecar", "cmd"} {
		if _, err := parseExecArgs([]string{role, "shop.example.com"}); err != nil {
			t.Errorf("instance-exec %s: %v", role, err)
		}
		if _, err := parseExitArgs([]string{role, "shop.example.com"}); err != nil {
			t.Errorf("instance-exit %s: %v", role, err)
		}
	}
	if _, err := parseExecArgs([]string{"--rootfs", "bogus", "shop.example.com"}); err == nil {
		t.Error("instance-exec took an unknown role")
	}
}

// A rootfs unit never takes the claim launch: root's launch file is the
// whole command, and the claim reservation is a binary run's.
func TestRootfsRefusesTheClaimReservation(t *testing.T) {
	if _, err := parseExecArgs([]string{"--rootfs", "--claim-reservation", instancectl.ClaimExecSnapshot, "run", "shop.example.com"}); err == nil {
		t.Error("instance-exec took --rootfs with --claim-reservation")
	}
	if c, err := parseExecArgs([]string{"--claim-reservation", instancectl.ClaimExecSnapshot, "run", "shop.example.com"}); err != nil || c.claim != instancectl.ClaimExecSnapshot {
		t.Errorf("the binary claim launch: %+v, %v", c, err)
	}
	if _, err := parseExecArgs([]string{"--claim-reservation", instancectl.ClaimExecSnapshot, "seed", "shop.example.com"}); err == nil {
		t.Error("the claim launch took a seed")
	}
}

// Ship (Plan 1) and box resolve a bare command along the same default PATH.
func TestDefaultImagePathIsShipsDefault(t *testing.T) {
	if DefaultImagePath != rootfsimage.DefaultPath {
		t.Fatalf("DefaultImagePath %q, rootfsimage.DefaultPath %q", DefaultImagePath, rootfsimage.DefaultPath)
	}
}

func TestWorkerAndGenInstancesResolveTheirRootfsFiles(t *testing.T) {
	iid, name, err := launchTarget(instancectl.RoleWorker, "shop.example.com:jobs")
	if err != nil || iid != "shop.example.com" || name != instancectl.WorkerLaunchFileName("jobs") {
		t.Errorf("worker launchTarget = %q %q %v", iid, name, err)
	}
	if _, _, err := launchTarget(instancectl.RoleWorker, "shop.example.com"); err == nil {
		t.Error("a worker unit without a name was accepted")
	}
	if _, _, err := launchTarget(instancectl.RoleWorker, "shop.example.com:7"); err == nil {
		t.Error("a worker unit took a generation's instance string")
	}
	if _, _, err := launchTarget(instancectl.RoleRun, "shop.example.com:jobs"); err == nil {
		t.Error("a run unit accepted a worker instance string")
	}
	iid, name, err = launchTarget(instancectl.RoleRun, "shop.example.com:7")
	if err != nil || iid != "shop.example.com" || name != instancectl.GenLaunchFileName(7) {
		t.Errorf("rootfs gen launchTarget = %q %q %v", iid, name, err)
	}
	iid, rec, err := recordTarget(instancectl.RoleWorker, "shop.example.com:jobs", strings.Repeat("ab", 16))
	if err != nil || iid != "shop.example.com" || rec != instancectl.WorkerExitRecordName("jobs", strings.Repeat("ab", 16)) {
		t.Errorf("worker recordTarget = %q %q %v", iid, rec, err)
	}
	if _, _, err := recordTarget(instancectl.RoleWorker, "shop.example.com", strings.Repeat("ab", 16)); err == nil {
		t.Error("a worker exit record without a name was accepted")
	}
}

func TestRootfsWorkerLaunchReadsTheWorkersOwnTenantFile(t *testing.T) {
	f := newRootfsExecFixture(t)
	f.tenant.Process = "jobs"
	dir := filepath.Join(f.dataDir, "instances", f.iid)
	b, _ := json.Marshal(f.tenant)
	if err := os.WriteFile(filepath.Join(dir, instancectl.WorkerLaunchFileName("jobs")), b, 0o600); err != nil {
		t.Fatal(err)
	}
	root := goodRootLaunch(f)
	root.Process = "jobs"
	f.writeRoot(t, root)
	var c captured
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleWorker, instancectl.WorkerInstance(f.iid, "jobs"), c.exec); err != nil {
		t.Fatal(err)
	}
	if c.calls != 1 || c.argv0 != f.imagePath("app/serve") {
		t.Errorf("worker exec = %+v", c)
	}
}

func TestWriteExitRecordKeysAWorkerRecordByName(t *testing.T) {
	run := t.TempDir()
	iid := "shop.example.com"
	if err := os.MkdirAll(filepath.Join(run, "instances", iid), 0o700); err != nil {
		t.Fatal(err)
	}
	inv := strings.Repeat("cd", 16)
	env := envOf(map[string]string{"INVOCATION_ID": inv})
	if err := writeExitRecord(run, instancectl.RoleWorker, instancectl.WorkerInstance(iid, "jobs"), env, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(run, "instances", iid, instancectl.WorkerExitRecordName("jobs", inv))); err != nil {
		t.Errorf("worker exit record: %v", err)
	}
}

func TestBinaryTrampolineRefusesARootfsLaunchFileAndTheReverse(t *testing.T) {
	f := newRootfsExecFixture(t)
	f.root = goodRootLaunch(f)
	f.writeBoth(t)
	var c captured
	if err := execLaunch(f.dataDir, instancectl.RoleRun, f.iid, c.exec); err == nil || c.calls != 0 {
		t.Fatalf("the binary shape ran a schema-2 launch file: %v", err)
	}
	// And a binary (schema 1) tenant file under --rootfs.
	writeLaunch(t, filepath.Join(f.dataDir, "instances", f.iid), instancectl.RoleRun, instancectl.Launch{Schema: 1, Host: f.host, Argv: []string{"/opt/carlos/live/" + f.host}, Env: nil})
	if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err == nil || c.calls != 0 {
		t.Fatalf("the rootfs shape ran a schema-1 launch file: %v", err)
	}
}

// A rootfs process always has a HOME, as under Docker and the OCI
// runtimes. Without one Ruby's Dir.home asks getlogin_r, which answers
// ENODEV on a session's terminal because /dev/pts is hidden, and
// `carlos console` on a Rails app stopped at start (Plan 6 Task 15, dev).
// A HOME the image's config, the app or the instance sets is kept.
func TestRootfsLaunchGivesAProcessAHome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		manifest   map[string]string
		tenantHome string
		want       string
	}{
		{"none set", nil, "", DefaultRootfsHome},
		{"the manifest's", map[string]string{"HOME": "/rails"}, "", "/rails"},
		{"the instance's", nil, "/srv/home", "/srv/home"},
		{"set empty", map[string]string{"HOME": ""}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRootfsExecFixture(t)
			if tc.tenantHome != "" {
				f.tenant.Env = append(f.tenant.Env, "HOME="+tc.tenantHome)
				f.writeTenant(t)
			}
			env := map[string]string{"PATH": f.imagePath("app") + ":" + f.imagePath("usr/bin")}
			for k, v := range tc.manifest {
				env[k] = v
			}
			f.writeRoot(t, instancectl.RootfsLaunch{Schema: 1, Host: f.host, Process: "web", Argv: []string{"serve"}, Env: env, Version: "v1", Digest: f.digest})
			var c captured
			if err := execRootfsLaunch(f.dataDir, f.rootLaunch, instancectl.RoleRun, f.iid, c.exec); err != nil {
				t.Fatal(err)
			}
			got, ok := envMap(c.env)["HOME"]
			if !ok || got != tc.want {
				t.Errorf("HOME = %q (set %v), want %q", got, ok, tc.want)
			}
			if dups := duplicateKeys(c.env); len(dups) > 0 {
				t.Errorf("duplicate env keys %v", dups)
			}
		})
	}
}
