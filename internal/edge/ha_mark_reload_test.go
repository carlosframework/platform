package edge

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// #2188: an ordinary instance is converted to HA by marking its existing
// route. The HA ingress projection reads the mark from the instance record,
// the routing table from the registry, and while they disagree the box
// answers 503 for a host it holds. The registry watch must close that gap by
// itself, with no other route write on the box.
func TestWatchServesAHostMarkedHAAfterItsRouteExists(t *testing.T) {
	x := newPoolScene(t)
	_, _, sqid := poolNames()
	if err := x.a.reg.Upsert(registry.Route{Host: x.host, Kind: "instance", Hibernate: true, Addr: x.aApp.srv.Listener.Addr().String(),
		Status: "ready", Account: sqid, App: "a", Pool: "ha", Provisioned: true, Incarnation: poolInc, ServingSeq: poolSeq}); err != nil {
		t.Fatal(err)
	}
	x.files["annie"][x.host] = poolRouteEntry(sqid, poolInc, poolSeq)
	x.publish(t)
	x.holds(t, "annie")

	tick := startTickedWatch(t, x.a.edge, newReloadScript(t, x.a.edge))
	// Watch takes a tick only once it has handled the one before, so the
	// second send returns with the unmarked route loaded and recorded.
	sendTick(t, tick)
	sendTick(t, tick)
	x.wantHAUnavailable(t, x.a, "annie", x.host)

	if err := x.a.reg.SetHA(x.host); err != nil {
		t.Fatal(err)
	}
	sendTick(t, tick)
	sendTick(t, tick)
	x.wantServed(t, x.a, "annie", x.host, "annie")
}
