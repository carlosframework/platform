package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestSandboxUpdateUnitsWithMissingDirectories(t *testing.T) {
	root := t.TempDir()
	for _, cfg := range []claimUnitSettings{{}, {enabled: true, data: "/data", opt: "/opt/carlos"}, {demo: demo.Config{Account: "demo", Fleet: "dev", Domain: "demo.example"}}, {demo: demo.Config{Account: "demo", Fleet: "dev", Domain: "demo.example", BuildWorker: true}}} {
		for name, path := range map[string]string{claimControlUnit: "/var/lib/carlos/oci-rootfs", "carlos-runsc.service": "/opt/carlos/runsc"} {
			raw, err := unitsFS.ReadFile("units/" + name)
			if err != nil {
				t.Fatal(err)
			}
			installed := claimUnitContent(name, raw, cfg)
			target := filepath.Join(root, "etc/systemd/system", name)
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				t.Fatal(err)
			}
			if err := writeFileDurable(target, installed, 0644); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), "ReadWritePaths=-"+path+"\n") || strings.Contains(string(got), "ReadWritePaths="+path+"\n") {
				t.Errorf("%s requires missing directory %s", name, path)
			}
			if _, err := os.Lstat(filepath.Join(root, path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old updater created %s: %v", path, err)
			}
		}
	}
}

func TestSandboxUpdateAdoptCreatesDirectories(t *testing.T) {
	for _, mode := range []string{"systemd", "gvisor"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			etc, opt := filepath.Join(root, "etc"), filepath.Join(root, "opt/carlos")
			unitDir := filepath.Join(etc, "systemd/system")
			for _, dir := range []string{unitDir, filepath.Join(etc, "carlos")} {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(etc, "carlos/host.env"), []byte("CARLOS_EXEC_SANDBOX="+mode+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, name := range systemUnitFiles {
				raw, err := unitsFS.ReadFile("units/" + name)
				if err != nil {
					t.Fatal(err)
				}
				// As this build installs it: the helper socket is rendered
				// from the box's host.env.
				raw = claimUnitContent(name, raw, fixtureClaimSettings(etc))
				if err := os.WriteFile(filepath.Join(unitDir, name), raw, 0644); err != nil {
					t.Fatal(err)
				}
			}
			paths := map[string]os.FileMode{filepath.Join(root, "var/lib/carlos/oci-rootfs"): 0700, filepath.Join(opt, "runsc"): 0755}
			for path := range paths {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("not an old box: %s: %v", path, err)
				}
			}
			probe := func(args ...string) (string, error) {
				if args[1] == dbReadSocketUnit {
					if args[0] == "is-active" {
						return "inactive", systemctlExit(3)
					}
					return "disabled", systemctlExit(1)
				}
				if args[0] == "is-active" {
					return "active", nil
				}
				return "enabled", nil
			}
			call := func(args ...string) (string, error) {
				t.Errorf("already armed box changed units: %v", args)
				return "", nil
			}
			ensureSystemUnits(etc, filepath.Join(systemRootDir(opt), systemLockFile), call, probe, t.Logf)
			for path, mode := range paths {
				st, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				stat := st.Sys().(*syscall.Stat_t)
				if !st.IsDir() || st.Mode().Perm() != mode || stat.Uid != uint32(os.Geteuid()) || stat.Gid != uint32(os.Getegid()) {
					t.Fatalf("%s: mode=%v uid=%d gid=%d", path, st.Mode(), stat.Uid, stat.Gid)
				}
				t.Logf("%s mode=%04o uid=%d gid=%d", path, st.Mode().Perm(), stat.Uid, stat.Gid)
			}
		})
	}
}

func TestRunscEnsureMissingDirectory(t *testing.T) {
	const root = "/opt/carlos/runsc"
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Skipf("requires absent %s: %v", root, err)
	}
	for _, mode := range []string{"systemd", "gvisor"} {
		t.Run(mode, func(t *testing.T) {
			getenv := func(k string) string {
				if k == "CARLOS_EXEC_SANDBOX" {
					return mode
				}
				return ""
			}
			err := ensureRunsc(context.Background(), getenv, nil, func(context.Context, ...string) (string, error) {
				t.Error("missing runtime reached systemctl")
				return "", nil
			})
			if mode == "systemd" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, execsandbox.ErrRunsc) || !strings.Contains(err.Error(), root) {
				t.Fatalf("want EXEC-SANDBOX-RUNSC with directory, got %v", err)
			}
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("created runtime directory: %v", err)
			}
		})
	}
	r := &runscReadiness{next: time.Now().Add(time.Hour)}
	for range 2 {
		if err := r.check(context.Background()); !errors.Is(err, execsandbox.ErrRunsc) {
			t.Fatalf("Ready accepted missing runtime: %v", err)
		}
	}
}

