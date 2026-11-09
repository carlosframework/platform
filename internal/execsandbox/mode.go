// Package execsandbox defines the portable execution sandbox contract.
package execsandbox

import "errors"

type Configured string
type Effective string
type Family string

const (
	Auto             Configured = "auto"
	Systemd          Configured = "systemd"
	GVisor           Configured = "gvisor"
	EffectiveSystemd Effective  = "systemd"
	EffectiveGVisor  Effective  = "gvisor"
	FamilySystemd    Family     = "systemd"
	FamilyGVisor     Family     = "gvisor"
	// AutoDemoGVisor stays off until the flagship go-live window.
	AutoDemoGVisor = false
)

var (
	ErrMismatch    = errors.New("EXEC-SANDBOX-MISMATCH")
	ErrOverlap     = errors.New("EXEC-SANDBOX-OVERLAP")
	ErrConfig      = errors.New("EXEC-SANDBOX-CONFIG")
	ErrRunsc       = errors.New("EXEC-SANDBOX-RUNSC")
	ErrUnsupported = errors.New("EXEC-SANDBOX-UNSUPPORTED")
	ErrClaims      = errors.New("EXEC-SANDBOX-CLAIMS")
	ErrRole        = errors.New("EXEC-SANDBOX-ROLE")
	ErrRootfs      = errors.New("EXEC-SANDBOX-ROOTFS")
)

func Parse(getenv func(string) string) (Configured, error) {
	switch Configured(getenv("CARLOS_EXEC_SANDBOX")) {
	case "", Auto:
		return Auto, nil
	case Systemd:
		return Systemd, nil
	case GVisor:
		return GVisor, nil
	default:
		return "", ErrConfig
	}
}

func Resolve(configured Configured, demoBox bool) Effective {
	return resolve(configured, demoBox, AutoDemoGVisor)
}

func resolve(configured Configured, demoBox, autoDemoGVisor bool) Effective {
	if configured == GVisor || configured == Auto && demoBox && autoDemoGVisor {
		return EffectiveGVisor
	}
	return EffectiveSystemd
}

type Launch struct {
	Nested, Demo, ThroughRoot bool
	Role, Runtime             string
	Generation                uint64
}

func AgentLaunchAllowed(effective Effective, launch Launch) error {
	if effective == EffectiveSystemd {
		return nil
	}
	if effective != EffectiveGVisor {
		return ErrConfig
	}
	if launch.Runtime != "" {
		return ErrRootfs
	}
	if launch.Role != "run" || launch.Generation != 0 {
		return ErrRole
	}
	if !launch.Nested || !launch.Demo || !launch.ThroughRoot {
		return ErrUnsupported
	}
	return nil
}

// State is the root controller's current execution-sandbox verdict.
type State struct {
	Configured   Configured `json:"configured"`
	Effective    Effective  `json:"effective"`
	RunscVersion string     `json:"runsc_version,omitempty"`
	RunscSHA256  string     `json:"runsc_sha256,omitempty"`
	Ready        bool       `json:"ready"`
	Blocked      string     `json:"blocked,omitempty"`
}
