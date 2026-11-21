package registry

import (
	"fmt"
	"path/filepath"
	"testing"
)

// pathBenchPrefixes and pathBenchTargets are the cost budget's workload
// (spec §6), the same shape as the domains package's
// BenchmarkReconcilePathSection: hosts × 10,000 prefixes, each host's
// prefixes spread round-robin over ten target routes.
const (
	pathBenchPrefixes = 10_000
	pathBenchTargets  = 10
)

// pathBenchLocal is the placement the benchmark runs with: true writes the
// front and target route rows on this box as well as the path rows. Later
// tasks flip it to false (rows for hosts and targets homed elsewhere).
const pathBenchLocal = true

// pathBenchRegistry opens a registry holding hosts × pathBenchPrefixes
// route_paths rows, and, with local, the fronts' and targets' route rows.
func pathBenchRegistry(tb testing.TB, hosts int, local bool) *Registry {
	tb.Helper()
	reg, err := Open(filepath.Join(tb.TempDir(), "registry.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { reg.Close() })
	for i := 0; i < hosts; i++ {
		front := fmt.Sprintf("front-%d.example.com", i)
		target := func(j int) string { return fmt.Sprintf("target-%d-%d.example.com", i, j) }
		if local {
			if err := reg.Upsert(Route{Host: front, Account: "shop", App: "front", Kind: "instance", Status: "ready"}); err != nil {
				tb.Fatal(err)
			}
			for j := 0; j < pathBenchTargets; j++ {
				if err := reg.Upsert(Route{Host: target(j), Account: "shop", App: "back", Kind: "instance", Status: "ready"}); err != nil {
					tb.Fatal(err)
				}
			}
		}
		for p := 0; p < pathBenchPrefixes; p++ {
			if err := reg.UpsertPath(RoutePath{
				Host: front, Prefix: fmt.Sprintf("p%05d", p), Target: target(p % pathBenchTargets),
				Account: "shop", App: "front",
			}); err != nil {
				tb.Fatal(err)
			}
		}
	}
	return reg
}

// BenchmarkFingerprintPaths is the cost budget's poll half (spec §6): one
// Fingerprint over a registry holding 1, 5 and 10 hosts × 10,000 path rows.
// Watch runs it every two seconds on every box.
func BenchmarkFingerprintPaths(b *testing.B) {
	for _, hosts := range []int{1, 5, 10} {
		reg := pathBenchRegistry(b, hosts, pathBenchLocal)
		b.Run(fmt.Sprintf("hosts=%d", hosts), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := reg.Fingerprint(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
