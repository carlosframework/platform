package edge

// Hub HA spec §3.3 (local half): on the hub, a row served through a fleet's
// or a link's channel (FleetServedArm) is never refused by the hub's own
// tenant admission, because the hub runs no tenant code for it: the box at
// the far end of the channel does. Every other row is refused as before,
// and a group member never exempts a fleet arm.

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// fleetAdmission is a tenant admission that never admits, and says whether
// its box is a group member.
type fleetAdmission struct{ group bool }

func (fleetAdmission) TenantAdmitted() bool { return false }
func (a fleetAdmission) GroupMember() bool  { return a.group }

// closedOnlyAdmission never admits and has no GroupMember: absent means
// not a group member.
type closedOnlyAdmission struct{}

func (closedOnlyAdmission) TenantAdmitted() bool { return false }

// asHub makes the process environment say this box is the hub (HubArmed).
func asHub(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_TUNNEL_HOST", "127.0.0.1")
	t.Setenv("CARLOS_FLEET", "")
}

// withRoute writes one more ordinary row before the fixture's Reload, the
// first with tunnels enabled.
func withRoute(t *testing.T, rt registry.Route) RunOption {
	return func(e *Edge) {
		if err := e.reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert(%s): %v", rt.Host, err)
		}
	}
}

func assertAdmissionRefused(t *testing.T, edgeURL, host string) {
	t.Helper()
	resp := getHostFull(t, edgeURL, host)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%s: got %d, want 503 (tenant admission closed)", host, resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "10" {
		t.Fatalf("%s: Retry-After = %q, want %q (the admission refusal)", host, got, "10")
	}
}

func TestFleetArmServedWhileAdmissionClosed(t *testing.T) {
	t.Run("forward", func(t *testing.T) {
		asHub(t)
		edgeURL, hub := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"),
			WithHAAdmission(fleetAdmission{}))
		stop := startFakeRemoteHost(t, edgeURL, "acme/pi-1", "tok-pi-1", namedHandler("pi-1"))
		defer stop()
		waitForTunnelState(t, hub, "acme/pi-1", "connected", e2eReconnectBound)
		if code, body := getHost(t, edgeURL, "shop.example.com"); code != http.StatusOK || body != "pi-1" {
			t.Fatalf("got %d %q, want 200 %q (a forward row is the fleet's, not the hub's)", code, body, "pi-1")
		}
	})
	t.Run("replica set", func(t *testing.T) {
		asHub(t)
		set := registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Region: registry.PlacementTarget("acme"),
			Account: "amadan", App: "shop", Stateless: true,
			FleetBoxes: `["box-00","box-01"]`, Copies: 2, ReplicaRevision: 1, ReplicaIncarnation: "life"}
		clock := newReplicaTestClock()
		var edge *Edge
		// The copies' health without a box-side probe endpoint, as
		// newReplicaDrainRig has it: a copy is healthy while its channel
		// can take a stream.
		withProber := func(e *Edge) {
			edge = e
			e.replicaProbes = newReplicaProber(e.tunnels, func(_ context.Context, channel, host string) (replicas.Copy, error) {
				if e.tunnels.replicaChannelLost(channel) {
					return replicas.Copy{}, io.ErrUnexpectedEOF
				}
				row, err := e.reg.Get(host)
				if err != nil {
					return replicas.Copy{}, err
				}
				return replicaTestCopy(*row, strings.TrimPrefix(channel, "acme/")), nil
			}, clock)
			t.Cleanup(e.stopReplicaProbes)
		}
		// The set is written only once both boxes are connected, so each
		// copy's probe job starts with its channel there: its first probe
		// runs at once, and every later one needs exactly one tick. Time
		// moves only when every started probe has been recorded
		// (replicaSettled), so no tick is dropped and no probe is expired
		// by the advance. The edge starts out serving another forward row.
		edgeURL, hub := fleetTestEdgeWith(t, []string{"box-00", "box-01"}, forwardRow("other.example.com", "acme", "amadan"),
			WithHAAdmission(fleetAdmission{}), withProber)
		for _, label := range []string{"box-00", "box-01"} {
			stop := startFakeRemoteHost(t, edgeURL, "acme/"+label, "tok-"+label, namedHandler(label))
			defer stop()
			waitForTunnelState(t, hub, "acme/"+label, "connected", e2eReconnectBound)
		}
		if err := edge.reg.PutForward(set); err != nil {
			t.Fatal(err)
		}
		if err := edge.Reload(); err != nil {
			t.Fatal(err)
		}
		replicaSettled(t, clock, 2) // each copy's first pass
		if n := len(edge.replicaProbes.Live(set.Host)); n != 0 {
			t.Fatalf("%d copies live after one pass each, want 0 (rise is %d)", n, replicaProbeRise)
		}
		clock.advance(time.Second)
		replicaSettled(t, clock, 4) // each copy's second pass
		if n := len(edge.replicaProbes.Live(set.Host)); n != 2 {
			t.Fatalf("%d copies live after two passes each, want 2", n)
		}
		code, body := getHost(t, edgeURL, "shop.example.com")
		if code != http.StatusOK || (body != "box-00" && body != "box-01") {
			t.Fatalf("got %d %q, want 200 from a copy (a replica set is the fleet's, not the hub's)", code, body)
		}
	})
}

