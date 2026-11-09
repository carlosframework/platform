package instanceexec

import (
	"errors"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

func guestSandbox(mode string, rootfs bool, claim string, role instancectl.Role, inst string) (execsandbox.Effective, error) {
	if mode == "" {
		return execsandbox.EffectiveSystemd, nil
	}
	if mode != "gvisor" {
		return "", execsandbox.ErrConfig
	}
	if rootfs {
		return "", execsandbox.ErrRootfs
	}
	if claim != "" {
		return "", execsandbox.ErrClaims
	}
	// Reuse the existing instance-name validation without admitting a generation.
	if role != instancectl.RoleRun || strings.Contains(inst, ":") {
		return "", execsandbox.ErrRole
	}
	if _, _, ok := instancectl.ParseGenInstance(inst + ":1"); !ok {
		return "", execsandbox.ErrRole
	}
	return execsandbox.EffectiveGVisor, nil
}

func gvisorLauncher(init func(string, []string, []string) error, getenv func(string) string) func(string, []string, []string) error {
	// Capture before execLaunch opens tenant-written JSON. No launch value can
	// supply or replace this root-selected trampoline setting.
	limit := getenv("GOMEMLIMIT")
	return func(argv0 string, argv, env []string) error {
		if limit != "241591905" {
			return errors.New("instance-exec: invalid root-supplied GOMEMLIMIT")
		}
		out := make([]string, 0, len(env)+1)
		for _, kv := range env {
			if !strings.HasPrefix(kv, "GOMEMLIMIT=") {
				out = append(out, kv)
			}
		}
		out = append(out, "GOMEMLIMIT="+limit)
		return init(argv0, argv, out)
	}
}
