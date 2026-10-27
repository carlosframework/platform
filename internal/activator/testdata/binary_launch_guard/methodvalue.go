// A cgroup start taken as a method value, to be called later.
package activator

import "github.com/carlosframework/platform/internal/registry"

func (b *ExecBackend) zzMethodValue(rt registry.Route) {
	start := b.Cgroups.StartGated
	_ = start
	_ = rt
}
