//go:build linux && rootrunner

package host

import (
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// Installation, route ownership and the local control peer are fixture data.
// Unit source, OCI construction, runtime verification and stop proof are production.
type gvisorLifecycle struct {
	*gvisorFixture
	server         *instancectl.Server
	client         *instancectl.Client
	install        func(string, []byte)
	forgetSkeleton func(string)
	// logs is everything the run's log socket received, the tenant's
	// side of the unit's output (F9).
	logs *gvisorLogCapture
}

// gvisorLogCapture stands where the activator's log listener does: it
// keeps every byte of every connection and counts the connections.
type gvisorLogCapture struct {
	mu            sync.Mutex
	buf           bytes.Buffer
	opened, ended int
}

func (c *gvisorLogCapture) snapshot() (string, int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String(), c.opened, c.ended
}

func gvisorSystemctl(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
	c.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="}
	b, err := c.CombinedOutput()
	if err != nil {
		return string(b), fmt.Errorf("systemctl %v: %w: %s", args, err, strings.TrimSpace(string(b)))
	}
	return string(b), err
}

func newGVisorLifecycle(t *testing.T) *gvisorLifecycle {
	t.Helper()
	f := &gvisorLifecycle{gvisorFixture: newGVisorFixture(t)}
	// Task 2 wrote config.json directly under a 0755 parent. The production
	// writer owns a private 0700 OCI root and refuses a pre-existing wider one.
	if err := os.Chmod("/run/carlos-control/oci", 0700); err != nil {
		t.Fatal(err)
	}
	// The measured fixture hard-linked its two executables. Production safe-open
	// requires a single link, so install an independent app copy here.
	if err := os.Remove("/opt/carlos/app"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("/opt/carlos/carlos"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/opt/carlos/carlos", gvisorFixtureApplet(t), 0755); err != nil {
		t.Fatal(err)
	}
	if err := copyFileDurable("/opt/carlos/carlos", "/opt/carlos/app", 0755); err != nil {
		t.Fatal(err)
	}
	launch := instancectl.Launch{Schema: instancectl.LaunchSchema, Host: gvisorFixtureHost, Argv: []string{"/opt/carlos/live/" + gvisorFixtureHost, "gvisor-lifecycle-app", gvisorFixtureHost}, Env: []string{"GOMEMLIMIT=off"}}
	raw, err := json.Marshal(launch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/data/instances/"+gvisorFixtureHost+"/launch.run.json", raw, 0600); err != nil {
		t.Fatal(err)
	}
	var installed []string
	var mounted []string
	controlDirs := []string{"/run/systemd/system.control/" + instancectl.SliceName(gvisorFixtureHost) + ".d", "/run/systemd/system.control/carlos-demo-builds.slice.d"}
	for _, path := range controlDirs {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("fixture refuses existing override %s: %v", path, err)
		}
	}
	install := func(name string, raw []byte) {
		t.Helper()
		path := filepath.Join("/run/systemd/system", name)
		h, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			t.Fatal(err)
		}
		installed = append(installed, name)
		_, err = h.Write(raw)
		if e := h.Close(); err != nil || e != nil {
			t.Fatal(err, e)
		}
	}
	f.install = install
	// Stop dependencies before removing their files; the outer fixture owns the
	// data roots and removes them only after these real mounts are gone.
	t.Cleanup(func() {
		for _, unit := range []string{instancectl.GVisorUnitName(gvisorFixtureHost), "carlos-instance-gvisor-probe.service", "carlos-edge.service", "carlos-instance-control.service"} {
			gvisorCommand(35*time.Second, "systemctl", "stop", unit)
			gvisorCommand(5*time.Second, "systemctl", "reset-failed", unit)
		}
		for i := len(mounted) - 1; i >= 0; i-- {
			if out, err := gvisorCommand(10*time.Second, "systemctl", "stop", mounted[i]); err != nil {
				t.Errorf("mount cleanup: %s %v", out, err)
			}
		}
		for _, unit := range []string{instancectl.SliceName(gvisorFixtureHost), "carlos-instances.slice", "carlos-demo-builds.slice", "carlos-demo.slice", "carlos.slice"} {
			gvisorCommand(10*time.Second, "systemctl", "stop", unit)
		}
		for _, unit := range []string{instancectl.GVisorUnitName(gvisorFixtureHost), "carlos-instance-gvisor-probe.service", instancectl.SliceName(gvisorFixtureHost)} {
			if err := os.RemoveAll("/run/systemd/system/" + unit + ".d"); err != nil {
				t.Error(err)
			}
		}
		for _, name := range installed {
			if err := os.Remove("/run/systemd/system/" + name); err != nil {
				t.Error(err)
			}
		}
		for _, path := range controlDirs {
			if err := os.RemoveAll(path); err != nil {
				t.Error(err)
			}
		}
		if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
			t.Errorf("reload cleanup: %s %v", out, err)
		}
	})
	for _, unit := range []string{"carlos-instance-gvisor@.service", "carlos-instance-gvisor-probe.service", "carlos-system-recover.service", "carlos.slice", "carlos-instances.slice", "data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount"} {
		raw, err := unitsFS.ReadFile("units/" + unit)
		if err != nil {
			t.Fatal(err)
		}
		install(unit, raw)
	}
	for _, unit := range []string{"carlos-edge.service", "carlos-instance-control.service"} {
		install(unit, []byte("[Service]\nType=exec\nExecStart=/usr/bin/sleep infinity\n"))
	}
	for _, dir := range []string{"/data/instances", "/run/carlos/instances"} {
		raw := filepath.Join(filepath.Dir(dir), ".instances")
		if err := os.Rename(dir, raw); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"/run/carlos/.logs", "/run/carlos/logs"} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
		t.Fatal(out, err)
	}
	for _, unit := range []string{"data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount"} {
		mounted = append(mounted, unit)
		if out, err := gvisorCommand(10*time.Second, "systemctl", "start", unit); err != nil {
			t.Fatal(out, err)
		}
	}
	for _, unit := range []string{"carlos-edge.service", "carlos-instance-control.service"} {
		if out, err := gvisorCommand(10*time.Second, "systemctl", "start", unit); err != nil {
			t.Fatal(out, err)
		}
	}
	logs, err := net.Listen("unix", "/run/carlos/logs/"+gvisorFixtureHost+".run.sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	f.logs = &gvisorLogCapture{}
	go func() {
		for {
			c, err := logs.Accept()
			if err != nil {
				return
			}
			f.logs.mu.Lock()
			f.logs.opened++
			f.logs.mu.Unlock()
			go func() {
				defer c.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := c.Read(buf)
					f.logs.mu.Lock()
					f.logs.buf.Write(buf[:n])
					if err != nil {
						f.logs.ended++
					}
					f.logs.mu.Unlock()
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	pin, err := execsandbox.RunscFor("linux-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	var verifier execsandbox.RunscVerifier
	recovery, err := unitsFS.ReadFile("units/carlos-system-recover.service")
	if err != nil {
		t.Fatal(err)
	}
	f.server = &instancectl.Server{
		SandboxConfigured: execsandbox.Configured("gvisor"), SandboxEffective: execsandbox.EffectiveGVisor,
		DemoBox: true, Systemctl: gvisorSystemctl, CgroupRoot: "/sys/fs/cgroup",
		ExeRoot: "/run/carlos-control/exe", OptDir: "/opt/carlos", DataRoot: "/data/instances", DropInDir: "/run/systemd/system",
		SandboxBaseline: func() error { return checkExecSandboxBaseline("/opt/carlos", "/run/systemd/system", recovery) },
		SandboxRunsc:    func(context.Context) error { return verifier.Verify(execsandbox.RunscPath(pin), pin) },
		HostDemo: func(host string) (*registry.Route, error) {
			if host != gvisorFixtureHost {
				return nil, errors.New("fixture host")
			}
			return &registry.Route{Host: host, DemoID: "fixture", DemoHost: host, DemoLifetime: "fixture", DemoExpiresAt: time.Now().Add(time.Hour).Unix()}, nil
		},
		PeerOK: func(net.Conn) error { return nil }, // fixture controller, no authentication claim
		Logf:   t.Logf,
		Run: func(ctx context.Context, args ...string) (string, error) {
			b, e := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
			return string(b), e
		},
	}
	ctl := f.server.Systemctl
	skeletons := map[string]string{}
	f.forgetSkeleton = func(unit string) { delete(skeletons, unit) }
	ids := map[string]string{"carlos-instance-gvisor-probe.service": "probe", instancectl.GVisorUnitName(gvisorFixtureHost): "run-" + gvisorFixtureHost}
	f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 2 && args[0] == "start" && ids[args[1]] != "" {
			digest, err := gvisorSkeletonDigest(execsandbox.RootfsDir(ids[args[1]]))
			if err != nil {
				return "", err
			}
			skeletons[args[1]] = digest
		}
		out, err := ctl(ctx, args...)
		if len(args) > 0 && (args[0] == "start" || args[0] == "set-property") {
			t.Logf("production control systemctl %q: %v %s", args, err, out)
		}
		if err == nil && len(args) > 0 && args[0] == "show" && strings.Contains(strings.Join(args, " "), "Result,ExecMainCode,ExecMainStatus") {
			t.Logf("production probe exit readback: %s", out)
		}
		if err == nil && len(args) > 0 && args[0] == "show" {
			p := gvisorProperties(out)
			if p["ActiveState"] == "inactive" && p["MainPID"] == "0" && p["ControlPID"] == "0" {
				for _, arg := range args {
					if before, ok := skeletons[arg]; ok {
						after, e := gvisorSkeletonDigest(execsandbox.RootfsDir(ids[arg]))
						if e != nil || after != before {
							return out, fmt.Errorf("runtime changed skeleton %s: before=%s after=%s error=%v", arg, before, after, e)
						}
						t.Logf("production skeleton unchanged after guest exit: %s sha256=%s", arg, after)
						delete(skeletons, arg)
					}
				}
			}
		}
		if err == nil && len(args) > 0 && args[0] == "show" && strings.Contains(strings.Join(args, " "), "MainPID,ControlPID,ControlGroup,ActiveState") {
			group := gvisorProperties(out)["ControlGroup"]
			if strings.HasPrefix(group, "/carlos.slice/") {
				pids, e := os.ReadFile(filepath.Join("/sys/fs/cgroup", group, "cgroup.procs"))
				if e != nil {
					return out, e
				}
				for _, pid := range strings.Fields(string(pids)) {
					exe, e := os.Readlink("/proc/" + pid + "/exe")
					t.Logf("runtime process pid=%s exe=%s read-error=%v", pid, exe, e)
				}
			}
		}
		return out, err
	}
	ln, err := net.Listen("unix", "/run/carlos-control/task9.sock")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.server.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		ln.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	f.client = instancectl.NewClient("/run/carlos-control/task9.sock", execsandbox.EffectiveGVisor)
	return f
}

//go:generate python3 ../../scripts/gvisor-rootrunner-helpers.py
var gvisorAppletGzip string

func gvisorFixtureApplet(t *testing.T) []byte {
	t.Helper()
	return gvisorDecodeHelper(t, gvisorAppletGzip)
}
func gvisorDecodeHelper(t *testing.T, compressed string) []byte {
	t.Helper()
	if compressed == "" {
		t.Fatal("run python3 scripts/gvisor-rootrunner-helpers.py before compiling the host rootrunner binary")
	}
	z, err := gzip.NewReader(strings.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(io.LimitReader(z, execsandbox.BinaryLimit+1))
	z.Close()
	if err != nil || int64(len(raw)) > execsandbox.BinaryLimit {
		t.Fatal("fixture executable bounds", err)
	}
	e, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if e.Class != elf.ELFCLASS64 || e.Machine != elf.EM_AARCH64 {
		t.Fatal("wrong fixture architecture")
	}
	return raw
}

func TestGVisorFixtureApplet(t *testing.T) {
	raw := gvisorFixtureApplet(t)
	t.Logf("focused fixture executable: %d bytes", len(raw))
	if runtime.GOARCH == "arm64" {
		path := filepath.Join(t.TempDir(), "applet")
		if err := os.WriteFile(path, raw, 0755); err != nil {
			t.Fatal(err)
		}
		if out, err := gvisorCommand(10*time.Second, path, "gvisor-fixture-ping"); err != nil {
			t.Fatal(out, err)
		}
	}
}

func (f *gvisorLifecycle) probe() instancectl.ProbeReport {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f.server.RunProbe(ctx)
	report, ready := f.server.Ready()
	f.t.Logf("production probe: %+v", report)
	if !ready {
		if raw, err := os.ReadFile("/run/carlos-control/gvisor-probe.out"); err == nil {
			if len(raw) > 16384 {
				raw = raw[:16384]
			}
			f.t.Logf("guest probe output: %s", raw)
		}
		f.diagnostics("carlos-instance-gvisor-probe.service")
		f.t.Fatalf("production gVisor readiness refused: %+v", report)
	}
	return report
}

func (f *gvisorLifecycle) startRun() string {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := f.client.Parent(ctx, gvisorFixtureHost, 256<<20); err != nil {
		f.t.Fatal("production /parent", err)
	}
	r, err := f.client.Start(ctx, gvisorFixtureHost, instancectl.RoleRun, 256<<20)
	if err != nil {
		f.diagnostics(instancectl.GVisorUnitName(gvisorFixtureHost))
		f.t.Fatal(err)
	}
	if r.Unit != instancectl.GVisorUnitName(gvisorFixtureHost) || r.Sandbox != execsandbox.EffectiveGVisor || r.InvocationID == "" {
		f.t.Fatalf("start: %+v", r)
	}
	return r.Unit
}

func (f *gvisorLifecycle) stopRun(unit string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := f.client.Stop(ctx, gvisorFixtureHost, instancectl.RoleRun); err != nil {
		f.t.Fatal(err)
	}
	out, err := gvisorSystemctl(ctx, "show", unit, "-p", "ActiveState,SubState,Job,MainPID,ControlPID,ControlGroup")
	p := gvisorProperties(out)
	if err != nil || (p["ActiveState"] != "inactive" && p["ActiveState"] != "failed") || (p["SubState"] != "dead" && p["SubState"] != "failed") || p["Job"] != "" && p["Job"] != "0" || p["MainPID"] != "0" || p["ControlPID"] != "0" {
		f.t.Fatalf("stop proof: %s %v", out, err)
	}
	id, err := instancectl.GVisorID(gvisorFixtureHost, instancectl.RoleRun, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, path := range []string{execsandbox.BundleDir(id), execsandbox.RootfsDir(id)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			f.t.Fatalf("retained run files %s: %v", path, err)
		}
	}
	root := filepath.Join("/sys/fs/cgroup/carlos.slice/carlos-instances.slice", instancectl.SliceName(gvisorFixtureHost), unit)
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
		if errors.Is(e, os.ErrNotExist) {
			return nil
		}
		if e != nil {
			return e
		}
		if d.Name() == "cgroup.procs" {
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			if strings.TrimSpace(string(b)) != "" {
				return fmt.Errorf("live process after stop: %s", b)
			}
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *gvisorLifecycle) waitRunDead(unit string) {
	f.t.Helper()
	group := filepath.Join("/sys/fs/cgroup/carlos.slice/carlos-instances.slice", instancectl.SliceName(gvisorFixtureHost), unit)
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		out, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "-p", "ActiveState,SubState,Job,MainPID,ControlPID")
		if err != nil {
			f.t.Fatal(out, err)
		}
		p := gvisorProperties(out)
		job, present := p["Job"]
		if !present || job != "" && job != "0" || p["MainPID"] != "0" || p["ControlPID"] != "0" || (p["ActiveState"] != "inactive" && p["ActiveState"] != "failed") || (p["SubState"] != "dead" && p["SubState"] != "failed") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(group, "cgroup.events"))
		if os.IsNotExist(err) {
			if _, e := os.Stat(group); os.IsNotExist(e) {
				return
			}
		}
		if err != nil {
			f.t.Fatal(err)
		}
		if strings.Contains("\n"+string(b), "\npopulated 0\n") {
			return
		}
	}
	f.diagnostics(unit)
	f.t.Fatal("unit death did not empty the whole cgroup before explicit cleanup")
}

func (f *gvisorLifecycle) guest(command string, n int) map[string]json.RawMessage {
	f.t.Helper()
	var c net.Conn
	var err error
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		c, err = net.DialTimeout("unix", "/run/carlos/instances/"+gvisorFixtureHost+"/app.sock", 200*time.Millisecond)
		if err == nil {
			break
		}
	}
	if err != nil {
		f.diagnostics(instancectl.GVisorUnitName(gvisorFixtureHost))
		f.t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(6 * time.Second))
	if err := json.NewEncoder(c).Encode(map[string]any{"Command": command, "N": n}); err != nil {
		f.t.Fatal(err)
	}
	var result map[string]json.RawMessage
	if err := json.NewDecoder(c).Decode(&result); err != nil {
		f.t.Fatal(err)
	}
	return result
}

func TestRootGVisorTrampoline(t *testing.T) {
	f := newGVisorLifecycle(t)
	f.probe()
	// Root's bundle holds path names, just as the native systemd binds do.
	// Exchange the two fixture source directories after verification but before
	// runsc starts; writes must land in the new directories, not the old inodes.
	ctl := f.server.Systemctl
	f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if len(args) == 2 && args[0] == "start" && args[1] == instancectl.GVisorUnitName(gvisorFixtureHost) {
			for _, parent := range []string{"/data/.instances", "/run/carlos/.instances"} {
				path := filepath.Join(parent, gvisorFixtureHost)
				if err := os.Rename(path, path+"-before-start"); err != nil {
					return "", err
				}
				if err := os.Mkdir(path, 0700); err != nil {
					return "", err
				}
				if err := os.Chown(path, f.uid, f.gid); err != nil {
					return "", err
				}
				if parent == "/data/.instances" {
					raw, err := os.ReadFile(path + "-before-start/launch.run.json")
					if err != nil {
						return "", err
					}
					if err := os.WriteFile(path+"/launch.run.json", raw, 0600); err != nil {
						return "", err
					}
					if err := os.Chown(path+"/launch.run.json", f.uid, f.gid); err != nil {
						return "", err
					}
				}
			}
		}
		return ctl(ctx, args...)
	}
	unit := f.startRun()
	f.server.Systemctl = ctl
	f.checkHardening(unit)
	raw := f.guest("evidence", 0)
	var e struct {
		UID, GID, PID, PPID, SID int
		Groups                   []int
		Env                      []string
		Nofile                   struct{ Cur, Max uint64 }
		Status                   string
		Reaped                   bool
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}
	if e.UID != f.uid || e.GID != f.gid || e.PPID != 1 || e.PID == 1 || e.SID != e.PID || len(e.Groups) != 0 || !e.Reaped {
		t.Fatalf("guest process evidence: %+v", e)
	}
	if len(e.Env) != 1 || e.Env[0] != "GOMEMLIMIT=241591905" {
		t.Fatal("guest environment", e.Env)
	}
	if e.Nofile.Max != f.nofile.Max || e.Nofile.Cur < f.nofile.Cur {
		t.Fatal("guest NOFILE", e.Nofile, f.nofile)
	}
	t.Logf("guest NOFILE soft=%d hard=%d; environment=%v; subreaper reaped orphan", e.Nofile.Cur, e.Nofile.Max, e.Env)
	for _, key := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		if !strings.Contains(e.Status, key+":\t0000000000000000") {
			t.Fatal("guest capabilities", e.Status)
		}
	}
	if !strings.Contains(e.Status, "NoNewPrivs:\t1") {
		t.Fatal(e.Status)
	}
	for _, path := range []string{"/data/.instances/" + gvisorFixtureHost + "-before-start/" + gvisorFixtureHost + ".db", "/run/carlos/.instances/" + gvisorFixtureHost + "-before-start/app.sock"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("guest used old bind source %s: %v", path, err)
		}
	}
	t.Log("production rw data/run binds resolved the exchanged source directories at start")
	f.stopRun(unit)
}

