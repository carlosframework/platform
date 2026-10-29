package release

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestRegionalTarget pins the one eligibility predicate (spec §7.2, D10): a
// ready, provisioned, socket-served instance of the claim's account and app
// in the box's own region is a target, and each single change makes it not
// one.
func TestRegionalTarget(t *testing.T) {
	base := func() registry.Route {
		return registry.Route{
			Host: "shop-uk.example.net", Kind: "instance", Socket: "/run/carlos/shop-uk.sock",
			Status: "ready", Provisioned: true, Account: "acct", App: "shop", Region: "uk",
		}
	}
	if !RegionalTarget(base(), "acct", "shop", "uk") {
		t.Fatal("a ready provisioned socket instance in its own region is not a target")
	}
	legacy := base()
	legacy.Kind = ""
	if !RegionalTarget(legacy, "acct", "shop", "uk") {
		t.Fatal(`Kind "" (a legacy instance row) is not a target`)
	}
	cases := []struct {
		name    string
		mod     func(*registry.Route)
		account string
		app     string
		region  string
	}{
		{name: "another account", account: "other"},
		{name: "another app", app: "cafe"},
		{name: "static kind", mod: func(r *registry.Route) { r.Kind = "static" }},
		{name: "service kind", mod: func(r *registry.Route) { r.Kind = "service" }},
		{name: "not provisioned", mod: func(r *registry.Route) { r.Provisioned = false }},
		{name: "sidecar", mod: func(r *registry.Route) { r.Kind = "sidecar" }},
		{name: "replica", mod: func(r *registry.Route) { r.Replica = true }},
		{name: "fleet placed", mod: func(r *registry.Route) { r.Region = "fleet/x" }, region: "fleet/x"},
		{name: "tunnel", mod: func(r *registry.Route) { r.Tunnel = "x" }},
		{name: "addr not socket", mod: func(r *registry.Route) { r.Socket, r.Addr = "", "127.0.0.1:9" }},
		{name: "starting", mod: func(r *registry.Route) { r.Status = "starting" }},
		{name: "home region asked", region: "-"},
		{name: "route in the home region", mod: func(r *registry.Route) { r.Region = "" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rt := base()
			if c.mod != nil {
				c.mod(&rt)
			}
			account, app, region := "acct", "shop", "uk"
			if c.account != "" {
				account = c.account
			}
			if c.app != "" {
				app = c.app
			}
			switch c.region {
			case "":
			case "-":
				region = ""
			default:
				region = c.region
			}
			if RegionalTarget(rt, account, app, region) {
				t.Fatalf("RegionalTarget(%+v, %q, %q, %q) = true, want false", rt, account, app, region)
			}
		})
	}
	// The home region is a region like any other: a home-region route is a
	// target for the home region.
	home := base()
	home.Region = ""
	if !RegionalTarget(home, "acct", "shop", "") {
		t.Fatal("a home-region route is not a target for the home region")
	}
}
