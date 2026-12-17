package host

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// #1091 Task 3 (D3): a region HA group member that carries the apps domain
// publishes its ready HA pool route as a home entry with the platform-class
// mark. That mark is what lets every other box's wildcard manager derive
// the route's account parent from the member's file alone (homemap.go's
// platform fold, edge.deploymentHosts), so a parent no fixed box homes is
// still derived.
func TestMemberEdgesFileMarksHAPoolRoutePlatform(t *testing.T) {
	s := domains.Sqid(2)
	host := "a." + s + ".apps.example.test"
	env := map[string]string{
		hostenv.BoxReference:   hostenv.GroupReference,
		"CARLOS_POOLS":         "ha",
		"PLATFORM_APPS_DOMAIN": "apps.example.test",
	}
	// The publisher reads its served pools and apps domain from the process
	// environment (edgesFileWriteClaims), as the member's agent does.
	for k, v := range env {
		t.Setenv(k, v)
	}
	getenv := func(k string) string { return env[k] }
	if !groupReferenced(getenv) {
		t.Fatal("fixture is not a group member")
	}
	shared, inbound, named := edgesFileEligibility(getenv)
	ident := edgesFile{Box: "g-bbbbbbbbbbbbbbbbbbbb", BoxID: "g-bbbbbbbbbbbbbbbbbbbb",
		ServesSharedPool: shared, AcceptsInbound: inbound, NamedPools: named,
		ServedPools: edgesFileServedPools(provisionTickConfig(getenv)),
		RoleSource:  &groupRoleSource{rolePublication{role: boxroles.Serve, admitted: true}}}

	store, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/a.sock", Status: "ready",
		Account: s, App: "a", Pool: "ha", HA: true, Provisioned: true, Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(host); err != nil || rt == nil || !rt.HA || !rt.Provisioned || rt.Pool != "ha" {
		t.Fatalf("setup: route = %+v, %v; want a provisioned HA route in pool ha", rt, err)
	}
	var last []byte
	if err := edgesFileWriteClaims(context.Background(), store, reg, ident, "192.0.2.11", &last, true, nil, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	body, _, err := store.Get(context.Background(), edgesFileKey(ident.Box))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	h, ok := f.Hosts[host]
	if !ok {
		t.Fatalf("%s not published by the member:\n%s", host, body)
	}
	if h.Role != "home" || !h.Platform || h.Alias {
		t.Fatalf("%s = %+v; want a home entry, platform-class, not an alias", host, h)
	}
	if h.Account != s || h.App != "a" {
		t.Errorf("%s owner = %s/%s; want %s/a", host, h.Account, h.App, s)
	}
	// Admission-aware, as a member's file is: the reader keeps its names
	// before the first address and holds them to the admission rules.
	if !strings.Contains(string(body), `"box_role":"serve"`) {
		t.Errorf("member file carries no box role:\n%s", body)
	}

	// Control: the same row not provisioned (no platform-class source) is
	// published unmarked, so it is the mark, not the pool, that derives.
	rt, _ := reg.Get(host)
	rt.Provisioned = false
	if err := reg.Delete(host); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(host); got == nil || got.Provisioned || got.Platform {
		t.Fatalf("control setup: route = %+v; want neither Provisioned nor Platform", got)
	}
	last = nil
	if err := edgesFileWriteClaims(context.Background(), store, reg, ident, "192.0.2.11", &last, true, nil, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	body, _, err = store.Get(context.Background(), edgesFileKey(ident.Box))
	if err != nil {
		t.Fatal(err)
	}
	f = edgesFile{}
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	if h, ok := f.Hosts[host]; !ok || h.Platform {
		t.Fatalf("control: %s = %+v (published %v); want published without the mark", host, h, ok)
	}
}

// TestMemberEdgesFileLeavesCustomNamesUnmarked (#1091, branch review): no
// DNS stamper runs on a member (domainsLoopArms), so its route rows never
// read "pointing". Before the member carried the apps domain, its file left
// every name unmarked, which readers take as pointing. Carrying the domain
// must not turn a custom name into a permanent dns_pointing:false (which
// would drop it from every reader's served set and the issuer's cert warm);
// custom names on members stay as they were (#1894). A fixed box with the
// same row still publishes its own verdict.
func TestMemberEdgesFileLeavesCustomNamesUnmarked(t *testing.T) {
	const custom = "shop.custom.example"
	env := map[string]string{
		hostenv.BoxReference:   hostenv.GroupReference,
		"CARLOS_POOLS":         "ha",
		"PLATFORM_APPS_DOMAIN": "apps.example.test",
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	getenv := func(k string) string { return env[k] }
	shared, inbound, named := edgesFileEligibility(getenv)
	member := edgesFile{Box: "g-cccccccccccccccccccc", BoxID: "g-cccccccccccccccccccc",
		ServesSharedPool: shared, AcceptsInbound: inbound, NamedPools: named,
		ServedPools: edgesFileServedPools(provisionTickConfig(getenv)),
		RoleSource:  &groupRoleSource{rolePublication{role: boxroles.Serve, admitted: true}}}
	fixed := member
	fixed.Box, fixed.BoxID, fixed.RoleSource = "i-0fixed", "i-0fixed", nil

	for _, c := range []struct {
		name  string
		ident edgesFile
		want  *bool
	}{
		{"member", member, nil},
		{"fixed box", fixed, new(bool)},
	} {
		t.Run(c.name, func(t *testing.T) {
			store, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
			if err := reg.Upsert(registry.Route{Host: custom, Kind: "instance", Socket: "/run/carlos/c.sock", Status: "ready",
				Account: domains.Sqid(3), App: "c", Pool: "ha", HA: true, Hibernate: true}); err != nil {
				t.Fatal(err)
			}
			var last []byte
			if err := edgesFileWriteClaims(context.Background(), store, reg, c.ident, "192.0.2.12", &last, true, nil, true, nil, nil); err != nil {
				t.Fatal(err)
			}
			body, _, err := store.Get(context.Background(), edgesFileKey(c.ident.Box))
			if err != nil {
				t.Fatal(err)
			}
			var f edgesFile
			if err := json.Unmarshal(body, &f); err != nil {
				t.Fatal(err)
			}
			h, ok := f.Hosts[custom]
			if !ok {
				t.Fatalf("%s not published:\n%s", custom, body)
			}
			switch {
			case c.want == nil && h.DNSPointing != nil:
				t.Fatalf("dns_pointing = %v; want no mark on a member", *h.DNSPointing)
			case c.want != nil && (h.DNSPointing == nil || *h.DNSPointing != *c.want):
				t.Fatalf("dns_pointing = %v; want %v", h.DNSPointing, *c.want)
			}
		})
	}
}