func TestOrdinaryTenantStillRefusedWhileAdmissionClosed(t *testing.T) {
	asHub(t)
	plain := registry.Route{Host: "plain.example.com", Kind: "instance", Status: "ready", Account: "amadan", App: "plain",
		Socket: "/nonexistent/plain.sock"}
	edgeURL, _ := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"),
		WithHAAdmission(fleetAdmission{}), withRoute(t, plain))
	assertAdmissionRefused(t, edgeURL, "plain.example.com")
}

func TestGroupMemberNeverExemptsFleetArm(t *testing.T) {
	asHub(t)
	edgeURL, hub := fleetTestEdgeWith(t, []string{"pi-1"}, forwardRow("shop.example.com", "acme", "amadan"),
		WithHAAdmission(fleetAdmission{group: true}))
	stop := startFakeRemoteHost(t, edgeURL, "acme/pi-1", "tok-pi-1", namedHandler("pi-1"))
	defer stop()
	waitForTunnelState(t, hub, "acme/pi-1", "connected", e2eReconnectBound)
	assertAdmissionRefused(t, edgeURL, "shop.example.com")
}

func TestFleetArmAdmittedTable(t *testing.T) {
	all := []Arm{ArmNone, ArmForward, ArmTunnel, ArmFleet, ArmSocket, ArmAddrs, ArmStatic, ArmStatus, ArmReplica, ArmLink}
	fleet := map[Arm]bool{ArmForward: true, ArmFleet: true, ArmReplica: true, ArmLink: true}
	for _, c := range []struct {
		name      string
		hub       bool
		admission HAAdmission
		want      func(Arm) bool
	}{
		{"not the hub", false, fleetAdmission{}, func(Arm) bool { return false }},
		{"not the hub, no admission", false, nil, func(Arm) bool { return false }},
		{"hub", true, fleetAdmission{}, func(a Arm) bool { return fleet[a] }},
		{"hub, no GroupMember", true, closedOnlyAdmission{}, func(a Arm) bool { return fleet[a] }},
		{"hub, no admission", true, nil, func(a Arm) bool { return fleet[a] }},
		{"hub, group member", true, fleetAdmission{group: true}, func(Arm) bool { return false }},
	} {
		e := &Edge{admission: c.admission}
		e.hubArmed.Store(c.hub)
		for _, arm := range all {
			if got, want := e.fleetArmAdmitted(arm), c.want(arm); got != want {
				t.Errorf("%s: fleetArmAdmitted(%d) = %v, want %v", c.name, arm, got, want)
			}
			if got := FleetServedArm(arm); got != fleet[arm] {
				t.Errorf("FleetServedArm(%d) = %v, want %v", arm, got, fleet[arm])
			}
		}
	}
}