func TestRootGVisorGracefulStop(t *testing.T) {
	f := newGVisorLifecycle(t)
	f.probe()
	unit := f.startRun()
	f.guest("integrity", 0)
	before, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "-p", "InvocationID")
	if err != nil {
		t.Fatal(err)
	}
	invocation := gvisorProperties(before)["InvocationID"]
	// Interpose a real reload after systemd finishes stop, before root cleanup.
	ctl := f.server.Systemctl
	f.server.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		out, err := ctl(ctx, args...)
		if len(args) > 0 && (args[0] == "start" || args[0] == "set-property") {
			t.Logf("production control systemctl %q: %v %s", args, err, out)
		}
		if err == nil && len(args) == 2 && args[0] == "stop" && args[1] == unit {
			_, err = ctl(ctx, "daemon-reload")
		}
		return out, err
	}
	f.stopRun(unit)
	b, err := os.ReadFile("/data/instances/" + gvisorFixtureHost + "/graceful")
	if err != nil || string(b) != "SIGTERM" {
		t.Fatal("missing guest TERM receipt", string(b), err)
	}
	record := "/run/carlos/instances/" + gvisorFixtureHost + "/" + instancectl.ExitRecordName(instancectl.RoleRun, invocation)
	b, err = os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var r instancectl.ExitRecord
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r.Invocation != invocation || r.Result != "success" {
		t.Fatalf("advisory record: %+v", r)
	}
	st, err := os.Stat(record)
	if err != nil {
		t.Fatal(err)
	}
	owner := st.Sys().(*syscall.Stat_t)
	if owner.Uid != uint32(f.uid) || owner.Gid != uint32(f.gid) || st.Mode().Perm() != 0600 {
		t.Fatal("advisory ownership", owner, st.Mode())
	}
	t.Logf("graceful exit record after stop + daemon-reload: %s", b)
	// A separate invocation deliberately ignores TERM and must hit the unit's
	// bounded kill path, without changing TimeoutStopSec or the stop recipe.
	unit = f.startRun()
	f.guest("hang", 0)
	start := time.Now()
	f.stopRun(unit)
	elapsed := time.Since(start)
	if elapsed < 18*time.Second || elapsed > 28*time.Second {
		t.Fatalf("hung guest stop duration %s", elapsed)
	}
	t.Logf("hung guest stopped with empty cgroup in %s", elapsed)
}

