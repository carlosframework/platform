package domains

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestReconcileUnchangedPathsWritesNothing is the cost budget's write half
// (spec §6): a republish that changes no path row writes no path row. The
// pass runs every few seconds on every box, so rewriting 10,000 identical
// rows each time would be the whole cost of the section.
func TestReconcileUnchangedPathsWritesNothing(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "go.tito.io", "tito", "go")
	addRoute(t, reg, "beta.tito.io", "tito", "go")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths: map[string]string{
			"paulca":  "go.tito.io",
			"bigcorp": "go.tito.io",
			"canary":  "beta.tito.io",
		},
	})
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}

	calls := 0
	upsertPathHook = func(registry.RoutePath) { calls++ }
	t.Cleanup(func() { upsertPathHook = nil })
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("second pass over an unchanged claim upserted %d path rows, want 0", calls)
	}
	got := pathsByPrefix(t, reg, "ti.to")
	want := map[string]string{"paulca": "go.tito.io", "bigcorp": "go.tito.io", "canary": "beta.tito.io"}
	if len(got) != len(want) {
		t.Fatalf("route_paths = %v, want %v", got, want)
	}
	for p, tgt := range want {
		if got[p] != tgt {
			t.Fatalf("route_paths = %v, want %v", got, want)
		}
	}
}

// TestReconcileRepointedPathWritesOnlyThatRow is the other half of the diff:
// skipping unchanged rows must never skip a changed one. Repointing one
// prefix of three writes exactly that row, with its new target.
func TestReconcileRepointedPathWritesOnlyThatRow(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "go.tito.io", "tito", "go")
	addRoute(t, reg, "beta.tito.io", "tito", "go")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "go.tito.io", "bigcorp": "go.tito.io", "canary": "go.tito.io"},
	})
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := SetClaimPaths(ctx, s, "ti.to", "tito", "classic",
		map[string]string{"paulca": "go.tito.io", "bigcorp": "go.tito.io", "canary": "beta.tito.io"}); err != nil {
		t.Fatal(err)
	}

	var written []registry.RoutePath
	upsertPathHook = func(p registry.RoutePath) { written = append(written, p) }
	t.Cleanup(func() { upsertPathHook = nil })
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(written) != 1 || written[0].Prefix != "canary" || written[0].Target != "beta.tito.io" {
		t.Fatalf("pass after repointing canary upserted %+v, want only canary -> beta.tito.io", written)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); got["canary"] != "beta.tito.io" || got["paulca"] != "go.tito.io" || len(got) != 3 {
		t.Fatalf("route_paths = %v, want canary -> beta.tito.io and the other two unchanged", got)
	}
}

// TestReconcileRestoresAHandEditedPathRow: once a pass has left the table
// equal to the desired set, later passes skip reading it, but only while its
// generation stands still. A row deleted or repointed by any other writer
// moves the generation, and the next pass puts both back.
func TestReconcileRestoresAHandEditedPathRow(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "go.tito.io", "tito", "go")
	addRoute(t, reg, "beta.tito.io", "tito", "go")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "go.tito.io", "bigcorp": "go.tito.io", "canary": "go.tito.io"},
	})
	for range 2 { // the second pass is the one that skips
		if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.DeletePath("ti.to", "paulca"); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertPath(registry.RoutePath{Host: "ti.to", Prefix: "canary", Target: "beta.tito.io", Account: "tito", App: "classic"}); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	got := pathsByPrefix(t, reg, "ti.to")
	if len(got) != 3 || got["paulca"] != "go.tito.io" || got["canary"] != "go.tito.io" {
		t.Fatalf("route_paths = %v, want the hand-deleted and hand-repointed rows restored to go.tito.io", got)
	}
}

// pathCostPrefixes is the per-host prefix count of the cost budget (spec
// §6): every benchmark below runs hosts × this many path rows.
const pathCostPrefixes = 10_000

// pathCostTargets is how many target routes each front host's prefixes are
// spread over, round-robin.
const pathCostTargets = 10

// pathCostLocal is the placement the benchmarks run with. Every box derives
// every path-routed host's rows (spec §5.1), and the box serving neither the
// fronts nor the targets is the common case once every box holds every map,
// so the workload is non-local.
const pathCostLocal = false

func pathCostFront(i int) string     { return fmt.Sprintf("front-%d.example.com", i) }
func pathCostTarget(i, j int) string { return fmt.Sprintf("target-%d-%d.example.com", i, j) }

