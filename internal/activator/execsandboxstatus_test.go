package activator

import (
	"context"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

func TestGVisorSizeInForceIdentity(t *testing.T) {
	const host = "demo.example.com"
	unit := instancectl.GVisorUnitName(host)
	p := &unitProc{unit: unit, sandbox: execsandbox.EffectiveSystemd}
	a := &Service{entries: map[string]*actEntry{host: {state: actAwake, route: registry.Route{Host: host, Size: "small"}, gen: Gen{N: 7}, proc: p}}}
	st, ok := a.SizeState(host)
	if !ok || st.Unit != unit || st.Sandbox != execsandbox.FamilyGVisor || st.Want.Name != "small" {
		t.Fatalf("SizeState = %+v, %v", st, ok)
	}
	a.entries[host].proc = nil
	if st, _ := a.SizeState(host); st.Unit != "" || st.Sandbox != "" {
		t.Fatalf("invented identity = %+v", st)
	}
}

func TestGVisorExitAttribution(t *testing.T) {
	const host = "demo.example.com"
	p := &unitProc{unit: instancectl.GVisorUnitName(host), invocation: "ours", sandbox: execsandbox.EffectiveSystemd}
	b := &ExecBackend{UnitMainExit: func(_ context.Context, unit string) (MainExit, error) {
		if unit != p.unit {
			t.Fatalf("queried %q, want retained %q", unit, p.unit)
		}
		return MainExit{Invocation: "ours", Code: "1", Status: "42"}, nil
	}}
	rec := b.unitMainExitOf(p, instancectl.ExitRecord{Invocation: "ours"})
	if rec.Code != "exited" || rec.Status != "42" {
		t.Fatalf("advisory exit = %+v", rec)
	}
	for _, ok := range []bool{true, false} {
		line := p.exitLine(rec, ok)
		if line != exitLine(rec, ok)+" (exit status via gVisor)" || strings.Contains(line, "app exited") || strings.Contains(line, "runtime exited") {
			t.Fatalf("exit attribution: %q", line)
		}
	}
	p.unit = instancectl.UnitName(instancectl.RoleRun, host)
	if strings.Contains(p.exitLine(rec, true), "gVisor") {
		t.Fatal("native exit attributed to gVisor")
	}
}