func TestRootGVisorKillRestart(t *testing.T) {
	f := newGVisorLifecycle(t)
	f.probe()
	unit := f.startRun()
	const rows = 16
	for n := 1; n <= rows; n++ {
		if string(f.guest("write", n)["ack"]) != strconv.Itoa(n) {
			t.Fatalf("missing durable ack %d", n)
		}
	}
	if out, err := gvisorCommand(5*time.Second, "systemctl", "kill", "--kill-whom=main", "--signal=SIGKILL", unit); err != nil {
		t.Fatal(out, err)
	}
	f.waitRunDead(unit)
	f.stopRun(unit)
	unit = f.startRun()
	got := f.guest("integrity", 0)
	if string(got["integrity"]) != `"ok"` || string(got["count"]) != strconv.Itoa(rows) {
		t.Fatalf("acknowledged rows lost: %s", got)
	}
	f.stopRun(unit)
}

func TestRootGVisorOOM(t *testing.T) {
	f := newGVisorLifecycle(t)
	f.probe()
	unit := f.startRun()
	for _, u := range []string{unit, instancectl.SliceName(gvisorFixtureHost)} {
		out, err := gvisorCommand(5*time.Second, "systemctl", "show", u, "-p", "MemoryMax,MemoryHigh,MemorySwapMax,TasksMax")
		if err != nil {
			t.Fatal(err)
		}
		p := gvisorProperties(out)
		for k, want := range map[string]string{"MemoryMax": "301989888", "MemoryHigh": "271790892", "MemorySwapMax": "301989888", "TasksMax": "320"} {
			if p[k] != want {
				t.Fatalf("%s %s=%s want %s", u, k, p[k], want)
			}
		}
	}
	parent := filepath.Join("/sys/fs/cgroup/carlos.slice/carlos-instances.slice", instancectl.SliceName(gvisorFixtureHost))
	events := func() uint64 {
		raw, err := os.ReadFile(filepath.Join(parent, "memory.events"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "oom_kill" {
				n, err := strconv.ParseUint(fields[1], 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		t.Fatal("missing oom_kill counter")
		return 0
	}
	before := events()
	f.guest("oom", 0)
	observed := false
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if events() > before {
			observed = true
			break
		}
	}
	if !observed {
		for _, name := range []string{"memory.current", "memory.max", "memory.high", "memory.events"} {
			b, e := os.ReadFile(filepath.Join(parent, name))
			t.Logf("OOM diagnostic %s: %s %v", name, b, e)
		}
		f.diagnostics(unit)
		t.Fatal("guest did not trigger a kernel OOM kill within the fixture deadline")
	}
	t.Logf("parent kernel oom_kill increased: %d -> %d", before, events())
	f.waitRunDead(unit)
	f.stopRun(unit)
	t.Log("OOMPolicy killed the runtime; parent/child physical caps matched; empty cgroup proven")
}
