package activator

import (
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/registry"
)

func sandboxGeneration(n uint64, enabled bool) uint64 {
	if enabled {
		return n
	}
	return 0
}

func (b *ExecBackend) sandboxLaunch(rt registry.Route, role string, gen uint64, throughRoot bool) error {
	if b.SandboxConfigErr != nil {
		return b.SandboxConfigErr
	}
	mode := b.SandboxEffective
	if mode == "" {
		mode = execsandbox.EffectiveSystemd
	}
	// The process mode is supplied by Configure at agent startup. Never read
	// the environment here, including at lower-level spawn entry points.
	nested := false
	if mode == execsandbox.EffectiveGVisor {
		nested = b.pathsFor(rt).layout == LayoutNested
	}
	if rt.IsSidecar() {
		role = "sidecar"
	}
	return execsandbox.AgentLaunchAllowed(mode, execsandbox.Launch{
		Nested: nested, Demo: rt.IsDemo(), ThroughRoot: throughRoot && nested && rt.Backing != registry.BackingUnit,
		Role: role, Runtime: rt.Runtime, Generation: gen,
	})
}

func (b *UnitBackend) sandboxLaunch(rt registry.Route) error {
	if b.SandboxConfigErr != nil {
		return b.SandboxConfigErr
	}
	mode := b.SandboxEffective
	if mode == "" {
		mode = execsandbox.EffectiveSystemd
	}
	return execsandbox.AgentLaunchAllowed(mode, execsandbox.Launch{Role: "run", Runtime: rt.Runtime, Demo: rt.IsDemo()})
}
