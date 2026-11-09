//go:build linux && rootrunner

package host

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/version"
)

func init() {
	if len(os.Args) != 3 || os.Args[1] != "gvisor-mode-control" {
		return
	}
	mode := execsandbox.Effective(os.Args[2])
	if mode != execsandbox.EffectiveGVisor && mode != execsandbox.EffectiveSystemd {
		os.Exit(75)
	}
	pin, err := execsandbox.RunscFor("linux-" + runtime.GOARCH)
	if err != nil {
		os.Exit(75)
	}
	recovery, err := unitsFS.ReadFile("units/carlos-system-recover.service")
	if err != nil {
		os.Exit(75)
	}
	var verifier execsandbox.RunscVerifier
	s := &instancectl.Server{Build: version.Build, SandboxConfigured: execsandbox.Configured(mode), SandboxEffective: mode, DemoBox: mode == execsandbox.EffectiveGVisor, Systemctl: gvisorSystemctl, CgroupRoot: "/sys/fs/cgroup", ExeRoot: "/run/carlos-control/exe", OptDir: "/opt/carlos", DataRoot: "/data/instances", DropInDir: "/run/systemd/system", PeerOK: func(net.Conn) error { return nil },
		SandboxBaseline: func() error { return checkExecSandboxBaseline("/opt/carlos", "/run/systemd/system", recovery) },
		SandboxRunsc:    func(context.Context) error { return verifier.Verify(execsandbox.RunscPath(pin), pin) },
		HostDemo:        func(host string) (*registry.Route, error) { return &registry.Route{Host: host, DemoID: "fixture"}, nil }}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	if mode == execsandbox.EffectiveGVisor {
		s.RunProbe(ctx)
	}
	ln, err := net.Listen("unix", "/run/carlos-control/task9-mode.sock")
	if err == nil {
		err = s.Serve(ctx, ln)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(75)
	}
	os.Exit(0)
}

