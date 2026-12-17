package edge

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

// #1091 Task 3 (D3): the wildcard parents a region HA pool route needs, on
// the boxes that only see it in a member's edges file and on the member
// that holds it locally.

const haPoolApps = "apps.example.test"

// haPoolEdge is an edge on its own registry, wired as production wires it
// (newWildcardFromEnv: hosts = e.deploymentHosts, names from the registry's
// account_namespaces), with apps as PLATFORM_APPS_DOMAIN, no static
// parents and a DNS provider configured.
func haPoolEdge(t *testing.T, apps string) (*Edge, *registry.Registry) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	t.Setenv("CARLOS_WILDCARD_DOMAINS", "")
	t.Setenv("CARLOS_DEMO_DOMAIN", "")
	t.Setenv("PLATFORM_APPS_DOMAIN", apps)
	t.Setenv("CARLOS_DNS_PROVIDER", "route53")
	t.Setenv("CARLOS_ACME_DELEGATION_ZONE", "")
	t.Setenv("CARLOS_STEERING_ZONE_ID", "")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e, reg
}

// memberEdgesFile writes box's edges file as a region HA group member's
// publisher writes it (internal/host edgesFileWriteClaims, pinned by
// TestMemberEdgesFileMarksHAPoolRoutePlatform): admission-aware, the HA
// pool route a home entry with the platform-class mark, its owner and its
// lifetime pair.
func memberEdgesFile(t *testing.T, m *homeMap, box, eip, host, account string) {
	t.Helper()
	putJSON(t, m.s, "control/edges/"+box+".json", fmt.Sprintf(
		`{"v":1,"box":%q,"eip":%q,"box_role":"serve","admitted":true,"served_pools":["ha"],"hosts":{%q:{"role":"home","platform":true,"account":%q,"app":"a","incarnation":3,"serving_seq":1,"route_account":%q,"route_app":"a"}}}`,
		box, eip, host, account, account))
	refreshHomeMap(t, m)
}

func TestIssuerDerivesParentsForMemberOnlyHost(t *testing.T) {
	s := domains.Sqid(2)
	for _, tc := range []struct {
		name, label string
		file        bool
		want        []string
	}{
		{"member file", s, true, []string{s + "." + haPoolApps, "shopname." + haPoolApps}},
		{"no file", s, false, nil},
		// A label with digits outside the sqid alphabet names no account.
		{"not a sqid", "s1q2r3", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.label == s && !domains.ValidSqid(s) {
				t.Fatalf("test bug: %q is not a valid sqid", s)
			}
			if tc.label != s && domains.ValidSqid(tc.label) {
				t.Fatalf("test bug: %q is a valid sqid", tc.label)
			}
			e, reg := haPoolEdge(t, haPoolApps)
			// self is annie, a fixed box with no local routes; betty is the
			// member that alone homes the HA pool route.
			hm := newHomeMap(meshTestStore(t), "annie")
			e.homes.Store(hm)
			host := "a." + tc.label + "." + haPoolApps
			if tc.file {
				memberEdgesFile(t, hm, "betty", "192.0.2.11", host, tc.label)
			} else {
				refreshHomeMap(t, hm)
			}
			if got := e.currentHosts(); len(got) != 0 {
				t.Fatalf("test bug: local hosts %v; want none", got)
			}
			if err := reg.SetAccountNamespaces(map[string]string{"shopname": tc.label}); err != nil {
				t.Fatal(err)
			}
			w := newWildcardFromEnv(e, autocert.DirCache(t.TempDir()))
			if w == nil {
				t.Fatal("want a manager")
			}
			w.refresh()
			if got := w.currentParents(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parents = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestMemberDerivesParentFromLocalHAPoolRoute(t *testing.T) {
	s := domains.Sqid(2)
	host := "a." + s + "." + haPoolApps
	for _, tc := range []struct {
		name, apps string
		want       []string
		nilManager bool
	}{
		{"apps domain", haPoolApps, []string{s + "." + haPoolApps}, false},
		// #1091 pinned: before the rollout a member had no apps domain and
		// derived nothing from its own HA route; with no static parents it
		// has no manager at all.
		{"no apps domain", "", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, reg := haPoolEdge(t, tc.apps)
			if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/a.sock", Status: "ready",
				Account: s, App: "a", Pool: "ha", HA: true, Provisioned: true}); err != nil {
				t.Fatal(err)
			}
			if err := e.Reload(); err != nil {
				t.Fatal(err)
			}
			if e.homes.Load() != nil {
				t.Fatal("test bug: the edge has a home map")
			}
			if _, ok := e.lookupUpstream(host); !ok {
				t.Fatalf("test bug: %s is not served locally", host)
			}
			w := newWildcardFromEnv(e, autocert.DirCache(t.TempDir()))
			if tc.nilManager {
				// No apps domain and no static parents: no manager at all,
				// so nothing is derived from the route.
				if w != nil {
					t.Fatalf("no apps domain: got a manager with parents %v; want none", w.currentParents())
				}
				return
			}
			if w == nil {
				t.Fatal("want a manager")
			}
			w.refresh()
			if got := w.currentParents(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parents = %v; want %v", got, tc.want)
			}
		})
	}
}
