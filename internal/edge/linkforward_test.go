package edge

// Linked deployments slice 1, Task 3: the one verdict judges link-placed
// forward rows as well as fleet rows (spec §6.2). A link row is eligible only
// on the hub, inert, with no fleet columns, and when its raw account owns
// the link in the link owners map; fleet owners never admit it, and link
// owners never admit a fleet row. The channel's credential is a link's
// alone: VerifyDynamic, the fleet answer, refuses it.

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func linkOwnersFixture() ForwardOwners {
	return ForwardOwners{
		Fleets: map[string]string{"home": fwdOwner},
		Links:  map[string]string{linkTestID: fwdOwner},
	}
}

// readyLinkRow is linkForwardRow as the registry reads it back.
func readyLinkRow(mut func(*registry.Route)) registry.Route {
	rt := linkForwardRow(linkTestHost, linkTestID, fwdOwner)
	rt.Status, rt.Provisioned = "ready", true
	if mut != nil {
		mut(&rt)
	}
	return rt
}

func TestLinkServeEligible(t *testing.T) {
	owners := linkOwnersFixture()
	cases := []struct {
		name   string
		rt     registry.Route
		hub    bool
		owners ForwardOwners
		want   bool
	}{
		{"eligible", readyLinkRow(nil), true, owners, true},
		{"hub off", readyLinkRow(nil), false, owners, false},
		{"owner mismatch", readyLinkRow(func(r *registry.Route) { r.Account = fwdOther }), true, owners, false},
		{"link owned by another account", readyLinkRow(nil), true, ForwardOwners{Links: map[string]string{linkTestID: fwdOther}}, false},
		{"unknown link", readyLinkRow(func(r *registry.Route) { r.Region = registry.LinkPlacementPrefix + "ba9876543210" }), true, owners, false},
		{"empty raw account", readyLinkRow(func(r *registry.Route) { r.Account = "" }), true, owners, false},
		{"empty raw account, link owned by empty account", readyLinkRow(func(r *registry.Route) { r.Account = "" }), true, ForwardOwners{Links: map[string]string{linkTestID: ""}}, false},
		{"no link owners at all", readyLinkRow(nil), true, ForwardOwners{Fleets: owners.Fleets}, false},
		{"the link ID as a fleet name does not admit it", readyLinkRow(nil), true,
			ForwardOwners{Fleets: map[string]string{linkTestID: fwdOwner, "link:" + linkTestID: fwdOwner, "link": fwdOwner}}, false},
		{"malformed link placement", readyLinkRow(func(r *registry.Route) { r.Region = "link/XYZ" }), true, owners, false},
		{"fleet box columns", readyLinkRow(func(r *registry.Route) { r.FleetBox = "box-1" }), true, owners, false},
		{"fleet label", readyLinkRow(func(r *registry.Route) { r.FleetLabel = "box-1" }), true, owners, false},
		{"replica set columns", readyLinkRow(func(r *registry.Route) {
			r.FleetBoxes, r.Copies, r.ReplicaRevision, r.ReplicaIncarnation = `["box-1"]`, 1, 1, "i1"
		}), true, owners, false},
		// Link owners never admit a fleet row.
		{"fleet row judged by link owners only", forwardRow("x.example.com", "home", fwdOwner), true,
			ForwardOwners{Links: map[string]string{"home": fwdOwner}}, false},
	}
	for _, c := range cases {
		ok, why := FleetServeEligible(c.rt, c.hub, c.owners)
		if ok != c.want || (why != "") == ok {
			t.Errorf("%s: FleetServeEligible = (%v, %q), want ok=%v with a reason exactly when refused", c.name, ok, why, c.want)
		}
	}
	for _, f := range registry.ForwardForbidden {
		rt := readyLinkRow(nil)
		setStray(t, &rt, f.Field)
		if ok, why := FleetServeEligible(rt, true, owners); ok || why == "" {
			t.Errorf("link row with stray %s: FleetServeEligible = (%v, %q), want refused", f.Field, ok, why)
		}
	}
}

