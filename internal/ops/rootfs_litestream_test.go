package ops

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// litestreamRow is one row of the box-wide replication partition tests: a
// route, and whether its database belongs to the activator (skipped by
// FleetDBsWithSkipped, listed by HibernatingHosts) or to box-wide
// litestream (replicated, not listed).
type litestreamRow struct {
	name      string
	rt        registry.Route
	activator bool
}

// checkPartition writes each row's database, upserts the rows, and checks
// that FleetDBsWithSkipped and HibernatingHosts split them as each row says.
func checkPartition(t *testing.T, dir string, rows []litestreamRow) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	for _, r := range rows {
		if err := os.MkdirAll(filepath.Dir(r.rt.DBPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.rt.DBPath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := reg.Upsert(r.rt); err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
	}
	dbs, skipped, err := FleetDBsWithSkipped(reg, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	hib, err := HibernatingHosts(reg)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{}
	for _, h := range hib {
		listed[h.Host] = h.DBPath
	}
	for _, r := range rows {
		replicated := slices.Contains(dbs, r.rt.DBPath)
		path, drilled := listed[r.rt.Host]
		switch {
		case r.activator && replicated:
			t.Errorf("%s: %s is replicated box-wide beside the activator's replication: dbs %v", r.name, r.rt.DBPath, dbs)
		case r.activator && (!drilled || path != r.rt.DBPath):
			t.Errorf("%s: HibernatingHosts lists %v, want %s at %s (else no pass drills it)", r.name, hib, r.rt.Host, r.rt.DBPath)
		case !r.activator && !replicated:
			t.Errorf("%s: %s is not replicated box-wide: dbs %v, skipped %v", r.name, r.rt.DBPath, dbs, skipped)
		case !r.activator && drilled:
			t.Errorf("%s: HibernatingHosts lists %s, which box-wide litestream replicates", r.name, r.rt.Host)
		}
	}
}

// TestFleetDBsExcludesResidentRootfs: a resident rootfs instance never
// sleeps, but the activator holds its lease and replicates its database
// (Route.ActivatorLeased), so box-wide litestream must not claim it: two
// writers on one replica. The restore drill lists it instead. A binary
// hibernate=false row (as TestFleetDBsDiscoversNestedDatabases sets up) is
// still box-wide litestream's, and an unknown runtime is fixed and inert,
// the activator's like a resident.
func TestFleetDBsExcludesResidentRootfs(t *testing.T) {
	dir := t.TempDir()
	nested := func(host string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Socket: provision.NestedSocket(host), DBPath: provision.NestedDBPath(dir, host)}
	}
	resident := nested("shop.example.com")
	resident.Runtime = registry.RuntimeRootfsV1
	binaryAwake := nested("bab.example.com")
	binaryAsleep := nested("asleep.example.com")
	binaryAsleep.Hibernate = true
	unknown := nested("later.example.com")
	unknown.Runtime = "rootfs-v9"
	checkPartition(t, dir, []litestreamRow{
		{"resident rootfs", resident, true},
		{"binary hibernate=false", binaryAwake, false},
		{"binary hibernating", binaryAsleep, true},
		{"unknown runtime", unknown, true},
	})
}

// TestFleetDBsStillExcludesHibernatingSidecars [Astra R1 1]: a hibernating
// binary sidecar, with the database path sidecarRouteFor mints, is the
// activator's to replicate on main, so box-wide litestream skips it and the
// restore drill lists it. An always-on sidecar's database is replicated
// box-wide as on main. ActivatorOwned is instance-only: put in place of
// ActivatorLeased it would hand the hibernating sidecar to box-wide
// litestream as well.
func TestFleetDBsStillExcludesHibernatingSidecars(t *testing.T) {
	dir := t.TempDir()
	sidecar := func(host string, hib bool) registry.Route {
		return registry.Route{Host: host, Kind: provision.SidecarKind, App: "shop", DBPath: provision.DefaultDBPath(dir, host), Hibernate: hib, Status: "ready"}
	}
	checkPartition(t, dir, []litestreamRow{
		{"hibernating sidecar", sidecar("jobs.example.com", true), true},
		{"always-on sidecar", sidecar("mail.example.com", false), false},
	})
}