// oldSandboxBox lays out a box a v0.34.33 updater left behind: every unit
// installed, host.env as given, and neither live sandbox directory.
func oldSandboxBox(t *testing.T, hostEnv string) (etc, opt string, dirs map[string]os.FileMode) {
	t.Helper()
	root := t.TempDir()
	etc, opt = filepath.Join(root, "etc"), filepath.Join(root, "opt/carlos")
	unitDir := filepath.Join(etc, "systemd/system")
	for _, dir := range []string{unitDir, filepath.Join(etc, "carlos")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(etc, "carlos/host.env"), []byte(hostEnv), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range systemUnitFiles {
		raw, err := unitsFS.ReadFile("units/" + name)
		if err != nil {
			t.Fatal(err)
		}
		// As this build installs it: the helper socket is rendered from the
		// box's host.env.
		raw = claimUnitContent(name, raw, fixtureClaimSettings(etc))
		if err := os.WriteFile(filepath.Join(unitDir, name), raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	dirs = map[string]os.FileMode{filepath.Join(root, "var/lib/carlos/oci-rootfs"): 0700, filepath.Join(opt, "runsc"): 0755}
	for path := range dirs {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("not an old box: %s: %v", path, err)
		}
	}
	return etc, opt, dirs
}

func armedUnitsProbe(args ...string) (string, error) {
	if len(args) > 1 && args[1] == dbReadSocketUnit {
		if args[0] == "is-active" {
			return "inactive", systemctlExit(3)
		}
		return "disabled", systemctlExit(1)
	}
	switch args[0] {
	case "is-active":
		return "active", nil
	case "is-enabled":
		return "enabled", nil
	}
	return "", nil
}

// The first pass of the new build creates both directories even when it
// ends early: the old update's apply still holds the lock (a stage request
// during its soak), host.env cannot be parsed, or systemctl says nothing.
func TestSandboxUpdateDirectoriesBeforeEveryEarlyReturn(t *testing.T) {
	for _, tc := range []struct {
		name, hostEnv string
		locked        bool
		probe         func(...string) (string, error)
	}{
		{name: "apply holds the lock", hostEnv: "CARLOS_EXEC_SANDBOX=systemd\n", locked: true, probe: armedUnitsProbe},
		{name: "demo host.env unparseable", hostEnv: "CARLOS_DEMO_BOX=1\nCARLOS_DEMO_ACCOUNT=\"open\n", probe: armedUnitsProbe},
		{name: "systemctl silent", hostEnv: "", probe: func(...string) (string, error) { return "", errors.New("no systemctl") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			etc, opt, dirs := oldSandboxBox(t, tc.hostEnv)
			lockPath := filepath.Join(systemRootDir(opt), systemLockFile)
			if tc.locked {
				if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
					t.Fatal(err)
				}
				held, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
				if err := flockExclusiveNonblock(held); err != nil {
					t.Fatal(err)
				}
			}
			call := func(args ...string) (string, error) {
				t.Errorf("early-return pass ran systemctl %v", args)
				return "", nil
			}
			ensureSystemUnits(etc, lockPath, call, tc.probe, t.Logf)
			for path, mode := range dirs {
				st, err := os.Lstat(path)
				if err != nil || !st.IsDir() || st.Mode().Perm() != mode {
					t.Fatalf("%s not created %04o: %v %v", path, mode, st, err)
				}
			}
		})
	}
}

// A group member's directories still wait for its maintenance permit.
func TestSandboxUpdateDirectoriesGroupWaitsForPermit(t *testing.T) {
	etc, opt, dirs := oldSandboxBox(t, "")
	if err := os.WriteFile(filepath.Join(etc, "carlos/group.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(args ...string) (string, error) {
		t.Errorf("unpermitted group pass ran systemctl %v", args)
		return "", nil
	}
	ensureSystemUnits(etc, filepath.Join(systemRootDir(opt), systemLockFile), call, armedUnitsProbe, t.Logf)
	for path := range dirs {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("group member without a permit created %s: %v", path, err)
		}
	}
}

// instance-control started before oci-rootfs existed sees it read-only:
// systemd skipped the optional ReadWritePaths= entry. In gVisor mode the
// first pass restarts it once; with the path mounted, in systemd mode, or
// with no running service it does nothing.
func TestSandboxUpdateControlRestartForNewRootfs(t *testing.T) {
	for _, tc := range []struct {
		name, mode, pid string
		mounted, want   bool
		parent, garbled bool
		// Census R1 P1: the observation is bound to one control invocation.
		exited, wrongCgroup, newInvocation, probeErr bool
	}{
		{name: "gvisor, started before the directory", mode: "gvisor", pid: "4242", want: true},
		{name: "gvisor, path mounted", mode: "gvisor", pid: "4242", mounted: true},
		// R1 P2-2: a writable parent covers the path with no mount of its own.
		{name: "gvisor, writable parent", mode: "gvisor", pid: "4242", parent: true},
		{name: "gvisor, malformed table", mode: "gvisor", pid: "4242", garbled: true},
		{name: "gvisor, not running", mode: "gvisor", pid: "0"},
		{name: "gvisor, PID gone or replaced before the read", mode: "gvisor", pid: "4242", exited: true},
		{name: "gvisor, PID belongs to another cgroup", mode: "gvisor", pid: "4242", wrongCgroup: true},
		{name: "gvisor, invocation changed during the read", mode: "gvisor", pid: "4242", newInvocation: true},
		{name: "gvisor, show fails", mode: "gvisor", pid: "4242", probeErr: true},
		{name: "systemd", mode: "systemd", pid: "4242"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			etc, opt, _ := oldSandboxBox(t, "CARLOS_EXEC_SANDBOX="+tc.mode+"\n")
			rootfs := filepath.Join(filepath.Dir(etc), "var/lib/carlos/oci-rootfs")
			group := "/system.slice/" + claimControlUnit
			old := controlProcess
			t.Cleanup(func() { controlProcess = old })
			controlProcess = func(pid string) ([]byte, []byte, error) {
				if pid != tc.pid {
					t.Errorf("process %q, want %q", pid, tc.pid)
				}
				if tc.exited {
					// The descriptor's process is gone: what ESRCH looks like.
					return nil, nil, syscall.ESRCH
				}
				cgroup := "0::" + group + "\n"
				if tc.wrongCgroup {
					// A recycled PID: an agent child in carlos-edge's namespace.
					cgroup = "0::/carlos.slice/carlos-edge.service\n"
				}
				table := "22 1 259:1 / / ro,relatime shared:1 - ext4 /dev/root rw\n31 22 259:1 /run/carlos-control /run/carlos-control rw,relatime shared:9 - tmpfs tmpfs rw\n"
				if tc.mounted {
					table += "40 22 259:1 " + rootfs + " " + rootfs + " rw,relatime shared:1 - ext4 /dev/root rw\n"
				}
				if tc.parent {
					parent := filepath.Dir(rootfs)
					table += "41 22 259:1 " + parent + " " + parent + " rw,relatime shared:1 - ext4 /dev/root rw\n"
				}
				if tc.garbled {
					table += "42 22 259:1 " + rootfs + "\n"
				}
				return []byte(cgroup), []byte(table), nil
			}
			shows := 0
			probe := func(args ...string) (string, error) {
				if args[0] == "show" && (args[1] == demoBuildsSlice || args[1] == imageSocketUnit) {
					// The adopt pass's loaded-unit checks; no answer is no difference.
					return "", nil
				}
				if args[0] == "show" {
					if strings.Join(args, " ") != "show -p MainPID,InvocationID,ControlGroup "+claimControlUnit {
						t.Errorf("probe %v", args)
					}
					if tc.probeErr {
						return "MainPID=" + tc.pid + "\nInvocationID=aa\nControlGroup=" + group + "\n", errors.New("bus")
					}
					shows++
					inv := "aa"
					if tc.newInvocation && shows%2 == 0 {
						inv = "bb"
					}
					return "MainPID=" + tc.pid + "\nInvocationID=" + inv + "\nControlGroup=" + group + "\n", nil
				}
				return armedUnitsProbe(args...)
			}
			var calls []string
			call := func(args ...string) (string, error) {
				calls = append(calls, strings.Join(args, " "))
				return "", nil
			}
			// Repeated passes: a healthy namespace is never restarted, and an
			// unhealthy one is asked to restart on each pass it stays unhealthy.
			ensureSystemUnits(etc, filepath.Join(systemRootDir(opt), systemLockFile), call, probe, t.Logf)
			if !tc.want {
				ensureSystemUnits(etc, filepath.Join(systemRootDir(opt), systemLockFile), call, probe, t.Logf)
			}
			want := []string(nil)
			if tc.want {
				want = []string{"try-restart " + claimControlUnit}
			}
			if strings.Join(calls, "|") != strings.Join(want, "|") {
				t.Fatalf("systemctl calls %q, want %q", calls, want)
			}
		})
	}
}

