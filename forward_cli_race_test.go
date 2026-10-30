package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// carlos route's single-row axes read the row, run their own checks on it,
// then write. If the hub's forward phase replaces the row with a forward row
// in between, the registry refuses the write with ErrForwardRow, and the
// verb answers FPR-C01 like every other refusal of a forward host (fleet
// public routes spec §4.2). One child per axis helper, each re-executing
// this test binary because the refusal exits the process: the child reads
// the ordinary row, the race turns the host forward, and the helper runs on
// the row it read.
func TestRouteSingleAxisWriteRaceAnswersC01(t *testing.T) {
	const host = "shop.example.com"
	want := fleetRoutesC01(t, host, "shop", "home")
	for _, axis := range []string{"grant", "hibernate", "backing", "unit", "replication"} {
		t.Run(axis, func(t *testing.T) {
			regPath := filepath.Join(t.TempDir(), "registry.db")
			cmd := exec.Command(os.Args[0], "-test.run=^TestRouteAxisRaceHelper$")
			cmd.Env = carlosTestEnv(t, "CARLOS_ROUTE_RACE_AXIS="+axis, "CARLOS_ROUTE_RACE_REGISTRY="+regPath,
				"CARLOS_DATA_DIR="+t.TempDir())
			cmd.Dir = t.TempDir()
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("route --%s raced by a forward row: err %v, want exit 1\n%s", axis, err, out)
			}
			if !strings.Contains(string(out), want) {
				t.Fatalf("route --%s raced by a forward row did not answer FPR-C01 %q:\n%s", axis, want, out)
			}
			reg, err := registry.Open(regPath)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			if got, err := reg.Get(host); err != nil || got == nil || !got.InertForward() {
				t.Fatalf("the forward row after the refused write: %+v, %v", got, err)
			}
		})
	}
}

// TestRouteAxisRaceHelper is the child of TestRouteSingleAxisWriteRaceAnswersC01.
func TestRouteAxisRaceHelper(t *testing.T) {
	axis, regPath := os.Getenv("CARLOS_ROUTE_RACE_AXIS"), os.Getenv("CARLOS_ROUTE_RACE_REGISTRY")
	if axis == "" {
		t.Skip("the child of TestRouteSingleAxisWriteRaceAnswersC01")
	}
	r, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	const host = "shop.example.com"
	// An ordinary row the axis below writes: a unit-backed instance holding
	// a grant and hibernating, with a database path; --unit wants an
	// always-on addr-backed row that is not unit-backed.
	row := registry.Route{Host: host, Kind: "instance", App: "shop", Account: "bah",
		Addr: "127.0.0.1:9000", Backing: registry.BackingUnit, Caps: "doc-engine", Hibernate: true,
		DBPath: "/data/" + host + ".db", Status: "ready"}
	if axis == "unit" {
		row.Backing, row.Hibernate, row.Caps = "", false, ""
	}
	if err := r.Upsert(row); err != nil {
		t.Fatal(err)
	}
	rt, err := r.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("Get = %+v, %v", rt, err)
	}
	// The race: the host becomes a forward row after the verb read it.
	if err := r.Delete(host); err != nil {
		t.Fatal(err)
	}
	if err := r.PutForward(registry.Route{Host: host, Kind: registry.KindForward, Slug: "shop", App: "shop",
		Account: "bah", Region: registry.PlacementTarget("home"), Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	switch axis {
	case "grant":
		runRouteGrant(r, *rt, "", "doc-engine", false)
	case "hibernate":
		runRouteHibernate(r, *rt, false, false)
	case "backing":
		runRouteBacking(r, *rt, "", false)
	case "unit":
		runRouteUnit(r, *rt, "shop.service", false)
	case "replication":
		runRouteReplication(r, *rt, registry.ReplicationDaily, false)
	}
	t.Fatalf("route --%s returned instead of refusing", axis)
}
