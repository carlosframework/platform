package execsandbox

import (
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/hostwrite"
)

// ResolveFromEnv is the common mode decision for launch, install and
// recovery. It does not refuse an unset mode on a demo box: the floor and
// the installer read unset and auto as systemd, and only admission
// (Configure) refuses them.
func ResolveFromEnv(getenv func(string) string) (Configured, Effective, error) {
	configured, err := Parse(getenv)
	if err != nil {
		return configured, EffectiveGVisor, err
	}
	return configured, Resolve(configured), nil
}

// Configure adds launch admission to the shared mode decision.
func Configure(getenv func(string) string) (Configured, Effective, error) {
	configured, effective, err := ResolveFromEnv(getenv)
	if err != nil {
		return configured, effective, err
	}
	cfg, err := demo.BoxConfig(getenv)
	if err != nil {
		return configured, effective, err
	}
	if effective == EffectiveGVisor && hostwrite.Enabled(getenv) {
		return configured, effective, ErrClaims
	}
	if effective == EffectiveGVisor && getenv("CARLOS_DEMO_BOX") != "1" {
		return configured, effective, ErrUnsupported
	}
	// A demo box states its sandbox: gvisor, or systemd as a visible
	// opt-out. Unset or auto admits no demo and no build (slice 2.1).
	if cfg.BoxMode() && configured == Auto {
		return configured, effective, ErrUnset
	}
	return configured, effective, nil
}