func TestRootGVisorModeDrain(t *testing.T) {
	f := newGVisorLifecycle(t)
	f.probe()
	if err := os.Mkdir("/etc/carlos", 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove("/etc/carlos"); err != nil {
			t.Error(err)
		}
	})
	raw, err := unitsFS.ReadFile("units/carlos-instance@.service")
	if err != nil {
		t.Fatal(err)
	}
	f.install("carlos-instance@.service", raw)
	if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
		t.Fatal(out, err)
	}
	controller := func(mode execsandbox.Effective) (*instancectl.Client, func()) {
		t.Helper()
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		os.Remove("/run/carlos-control/task9-mode.sock")
		ctx, cancel := context.WithCancel(t.Context())
		cmd := exec.CommandContext(ctx, self, "gvisor-mode-control", string(mode))
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		var once sync.Once
		stop := func() {
			once.Do(func() {
				cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					cancel()
					<-done
				}
				cancel()
			})
		}
		t.Cleanup(stop)
		ready := false
		for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
			c, err := net.DialTimeout("unix", "/run/carlos-control/task9-mode.sock", time.Second)
			if err == nil {
				c.Close()
				ready = true
				break
			}
		}
		if !ready {
			stop()
			t.Fatal("mode controller socket missing")
		}
		return instancectl.NewClient("/run/carlos-control/task9-mode.sock", mode), stop
	}
	native, stopNative := controller(execsandbox.EffectiveSystemd)
	response, err := native.Start(t.Context(), gvisorFixtureHost, instancectl.RoleRun, 256<<20)
	if err != nil {
		stopNative()
		t.Fatal(err)
	}
	if response.Sandbox != execsandbox.EffectiveSystemd || response.Unit != instancectl.UnitName(instancectl.RoleRun, gvisorFixtureHost) {
		t.Fatalf("native dispatch %+v", response)
	}
	f.guest("integrity", 0)
	rep, ready := f.server.Ready()
	if ready || !strings.Contains(fmt.Sprint(rep), "EXEC-SANDBOX-DRAIN") {
		t.Fatalf("gVisor accepted active native unit: %+v", rep)
	}
	// The fenced cleanup door remains usable while readiness refuses the mode.
	if err := f.client.Stop(t.Context(), gvisorFixtureHost, instancectl.RoleRun); err != nil {
		stopNative()
		t.Fatal(err)
	}
	stopNative()
	gv, stopGV := controller(execsandbox.EffectiveGVisor)
	if err := gv.ReadyDemo(t.Context()); err != nil {
		stopGV()
		t.Fatal(err)
	}
	response, err = gv.Start(t.Context(), gvisorFixtureHost, instancectl.RoleRun, 256<<20)
	if err != nil {
		stopGV()
		t.Fatal(err)
	}
	if response.Sandbox != execsandbox.EffectiveGVisor || response.Unit != instancectl.GVisorUnitName(gvisorFixtureHost) {
		t.Fatalf("gVisor dispatch %+v", response)
	}
	f.guest("integrity", 0)
	stopGV()
	native, stopNative = controller(execsandbox.EffectiveSystemd)
	state, err := native.SandboxStatus(t.Context())
	if !strings.Contains(fmt.Sprint(state), "EXEC-SANDBOX-DRAIN") {
		stopNative()
		t.Fatalf("native accepted active gVisor unit: %+v %v", state, err)
	}
	if err := native.Stop(t.Context(), gvisorFixtureHost, instancectl.RoleRun); err != nil {
		stopNative()
		t.Fatal(err)
	}
	stopNative()
	native, stopNative = controller(execsandbox.EffectiveSystemd)
	state, _ = native.SandboxStatus(t.Context())
	if state.Effective != execsandbox.EffectiveSystemd || strings.Contains(state.Blocked, "EXEC-SANDBOX-DRAIN") {
		t.Fatalf("native report after drain/restart: %+v", state)
	}
	response, err = native.Start(t.Context(), gvisorFixtureHost, instancectl.RoleRun, 256<<20)
	if err != nil || response.Sandbox != state.Effective || response.Unit != instancectl.UnitName(instancectl.RoleRun, gvisorFixtureHost) {
		t.Fatalf("native next start after restart: %+v %v", response, err)
	}
	f.guest("integrity", 0)
	if err := native.Stop(t.Context(), gvisorFixtureHost, instancectl.RoleRun); err != nil {
		t.Fatal(err)
	}
	stopNative()
	// An orphan cgroup is independent evidence even when systemd knows no unit.
	for _, mode := range []execsandbox.Effective{execsandbox.EffectiveGVisor, execsandbox.EffectiveSystemd} {
		unit := instancectl.UnitName(instancectl.RoleRun, "orphan.example.com")
		if mode == execsandbox.EffectiveSystemd {
			unit = instancectl.GVisorUnitName("orphan.example.com")
		}
		parent := "/sys/fs/cgroup/carlos.slice/carlos-instances.slice"
		if out, err := gvisorCommand(5*time.Second, "systemctl", "start", "carlos-instances.slice"); err != nil {
			t.Fatal(out, err)
		}
		group := filepath.Join(parent, unit)
		if err := os.Mkdir(group, 0755); err != nil {
			t.Fatal(err)
		}
		child := exec.Command("/usr/bin/sleep", "30")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(group, "cgroup.procs"), []byte(fmt.Sprint(child.Process.Pid)), 0644); err != nil {
			child.Process.Kill()
			child.Wait()
			os.Remove(group)
			t.Fatal(err)
		}
		var blocked bool
		if mode == execsandbox.EffectiveGVisor {
			r, ok := f.server.Ready()
			blocked = !ok && strings.Contains(fmt.Sprint(r), "EXEC-SANDBOX-DRAIN")
		} else {
			c, stop := controller(mode)
			r, _ := c.SandboxStatus(t.Context())
			blocked = strings.Contains(fmt.Sprint(r), "EXEC-SANDBOX-DRAIN")
			stop()
		}
		child.Process.Kill()
		child.Wait()
		if err := os.Remove(group); err != nil {
			t.Fatal(err)
		}
		if !blocked {
			t.Fatalf("%s admitted populated opposite-family cgroup", mode)
		}
	}
	t.Log("both mode transitions refused active opposite units and orphan cgroups; restarted controllers selected their reported unit family")
}