// R1 P2-1: the new build's first pass may be an apply that installs
// nothing (a no-op request, or the build already on disk). It too creates
// both live directories; a group member without a permit does not.
func TestSandboxUpdateApplyWithoutInstallCreatesDirectories(t *testing.T) {
	for _, tc := range []struct {
		name  string
		noOp  bool
		group bool
	}{
		{name: "same version"},
		{name: "no-op request", noOp: true},
		{name: "group without permit", group: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newApplyFixture(t, "stable", "v2")
			f.promote("v2", []byte("#!/bin/sh\necho carlos v2\n"), tc.noOp)
			f.answer["version:"+systemBinaryPath(f.a.optDir)] = "carlos v2\n"
			if tc.group {
				if err := os.MkdirAll(filepath.Join(f.a.etcDir, "carlos"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.a.etcDir, "carlos/group.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			dirs := map[string]os.FileMode{filepath.Join(filepath.Dir(f.a.etcDir), "var/lib/carlos/oci-rootfs"): 0700, filepath.Join(f.a.optDir, "runsc"): 0755}
			for path := range dirs {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("not an old box: %s: %v", path, err)
				}
			}
			err := f.a.Run(context.Background(), false)
			t.Logf("run: %v; result %+v", err, f.result())
			if !tc.group {
				if r := f.result(); r == nil || r.Outcome != systemOutcomeNoted {
					t.Fatalf("result = %+v", r)
				}
			}
			for path, mode := range dirs {
				st, err := os.Lstat(path)
				if tc.group {
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("group member without a permit created %s: %v", path, err)
					}
					continue
				}
				if err != nil || !st.IsDir() || st.Mode().Perm() != mode {
					t.Fatalf("%s not created %04o: %v %v", path, mode, st, err)
				}
			}
		})
	}
}

