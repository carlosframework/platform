package host

import (
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// #1981: a route row that names an instance template (written before the
// doors refused it) is refused at every named-unit verb, before systemctl
// is asked: such a unit starts only when instance control marked it, so
// the restart would report success and start nothing.
func TestNamedUnitVerbsRefuseInstanceTemplates(t *testing.T) {
	for _, unit := range []string{"carlos-instance@shop.example.com.service", "carlos-instance-control.service"} {
		for name, verb := range map[string]func(string) error{
			"try-restart": systemctlTryRestartUnit,
			"start":       systemctlStartUnit,
			"restart":     systemdUnits{}.Restart,
			"unit try":    systemdUnits{}.TryRestart,
			"config sync": productionUnitOps(t.TempDir()).Restart,
		} {
			if err := verb(unit); !errors.Is(err, registry.ErrReservedUnit) {
				t.Fatalf("%s %s: %v, want ErrReservedUnit", name, unit, err)
			}
		}
	}
}
