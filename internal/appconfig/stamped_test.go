package appconfig

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func stampedRoute(host, unit string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", App: "relay", Account: "bab",
		Status: "ready", Addr: "127.0.0.1:8451", Unit: unit}
}

func TestStampedAdmitsInstanceServiceAndPlatformRows(t *testing.T) {
	inst := stampedRoute("relay.example.com", "relay.service")
	svc := inst
	svc.Kind = "service"
	plat := inst
	plat.Platform = true
	for name, rt := range map[string]registry.Route{"instance": inst, "service": svc, "platform": plat} {
		if !Stamped(rt) {
			t.Errorf("%s: Stamped = false, want true", name)
		}
		if !unitDelivered(rt) {
			t.Errorf("%s: unitDelivered = false, want true", name)
		}
	}
}

func TestStampedRejectsUnstampedNotReadyStaticAndAppless(t *testing.T) {
	base := stampedRoute("relay.example.com", "relay.service")
	cases := map[string]func(registry.Route) registry.Route{
		"no unit": func(r registry.Route) registry.Route { r.Unit = ""; return r },
		"pending": func(r registry.Route) registry.Route { r.Status = "pending"; return r },
		"static":  func(r registry.Route) registry.Route { r.Kind = "static"; return r },
		"no app":  func(r registry.Route) registry.Route { r.App = ""; return r },
	}
	for name, mut := range cases {
		if Stamped(mut(base)) {
			t.Errorf("%s: Stamped = true, want false", name)
		}
	}
}

func TestExecRouteBaseExcludesStampedRoutes(t *testing.T) {
	rt := stampedRoute("relay.example.com", "relay.service")
	if execRouteBase(rt) {
		t.Fatal("execRouteBase admitted a stamped route; the root pass owns it")
	}
	if execAddrCandidate(rt) {
		t.Fatal("execAddrCandidate admitted a stamped route")
	}
	rt.Unit = ""
	if !execAddrCandidate(rt) {
		t.Fatal("the same route without a stamp must still be an exec addr candidate")
	}
}

func TestStampShape(t *testing.T) {
	ok := stampedRoute("relay.example.com", "relay.service")
	if err := StampShape(ok); err != nil {
		t.Fatalf("StampShape(addr route) = %v, want nil", err)
	}
	addrs := ok
	addrs.Addr, addrs.Addrs = "", "127.0.0.1:1,127.0.0.1:2"
	if err := StampShape(addrs); err != nil {
		t.Fatalf("StampShape(addrs route) = %v, want nil", err)
	}
	sock := ok
	sock.Socket = "/run/x.sock"
	if err := StampShape(sock); err == nil || !strings.Contains(err.Error(), "socket") {
		t.Fatalf("StampShape(socket route) = %v, want a socket refusal", err)
	}
	hib := ok
	hib.Hibernate = true
	if err := StampShape(hib); err == nil || !strings.Contains(err.Error(), "hibernat") {
		t.Fatalf("StampShape(hibernating route) = %v, want a hibernate refusal", err)
	}
	none := ok
	none.Addr = ""
	if err := StampShape(none); err == nil || !strings.Contains(err.Error(), "addr") {
		t.Fatalf("StampShape(no upstream) = %v, want an addr refusal", err)
	}
}

func TestDeliverableUnitName(t *testing.T) {
	for _, good := range []string{"relay.service", "woodstar-relay.service", "console.service", "a_b.c.service"} {
		if err := DeliverableUnitName(good); err != nil {
			t.Errorf("%s: %v, want accepted", good, err)
		}
	}
	for name, want := range map[string]string{
		"carlos-app@.service":  "template",
		"carlos-app@x.service": "template",
		"carlos-.service":      "prefix",
		"":                     "unit name",
		"relay":                "unit name",
		"a/b.service":          "unit name",
	} {
		err := DeliverableUnitName(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want a refusal mentioning %q", name, err, want)
		}
	}
}

func TestBareHostname(t *testing.T) {
	for _, good := range []string{"relay.example.com", "a", "woodstar-relay.bdm.oncarlos.com", "X1.y2"} {
		if !BareHostname(good) {
			t.Errorf("%q: want bare", good)
		}
	}
	for _, bad := range []string{"", ".", "..", "a..b", "-a.b", "a-.b", "a\nUser=root", "a b", "a/b", strings.Repeat("a", 254)} {
		if BareHostname(bad) {
			t.Errorf("%q: want refused", bad)
		}
	}
}
