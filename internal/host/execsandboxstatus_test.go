package host

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/cgroup"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/registry"
)

func TestExecSandboxStatus(t *testing.T) {
	resetLayoutGlobals(t)
	old := armedExecSandboxStatus.Load()
	oldSizes := armedSizeSource.Load()
	t.Cleanup(func() { armedExecSandboxStatus.Store(old); armedSizeSource.Store(oldSizes) })
	armedExecSandboxStatus.Store(nil)
	if got := layoutStatusReport(nil).ExecSandbox; got != nil {
		t.Fatalf("missing root report = %+v", got)
	}
	dd, sd := t.TempDir(), t.TempDir()
	armedLayoutPass.Store(&layout.Pass{DataDir: dd, SocketDir: sd})
	const host = "demo.example.com"
	unit := instancectl.GVisorUnitName(host)
	armedSizeSource.Store(&sizeSource{svc: &fakeSizeStater{states: map[string]activator.SizeState{
		host: {Unit: unit, Sandbox: execsandbox.FamilyGVisor, Want: mustSizeNamed(t, "small")},
	}}, cgroupRoot: t.TempDir()})
	state := execsandbox.State{Configured: execsandbox.Systemd, Effective: execsandbox.EffectiveSystemd, RunscVersion: "release-20261102.0", RunscSHA256: "root-pin", Ready: true}
	var readErr error
	armExecSandboxStatus(func(context.Context) (execsandbox.State, error) { return state, readErr })
	routes := []registry.Route{nestedRoute(dd, sd, host), nestedRoute(dd, sd, "sleep.example.com")}
	got := layoutStatusReport(routes)
	if got.ExecSandbox == nil || got.ExecSandbox.Configured != "systemd" || !got.ExecSandbox.Ready || got.ExecSandbox.Runsc.SHA256 != "root-pin" {
		t.Fatalf("root projection = %+v", got.ExecSandbox)
	}
	if got.Rows[host].Sandbox != "gvisor" || got.Rows["sleep.example.com"].Sandbox != "" {
		t.Fatalf("observed families = %+v", got.Rows)
	}
	state.Ready, state.Blocked = false, "EXEC-SANDBOX-RUNSC"
	readErr = errors.New("not ready")
	got = layoutStatusReport(routes)
	if got.ExecSandbox == nil || got.ExecSandbox.Ready || got.ExecSandbox.Blocked != state.Blocked {
		t.Fatalf("blocked report = %+v", got.ExecSandbox)
	}
	readErr = &instancectl.StaleBuildError{Running: "old", Want: "current"}
	if got := layoutStatusReport(routes).ExecSandbox; got != nil {
		t.Fatalf("stale root report = %+v", got)
	}
	state = execsandbox.State{}
	readErr = errors.New("root unavailable")
	if got := layoutStatusReport(routes).ExecSandbox; got != nil {
		t.Fatalf("unavailable report = %+v", got)
	}
}

func TestGVisorSizeInForce(t *testing.T) {
	const host = "demo.example.com"
	for _, tc := range []struct {
		name, memory string
		family       execsandbox.Family
		want         string
	}{
		{"gvisor", "301989888", execsandbox.FamilyGVisor, "small"},
		{"native", "268435456", execsandbox.FamilySystemd, "small"},
		{"gvisor native bytes", "268435456", execsandbox.FamilyGVisor, ""},
		{"native physical bytes", "301989888", execsandbox.FamilySystemd, ""},
		{"other", "300000000", execsandbox.FamilyGVisor, ""},
		{"unlimited", "max", execsandbox.FamilyGVisor, ""},
		{"unreadable", "", execsandbox.FamilyGVisor, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			slice := filepath.Join(root, instancectl.SliceControlGroup(host))
			unit := instancectl.GenUnitName(host, 2)
			if tc.family == execsandbox.FamilyGVisor {
				unit = instancectl.GVisorUnitName(host)
			}
			// Neither the parent nor a route-derived generation may supply this reading.
			writeMemoryMax(t, slice, "2147483648")
			writeMemoryMax(t, filepath.Join(slice, instancectl.GenUnitName(host, 7)), "1073741824")
			if tc.memory != "" {
				writeMemoryMax(t, filepath.Join(slice, unit), tc.memory)
			}
			got, ok := readSizeInForce(root, host, unit, tc.family)
			if got.Name != tc.want || ok != (tc.want != "") {
				t.Fatalf("got %+v, %v; want %q", got, ok, tc.want)
			}
			if ok && !reflect.DeepEqual(got, mustSizeNamed(t, tc.want)) {
				t.Fatalf("physical size leaked into logical size: %+v", got)
			}
			if _, ok := readSizeInForce(root, host, "", tc.family); ok {
				t.Fatal("missing retained identity inferred from slice")
			}
		})
	}
}

func TestGVisorSizeInForceAllLogicalTiers(t *testing.T) {
	const host = "demo.example.com"
	root := t.TempDir()
	unit := instancectl.GVisorUnitName(host)
	for _, size := range cgroup.Sizes {
		writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(host), unit), strconv.FormatInt(execsandbox.Physical(size.Limit).MemoryMax, 10))
		got, ok := readSizeInForce(root, host, unit, execsandbox.FamilyGVisor)
		if !ok || !reflect.DeepEqual(got, size) {
			t.Fatalf("%s: got %+v, %v", size.Name, got, ok)
		}
	}
	if _, ok := readSizeInForce(root, host, unit, execsandbox.FamilySystemd); ok {
		t.Fatal("accepted mismatched unit family")
	}
}

func TestExecSandboxStatusNamesHostEnvironmentProblem(t *testing.T) {
	old := armedExecSandboxStatus.Load()
	t.Cleanup(func() { armedExecSandboxStatus.Store(old) })
	for _, kind := range []string{"unreadable", "invalid value"} {
		t.Run(kind, func(t *testing.T) {
			problem := sandboxEnvironmentProblem(func() (func(string) string, error) {
				if kind == "unreadable" {
					return nil, execsandbox.ErrConfig
				}
				return func(k string) string {
					if k == "CARLOS_EXEC_SANDBOX" {
						return "broken"
					}
					return ""
				}, nil
			})
			root := &instancectl.Server{SandboxConfigured: execsandbox.Systemd, SandboxEffective: execsandbox.EffectiveSystemd, SandboxEnvironment: func() error { return problem }}
			armExecSandboxStatus(func(context.Context) (execsandbox.State, error) {
				rep, _ := root.Ready()
				return *rep.ExecSandbox, problem
			})
			got := execSandboxStatusReport()
			if got == nil || got.Ready || !strings.Contains(got.Blocked, "/etc/carlos/host.env") {
				t.Fatalf("status=%+v", got)
			}
		})
	}
}
