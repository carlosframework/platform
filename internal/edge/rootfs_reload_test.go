package edge

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// reloadRows are the rows the edge's three activator tests are asked
// about: a binary instance asleep and awake, a hibernating binary sidecar,
// a resident rootfs instance and an unknown runtime (fixed and inert, so
// the activator's: registry.Route.ActivatorOwned).
func reloadRows() []registry.Route {
	row := func(host string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Status: "ready",
			Socket: "/run/carlos/instances/" + host + "/app.sock", DBPath: "/data/instances/" + host + "/" + host + ".db"}
	}
	asleep := row("asleep.example.com")
	asleep.Hibernate = true
	awake := row("awake.example.com")
	resident := row("shop.example.com")
	resident.Runtime = registry.RuntimeRootfsV1
	unknown := row("later.example.com")
	unknown.Runtime = "rootfs-v9"
	sidecar := registry.Route{Host: "jobs.example.com", Kind: "sidecar", App: "shop", Account: "bab", Status: "ready",
		Hibernate: true, DBPath: "/data/jobs.example.com.db"}
	return []registry.Route{asleep, awake, resident, unknown, sidecar}
}

// reloadOwned is which of reloadRows the activator manages after a reload.
var reloadOwned = map[string]bool{
	"asleep.example.com": true,
	"awake.example.com":  false,
	"shop.example.com":   true,
	"later.example.com":  true,
	"jobs.example.com":   false, // the edge serves no sidecar, as on main
}

func reloadRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg := openReg(t)
	for _, rt := range reloadRows() {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("upsert %s: %v", rt.Host, err)
		}
	}
	return reg
}

// TestReloadManagesResidentRootfs: the edge's activator test is
// ActivatorOwned at all three sites. A resident rootfs instance is handed
// to the activator (upstream.hibernating), is in the managed set
// RetireExcept keeps, and with generations on is reached through its
// current generation. Binary rows and the hibernating sidecar answer as on
// main.
func TestReloadManagesResidentRootfs(t *testing.T) {
	act := &fakeActivator{}
	e, err := New(reloadRegistry(t), act)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if len(act.retired) == 0 {
		t.Fatal("Reload handed no managed set to RetireExcept")
	}
	keep := act.retired[len(act.retired)-1]
	cur := e.current()
	for host, want := range reloadOwned {
		if up, ok := cur[host]; ok && up.hibernating != want {
			t.Errorf("%s: upstream.hibernating = %v, want %v", host, up.hibernating, want)
		} else if !ok && want {
			t.Errorf("%s: no upstream", host)
		}
		if keep[host] != want {
			t.Errorf("%s: in RetireExcept's managed set = %v, want %v", host, keep[host], want)
		}
	}

	// Generations on: the owned rows dial their current generation.
	gact := &genActivator{fakeGens: newFakeGens(true)}
	e, err = New(reloadRegistry(t), gact)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cur = e.current()
	for host, want := range reloadOwned {
		if up, ok := cur[host]; ok && up.genManaged != want {
			t.Errorf("%s: upstream.genManaged = %v, want %v", host, up.genManaged, want)
		}
	}
}

// TestNoActivatorAdviceNamesResidentRootfs: on a box with no activator, the
// edge's diagnostic names every row only an activator would start, a
// resident rootfs instance included, and no binary awake row.
func TestNoActivatorAdviceNamesResidentRootfs(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	if _, err := New(reloadRegistry(t), nil); err != nil {
		t.Fatalf("New: %v", err)
	}
	out := buf.String()
	for host, want := range reloadOwned {
		got := strings.Contains(out, "route "+host+" is a hibernating instance but this box has no activator")
		if got != want {
			t.Errorf("%s: no-activator advice logged = %v, want %v\n%s", host, got, want, out)
		}
	}
}
