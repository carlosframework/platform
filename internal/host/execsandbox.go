package host

import (
	"context"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/registry"
)

func execSandboxConfig(getenv func(string) string) (execsandbox.Configured, execsandbox.Effective, error) {
	return execsandbox.Configure(getenv)
}

// Classification is the same one the backend uses to choose root or direct exec.
func sandboxRouteGate(effective execsandbox.Effective, configErr error, facts *activator.LayoutInputs, next func(context.Context, registry.Route) error) func(context.Context, registry.Route) error {
	return func(ctx context.Context, rt registry.Route) error {
		if configErr != nil {
			return configErr
		}
		if effective == execsandbox.EffectiveGVisor {
			nested := false
			if facts != nil {
				layout, _ := activator.Classify(rt, *facts)
				nested = layout == activator.LayoutNested
			}
			role := "run"
			if rt.IsSidecar() {
				role = "sidecar"
			}
			if err := execsandbox.AgentLaunchAllowed(effective, execsandbox.Launch{Nested: nested, ThroughRoot: nested, Demo: rt.IsDemo(), Runtime: rt.Runtime, Role: role}); err != nil {
				return err
			}
		}
		if next != nil {
			return next(ctx, rt)
		}
		return nil
	}
}

func sandboxExecGate(effective execsandbox.Effective, configErr error, lookup func(string) (*registry.Route, error), gate func(context.Context, registry.Route) error, next func(context.Context, string, string) error) func(context.Context, string, string) error {
	return func(ctx context.Context, host, build string) error {
		if configErr != nil {
			return configErr
		}
		if effective == execsandbox.EffectiveGVisor {
			rt, err := lookup(host)
			if err != nil {
				return err
			}
			if rt == nil || gate == nil {
				return execsandbox.ErrUnsupported
			}
			if err := gate(ctx, *rt); err != nil {
				return err
			}
		}
		if next != nil {
			return next(ctx, host, build)
		}
		return nil
	}
}