func TestMountWritableJudgesTheContainingMount(t *testing.T) {
	const path = "/var/lib/carlos/oci-rootfs"
	root := "22 1 259:1 / / ro,relatime shared:1 - ext4 /dev/root rw\n"
	for _, tc := range []struct {
		name, table     string
		writable, known bool
	}{
		{"read-only root only", root, false, true},
		{"exact rw mount", root + "40 22 259:1 /var/lib/carlos/oci-rootfs /var/lib/carlos/oci-rootfs rw,relatime - ext4 /dev/root rw\n", true, true},
		{"rw parent", root + "41 22 259:1 /var/lib/carlos /var/lib/carlos rw,nosuid - ext4 /dev/root rw\n", true, true},
		{"rw parent, ro child over it", root + "41 22 259:1 /var/lib/carlos /var/lib/carlos rw - ext4 /dev/root rw\n43 41 259:1 /var/lib/carlos/oci-rootfs /var/lib/carlos/oci-rootfs ro - ext4 /dev/root rw\n", false, true},
		{"later mount over the same point wins", root + "40 22 259:1 / /var/lib/carlos/oci-rootfs rw - ext4 /dev/root rw\n44 40 259:1 / /var/lib/carlos/oci-rootfs ro - ext4 /dev/root rw\n", false, true},
		{"sibling prefix is not a parent", root + "45 22 259:1 /var/lib/carlos-app /var/lib/carlos-app rw - ext4 /dev/root rw\n", false, true},
		{"escaped mount point", root + "46 22 259:1 /x /var/lib/carlos\\040x rw - ext4 /dev/root rw\n", false, true},
		{"truncated line", root + "47 22 259:1 /var/lib/carlos\n", false, false},
		{"no separator", "22 1 259:1 / / rw,relatime shared:1 x ext4 /dev/root rw\n", false, false},
		{"bad escape", root + "48 22 259:1 / /var/\\9zz rw - ext4 /dev/root rw\n", false, false},
		{"empty", "", false, false},
		{"no rw or ro option", "22 1 259:1 / / relatime - ext4 /dev/root rw\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, k := mountWritable([]byte(tc.table), path)
			if w != tc.writable || k != tc.known {
				t.Fatalf("mountWritable = %v, %v; want %v, %v", w, k, tc.writable, tc.known)
			}
		})
	}
}

// The production seam reads both files of one live process, and refuses a
// process that has gone (census R1 P1).
func TestControlProcessReadsOneLiveProcess(t *testing.T) {
	cgroup, mountinfo, err := controlProcess(strconv.Itoa(os.Getpid()))
	if err != nil || !strings.HasPrefix(string(cgroup), "0::") || !strings.Contains(string(mountinfo), " / ") {
		t.Fatalf("own process: %q %q %v", cgroup, mountinfo, err)
	}
	child := exec.Command("true")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := controlProcess(strconv.Itoa(child.Process.Pid)); err == nil {
		t.Skip("the exited child's PID was reused already")
	}
}

// fixtureClaimSettings is what the adopt pass reads from etc's host.env,
// refusals and all: a fixture renders its units as the pass would.
func fixtureClaimSettings(etc string) claimUnitSettings {
	cfg, _ := readClaimUnitSettings(filepath.Join(etc, "carlos", "host.env"))
	return cfg
}
