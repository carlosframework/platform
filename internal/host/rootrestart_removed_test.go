package host

import (
	"os"

	"github.com/carlosframework/platform/internal/registry"
)

func rootRestartRoute(reg *registry.Registry, optDir string, settled func(registry.Route) error) func(string) error {
	return rootRestartRouteWith(reg, systemdUnits{}, optDir, os.Getenv, settled, productionRootRestartChecks(systemdUnits{}, optDir))
}