func TestLinkDispatchArm(t *testing.T) {
	rt := readyLinkRow(nil)
	if got := DispatchArm(rt, true, true); got != ArmLink {
		t.Errorf("DispatchArm(admitted link row) = %v, want ArmLink", got)
	}
	if got := DispatchArm(rt, false, true); got != ArmNone {
		t.Errorf("DispatchArm(link row not in Arm) = %v, want ArmNone", got)
	}
	fleet := forwardRow("x.example.com", "home", fwdOwner)
	if got := DispatchArm(fleet, true, true); got != ArmForward {
		t.Errorf("DispatchArm(admitted fleet forward row) = %v, want ArmForward", got)
	}
	// A row's own Tunnel reaches the tunnel arm only under a name a fleet
	// box can register: never a link's channel, never a malformed name
	// (Fable final review), and the row falls to no other arm either.
	for _, tunnel := range []string{registry.LinkChannelName(linkTestID), "Box_1", "a/b", strings.Repeat("a", 33)} {
		row := registry.Route{Host: "t.example.com", Kind: "instance", Status: "ready", Tunnel: tunnel, Socket: "/run/x.sock"}
		if got := DispatchArm(row, false, true); got != ArmNone {
			t.Errorf("DispatchArm(Tunnel %q) = %v, want ArmNone", tunnel, got)
		}
	}
	if got := DispatchArm(registry.Route{Host: "t.example.com", Kind: "instance", Status: "ready", Tunnel: "box-1"}, false, true); got != ArmTunnel {
		t.Errorf("DispatchArm(Tunnel box-1) = %v, want ArmTunnel", got)
	}
}

func TestLinkFleetArmVerdict(t *testing.T) {
	ok := readyLinkRow(nil)
	other := readyLinkRow(func(r *registry.Route) { r.Host, r.Account = "shop.baj.apps.example.com", fwdOther })
	dark := readyLinkRow(func(r *registry.Route) { r.Host, r.Status = "late.bah.apps.example.com", "creating" })
	fleet := forwardRow("x.example.com", "home", fwdOwner)
	fleet.Status = "ready"
	routes := []registry.Route{ok, other, dark, fleet}

	v := FleetArmVerdict(routes, linkOwnersFixture(), true, true)
	want := FleetServed{Link: linkTestID, App: "shop", Account: fwdOwner}
	if got, in := v.Arm[ok.Host]; !in || got != want {
		t.Errorf("Arm[%s] = %+v (%v), want %+v", ok.Host, got, in, want)
	}
	if got, in := v.Served[ok.Host]; !in || got != want {
		t.Errorf("Served[%s] = %+v (%v), want %+v", ok.Host, got, in, want)
	}
	if got := v.Arm[fleet.Host]; got != (FleetServed{Fleet: "home", App: "shop", Account: fwdOwner}) {
		t.Errorf("the fleet row's Arm = %+v, want fleet home", got)
	}
	for _, h := range []string{other.Host, dark.Host} {
		if _, refused := v.Refused[h]; !refused {
			t.Errorf("%s is not refused", h)
		}
		if _, in := v.Arm[h]; in {
			t.Errorf("%s has an Arm entry", h)
		}
	}
	// Off the hub, every link row is refused.
	off := FleetArmVerdict(routes, linkOwnersFixture(), false, true)
	if why, refused := off.Refused[ok.Host]; !refused || !strings.Contains(why, "hub") {
		t.Errorf("off the hub: Refused[%s] = %q, %v; want refused for not being the hub", ok.Host, why, refused)
	}
}

func TestVerifyDynamicRefusesLinks(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", nil)
	hub.SetDynamicAuth(map[string]string{
		linkTestName: sha256Hex(linkTestTok),
		"home/box-1": sha256Hex(fwdBox1Tok),
		// A link-shaped name that is not a well-formed link channel name.
		"link:XYZ/home": sha256Hex(linkTestTok),
	})
	if fleet, ok := hub.VerifyDynamic(linkTestName, linkTestTok); ok {
		t.Errorf("VerifyDynamic(%s, right token) = (%q, true), want refused", linkTestName, fleet)
	}
	if fleet, ok := hub.VerifyDynamic("link:XYZ/home", linkTestTok); ok {
		t.Errorf("VerifyDynamic(link:XYZ/home) = (%q, true), want refused", fleet)
	}
	if id, ok := hub.verifyLink(linkTestName, linkTestTok); !ok || id != linkTestID {
		t.Errorf("verifyLink(%s, right token) = (%q, %v), want (%s, true)", linkTestName, id, ok, linkTestID)
	}
	if _, ok := hub.verifyLink(linkTestName, "wrong"); ok {
		t.Error("verifyLink accepted a wrong token")
	}
	if _, ok := hub.verifyLink("link:XYZ/home", linkTestTok); ok {
		t.Error("verifyLink accepted a malformed link channel name")
	}
	if _, ok := hub.verifyLink("home/box-1", fwdBox1Tok); ok {
		t.Error("verifyLink accepted a fleet channel")
	}
	if fleet, ok := hub.VerifyDynamic("home/box-1", fwdBox1Tok); !ok || fleet != "home" {
		t.Errorf("control: VerifyDynamic(home/box-1) = (%q, %v), want (home, true)", fleet, ok)
	}
}
