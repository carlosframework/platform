package instancectl

import (
	"context"
	"errors"
	"net/http"
	"runtime"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	roleGen   Role = "gen"
	roleBuild Role = "build"
)

func (s *Server) unitFamily(effective execsandbox.Effective, role Role, route *registry.Route) (execsandbox.Family, error) {
	if s.SandboxConfigErr != nil {
		return "", s.SandboxConfigErr
	}
	if effective != execsandbox.EffectiveSystemd && effective != execsandbox.EffectiveGVisor {
		return "", execsandbox.ErrConfig
	}
	if effective != s.effectiveSandbox() {
		return "", execsandbox.ErrMismatch
	}
	if effective == execsandbox.EffectiveSystemd {
		return execsandbox.FamilySystemd, nil
	}
	if !s.DemoBox {
		return "", execsandbox.ErrUnsupported
	}
	if s.HostClaims {
		return "", execsandbox.ErrClaims
	}
	if route != nil && route.Runtime != "" {
		return "", execsandbox.ErrRootfs
	}
	if role != RoleRun && role != roleProbe && role != roleBuild {
		return "", execsandbox.ErrRole
	}
	if route == nil && role != roleProbe && role != roleBuild || route != nil && !route.IsDemo() {
		return "", execsandbox.ErrUnsupported
	}
	return execsandbox.FamilyGVisor, nil
}

func (s *Server) requestFamily(req request, role Role) (execsandbox.Family, error) {
	if err := s.sandboxHostError(req.host); err != nil {
		return "", err
	}
	var route *registry.Route
	if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
		if req.rootfs() {
			return "", execsandbox.ErrRootfs
		}
		if s.HostDemo == nil {
			return "", execsandbox.ErrUnsupported
		}
		var err error
		route, err = s.HostDemo(req.host)
		if err != nil {
			return "", err
		}
		if route != nil && registry.IsHold(route.Status) {
			return "", execsandbox.ErrUnsupported
		}
	}
	return s.unitFamily(s.effectiveSandbox(), role, route)
}

// SandboxSettings is captured by the host entry point before claim assembly.
type SandboxSettings struct {
	Environment func() error
	Baseline    func() error
	Runsc       func(context.Context) error
	Configured  execsandbox.Configured
	Effective   execsandbox.Effective
	Err         error
}

func SandboxSettingsFromEnvironment(getenv func(string) string) SandboxSettings {
	configured, effective, err := execsandbox.Configure(getenv)
	return SandboxSettings{Configured: configured, Effective: effective, Err: err}
}

// A sandbox refusal never changes whether the controller uses the claim protocol.
func ControlConfig(getenv func(string) string, settings SandboxSettings) (demo.Config, bool, error) {
	cfg, err := demo.BoxConfig(getenv)
	claims := hostwrite.Enabled(getenv)
	if err != nil {
		return cfg, claims, err
	}
	if cfg.BoxMode() && claims && !errors.Is(settings.Err, execsandbox.ErrClaims) {
		return cfg, claims, demo.ErrConfig
	}
	return cfg, claims, nil
}

func (s *Server) bindSandboxEgress() {
	if s.Egress != nil {
		previous := s.Egress.RestartAllowed
		s.Egress.RestartAllowed = func(ctx context.Context) error {
			if s.effectiveSandbox() == execsandbox.EffectiveGVisor {
				return execsandbox.ErrUnsupported
			}
			if err := s.sandboxAdmission(ctx); err != nil {
				return err
			}
			if previous != nil {
				return previous(ctx)
			}
			return nil
		}
	}
}

func (s *Server) sandboxAdmission(ctx context.Context) error {
	if s.SandboxConfigErr != nil {
		return s.SandboxConfigErr
	}
	if s.SandboxEffective == "" || s.SandboxEffective == execsandbox.EffectiveSystemd {
		return nil
	}
	if s.SandboxEffective != execsandbox.EffectiveGVisor {
		return execsandbox.ErrConfig
	}
	if !s.DemoBox {
		return execsandbox.ErrUnsupported
	}
	if s.SandboxReady != nil {
		if err := s.gvisorPrerequisites(ctx); err != nil {
			return err
		}
		return s.SandboxReady(ctx)
	}
	return s.gvisorReady(ctx)
}

func sandboxReport(err error) ProbeReport {
	return ProbeReport{Lines: []VerdictLine{{Check: "exec-sandbox", Verdict: "fail", Detail: err.Error()}}}
}

func (s *Server) sandboxHostError(host string) error {
	if !provision.ValidHostShape(host) {
		return nil
	}
	if err, blocked := s.gvisorSweepBlocked.Load(provision.InstanceID(host)); blocked {
		return err.(error)
	}
	return nil
}

func (s *Server) sandboxHTTP(w http.ResponseWriter, r *http.Request) bool {
	if err := s.sandboxHostError(r.URL.Query().Get("host")); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return false
	}
	if err := s.sandboxAdmission(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (s *Server) sandboxHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			switch r.URL.Path {
			case "/start", "/seed", "/cmd", "/tty", "/claim/launch", "/demo-build":
				if !s.sandboxHTTP(w, r) {
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) effectiveSandbox() execsandbox.Effective {
	if s.SandboxEffective == "" {
		return execsandbox.EffectiveSystemd
	}
	return s.SandboxEffective
}
func (s *Server) withSandboxState(rep ProbeReport) ProbeReport {
	state := execsandbox.State{Configured: s.SandboxConfigured, Effective: s.effectiveSandbox(), Ready: rep.Ready}
	if state.Configured == "" {
		state.Configured = execsandbox.Auto
	}
	if errors.Is(s.SandboxConfigErr, execsandbox.ErrUnset) {
		state.Configured = execsandbox.Unset
	}
	if state.Effective == execsandbox.EffectiveGVisor {
		if lock, err := execsandbox.LoadRunscLock(); err == nil {
			state.RunscVersion = lock.Release
			state.RunscSHA256 = lock.Platforms["linux-"+runtime.GOARCH].SHA256
		}
	}
	if !rep.Ready {
		for _, line := range rep.Lines {
			if line.Verdict != "ok" {
				state.Blocked = line.Detail
				break
			}
		}
	}
	rep.Sandbox, rep.ExecSandbox = state.Effective, &state
	return rep
}

func (s *Server) SandboxBuildFamily(ctx context.Context) (execsandbox.Family, error) {
	family, err := s.unitFamily(s.effectiveSandbox(), roleBuild, nil)
	if err != nil {
		return "", err
	}
	if err = s.sandboxAdmission(ctx); err != nil {
		return "", err
	}
	return family, nil
}