// pathCostRoutes writes the route rows of a hosts-wide workload into reg.
// With local false it writes none: the fronts and targets are homed on other
// boxes, and the reconcile pass derives their rows without seeing them.
func pathCostRoutes(tb testing.TB, reg *registry.Registry, hosts int, local bool) {
	tb.Helper()
	if !local {
		return
	}
	for i := 0; i < hosts; i++ {
		rows := []registry.Route{{Host: pathCostFront(i), Account: "shop", App: "front", Kind: "instance", Status: "ready"}}
		for j := 0; j < pathCostTargets; j++ {
			rows = append(rows, registry.Route{Host: pathCostTarget(i, j), Account: "shop", App: "back", Kind: "instance", Status: "ready"})
		}
		for _, rt := range rows {
			if err := reg.Upsert(rt); err != nil {
				tb.Fatal(err)
			}
		}
	}
}

// pathCostClaims publishes one claim per front host, each with
// pathCostPrefixes prefixes spread over the host's targets.
func pathCostClaims(tb testing.TB, s release.Store, hosts int) {
	tb.Helper()
	for i := 0; i < hosts; i++ {
		paths := make(map[string]string, pathCostPrefixes)
		for p := 0; p < pathCostPrefixes; p++ {
			paths[fmt.Sprintf("p%05d", p)] = pathCostTarget(i, p%pathCostTargets)
		}
		c := Claim{
			Schema: 1, Host: pathCostFront(i), Account: "shop", App: "front", Route: pathCostFront(i),
			CreatedAt: "2026-09-03T00:00:00Z", Paths: paths,
		}
		body, err := json.Marshal(c)
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := s.Put(context.Background(), ClaimKey(c.Host), body, ""); err != nil {
			tb.Fatal(err)
		}
	}
}

// pathCostSettle backdates every claim object under root by an hour. The
// claim cache keeps a claim only once it is older than modSettle, as every
// claim is in production's steady state; without this each timed pass would
// re-read and re-parse every claim body.
func pathCostSettle(tb testing.TB, root string) {
	tb.Helper()
	old := time.Now().Add(-time.Hour)
	err := filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		return os.Chtimes(p, old, old)
	})
	if err != nil {
		tb.Fatal(err)
	}
}

func pathCostRegistry(tb testing.TB, hosts int, local bool) *registry.Registry {
	tb.Helper()
	reg, err := registry.Open(filepath.Join(tb.TempDir(), "registry.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { reg.Close() })
	pathCostRoutes(tb, reg, hosts, local)
	return reg
}

func pathCostWantRows(b *testing.B, reg *registry.Registry, hosts int) {
	b.Helper()
	rows, err := reg.ListPaths()
	if err != nil {
		b.Fatal(err)
	}
	if want := hosts * pathCostPrefixes; len(rows) != want {
		b.Fatalf("route_paths holds %d rows, want %d: the workload did not survive the pass", len(rows), want)
	}
}

// BenchmarkReconcilePathSection is the cost budget's reconcile half (spec
// §6): one ReconcileAliases pass at 1, 5 and 10 hosts × 10,000 prefixes.
// "unchanged" is the steady state every box runs every few seconds, after
// the first derivation; "initial" is that first derivation into an empty
// table.
func BenchmarkReconcilePathSection(b *testing.B) {
	ctx := context.Background()
	// With a local workload the pass logs one line per front host per pass
	// ("a real route owns that host"); at five passes per run that is
	// noise, not signal.
	prev := log.Writer()
	log.SetOutput(io.Discard)
	b.Cleanup(func() { log.SetOutput(prev) })
	for _, hosts := range []int{1, 5, 10} {
		b.Run(fmt.Sprintf("hosts=%d", hosts), func(b *testing.B) {
			root := b.TempDir()
			s := release.NewDirStore(root)
			pathCostClaims(b, s, hosts)
			pathCostSettle(b, root)

			b.Run("unchanged", func(b *testing.B) {
				reg := pathCostRegistry(b, hosts, pathCostLocal)
				cache := &ClaimCache{}
				if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, cache); err != nil {
					b.Fatal(err)
				}
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, cache); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				pathCostWantRows(b, reg, hosts)
			})

			b.Run("initial", func(b *testing.B) {
				var reg *registry.Registry
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					reg = pathCostRegistry(b, hosts, pathCostLocal)
					cache := &ClaimCache{}
					b.StartTimer()
					if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, cache); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				pathCostWantRows(b, reg, hosts)
			})
		})
	}
}
