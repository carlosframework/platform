package edge

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// pathReloadPrefixes and pathReloadTargets are the cost budget's workload
// (spec §6), the same shape as the domains package's
// BenchmarkReconcilePathSection: hosts × 10,000 prefixes, each host's
// prefixes spread round-robin over ten target routes.
const (
	pathReloadPrefixes = 10_000
	pathReloadTargets  = 10
)

// pathReloadLocal is the placement the benchmark runs with: false, so the
// fronts and targets are hosts this box does not serve and every row lands
// in the remote map (spec §5.2), the shape of every box but the home one.
const pathReloadLocal = false

// pathReloadRegistry opens a registry holding hosts × pathReloadPrefixes
// route_paths rows, and, with local, the fronts' and targets' route rows.
func pathReloadRegistry(tb testing.TB, hosts int, local bool) *registry.Registry {
	tb.Helper()
	reg, err := registry.Open(filepath.Join(tb.TempDir(), "registry.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { reg.Close() })
	for i := 0; i < hosts; i++ {
		front := fmt.Sprintf("front-%d.example.com", i)
		target := func(j int) string { return fmt.Sprintf("target-%d-%d.example.com", i, j) }
		if local {
			// An address nothing listens on: Reload builds a proxy for it
			// and never dials.
			rows := []registry.Route{{Host: front, Account: "shop", App: "front", Kind: "instance", Status: "ready", Addr: "127.0.0.1:1"}}
			for j := 0; j < pathReloadTargets; j++ {
				rows = append(rows, registry.Route{Host: target(j), Account: "shop", App: "back", Kind: "instance", Status: "ready", Addr: "127.0.0.1:1"})
			}
			for _, rt := range rows {
				if err := reg.Upsert(rt); err != nil {
					tb.Fatal(err)
				}
			}
		}
		for p := 0; p < pathReloadPrefixes; p++ {
			if err := reg.UpsertPath(registry.RoutePath{
				Host: front, Prefix: fmt.Sprintf("p%05d", p), Target: target(p % pathReloadTargets),
				Account: "shop", App: "front",
			}); err != nil {
				tb.Fatal(err)
			}
		}
	}
	return reg
}

// pathReloadLive counts the path entries the published table holds, in the
// served hosts' maps and in the remote map.
func pathReloadLive(e *Edge) int {
	n := 0
	tb := e.table()
	for _, up := range tb.hosts {
		if up.alias {
			continue // an alias carries its primary's map, not rows of its own
		}
		n += len(up.paths)
	}
	for _, rm := range tb.remote {
		n += len(rm.prefixes)
	}
	return n
}

// BenchmarkReloadPaths is the cost budget's edge half (spec §6): one Reload
// over a registry holding 1, 5 and 10 hosts × 10,000 path rows, with the
// route_paths generation unchanged since the last Reload (the steady state:
// the rows are reused). The cold sub-benchmark reads them again on every
// Reload, the cost of the first Reload after a path write. After the timing
// each checks the live table holds every row, so a workload the code under
// test dropped cannot pass as cheap.
func BenchmarkReloadPaths(b *testing.B) {
	for _, hosts := range []int{1, 5, 10} {
		reg := pathReloadRegistry(b, hosts, pathReloadLocal)
		e, err := New(reg, nil)
		if err != nil {
			b.Fatal(err)
		}
		for _, cold := range []bool{false, true} {
			name := fmt.Sprintf("hosts=%d", hosts)
			if cold {
				name += "/cold"
			}
			b.Run(name, func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					if cold {
						e.pathRows = pathRowCache{}
					}
					if err := e.Reload(); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				if got, want := pathReloadLive(e), hosts*pathReloadPrefixes; got != want {
					b.Fatalf("live table holds %d path entries, want %d", got, want)
				}
			})
		}
	}
}
