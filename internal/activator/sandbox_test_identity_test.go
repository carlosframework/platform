package activator

import "github.com/carlosframework/platform/internal/instancectl"

func rootfsTestUnit(host string, gen uint64) string {
	if gen == 0 {
		return instancectl.RootfsUnitName(instancectl.RoleRun, host)
	}
	return instancectl.RootfsGenUnitName(host, gen)
}
