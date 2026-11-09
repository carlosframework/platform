package execsandbox

import (
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/hostwrite"
)

// ResolveFromEnv is the common mode decision for launch, install and recovery.
func ResolveFromEnv(getenv func(string) string) (Configured, Effective, error) {
	return resolveFromEnv(getenv, AutoDemoGVisor)
}

// The explicit rollout argument lets tests exercise the future auto decision.
func resolveFromEnv(getenv func(string) string, autoDemoGVisor bool) (Configured, Effective, error) {
	configured, err := Parse(getenv)
	if err != nil {
		return configured, EffectiveGVisor, err
	}
	cfg, demoErr := demo.BoxConfig(getenv)
	// Invalid demo configuration is not a request to raise the executable floor.
	return configured, resolve(configured, demoErr == nil && cfg.BoxMode(), autoDemoGVisor), nil
}

// Configure adds launch admission to the shared mode decision.
func Configure(getenv func(string) string) (Configured, Effective, error) {
	configured, effective, err := ResolveFromEnv(getenv)
	if err != nil {
		return configured, effective, err
	}
	if _, err := demo.BoxConfig(getenv); err != nil {
		return configured, effective, err
	}
	if effective == EffectiveGVisor && hostwrite.Enabled(getenv) {
		return configured, effective, ErrClaims
	}
	if effective == EffectiveGVisor && getenv("CARLOS_DEMO_BOX") != "1" {
		return configured, effective, ErrUnsupported
	}
	return configured, effective, nil
}
