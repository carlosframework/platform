package edge

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// Fleet public routes, Task 6 (spec §4.4): a separate issuer, an edge with no
// local rows that reads the hub's edges file, may order a certificate for
// every name the hub serves for a forward row and for none of a refused
// row's. The file is the one internal/host's TestEdgesFileForwardGolden
// writes (the writer's own output, checked in), so this test reads exactly
// what the hub publishes.
func TestSeparateIssuerAdmitsOnlyPublishedForwardNames(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "edges-forward-hub.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := release.NewDirStore(t.TempDir())
	if _, err := s.Put(context.Background(), "control/edges/hub.json", golden, ""); err != nil {
		t.Fatal(err)
	}
	issuer, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(issuer.probers.Stop)
	m := newHomeMap(s, "issuer")
	refreshHomeMap(t, m)
	issuer.homes.Store(m)

	for _, h := range []string{"shop.bah.example.com", "tickets.example.com", "shop.bah-custom.example.com"} {
		if issuer.Allowed(h) {
			t.Fatalf("%s is in the issuer's own table; the test needs an edge with no local rows", h)
		}
		if !issuer.deploymentHost(h) {
			t.Errorf("%s: the issuer refuses a name the hub publishes", h)
		}
	}
	for _, h := range []string{"shop.baj.example.com", "store.example.com", "shop.baj-custom.example.com",
		"baj-certonly.example.com", "hand.baj.example.com", "apex.baj.example.com"} {
		if issuer.deploymentHost(h) {
			t.Errorf("%s: the issuer admits a refused forward row's name", h)
		}
	}

	// Wildcard certificates go by another door: the home map's
	// WildcardParents, unioned into the issuer's delegated set (wildcard.go,
	// the delegated source), from which the wildcard manager orders by
	// DNS-01. A parent derived from a refused claim, directly (the catch-all
	// and the certificate-only claim of the refused forward row) or through
	// the platform alias of a refused row, is in neither; the eligible row's
	// parents and the parents no refused claim derives are.
	local, err := issuer.reg.ListWildcardDomains()
	if err != nil || len(local) != 0 {
		t.Fatalf("the issuer's own wildcard rows = %v, %v; want none", local, err)
	}
	parents := m.WildcardParents()
	delegated := unionDelegated(nil, parents, "acme-delegation.example.com")
	for _, set := range []struct {
		name string
		got  []string
	}{{"WildcardParents", parents}, {"delegated", delegated}} {
		for _, p := range []string{"bah-wild.example.com", "bah-certonly.example.com", "bah-certs.example.com", "bah-regional.example.com"} {
			if !slices.Contains(set.got, p) {
				t.Errorf("%s %v lacks %s", set.name, set.got, p)
			}
		}
		for _, p := range []string{"baj-wild.example.com", "baj-certonly.example.com", "baj-apex.example.com"} {
			if slices.Contains(set.got, p) {
				t.Errorf("%s %v holds %s, a refused claim's parent", set.name, set.got, p)
			}
		}
	}
}
