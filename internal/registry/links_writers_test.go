package registry

import (
	"reflect"
	"slices"
	"testing"
)

// The three writers of link-placed forward rows (PutLinkChannel's prune,
// RevokeLinkChannel, DeleteLinkForward) delete forward rows by design, so
// TestRouteWriterInventoryIsComplete holds them only to kind = 'forward' and
// a region bound to their own link. These tests hold the rest: run against
// link L1, a writer changes exactly the L1 rows it means to, and every other
// row (another link's of the same account or another, a fleet row, an
// ordinary row, even one whose region column reads "link/<L1>") reads back
// byte-identical through Get.

// testLinkC is a third link, owned by another account than testLinkA's.
const testLinkC = "c0ffee000001"

const (
	hostL1Shop  = "shop.acct1.apps.example.com"
	hostL1Blog  = "blog.acct1.apps.example.com"
	hostL2      = "docs.acct1.apps.example.com"
	hostL3      = "shop.acct2.apps.example.com"
	hostFleet   = "shop.example.com"
	hostPlain   = "blog.example.com"
	hostPlaced  = "api.example.com"
	hostL1Acct2 = "api.acct2.apps.example.com"
)

// newLinkWriterRegistry holds link L1 (testLinkA, acct1) with two forward
// rows; link L2 (testLinkB) of the same account with one; link L3
// (testLinkC, acct2) with one; a fleet forward row of acct1; an ordinary
// row; and an ordinary row whose region column carries L1's placement.
func newLinkWriterRegistry(t *testing.T) *Registry {
	t.Helper()
	reg := openTestRegistry(t)
	putLink(t, reg, activeLink(testLinkA, "acct1", 1))
	putLink(t, reg, activeLink(testLinkB, "acct1", 1))
	l3 := activeLink(testLinkC, "acct2", 1)
	l3.TokenHash = testHash('b')
	putLink(t, reg, l3)
	for _, rt := range []Route{
		linkForward(hostL1Shop, "acct1", testLinkA),
		linkForward(hostL1Blog, "acct1", testLinkA),
		linkForward(hostL2, "acct1", testLinkB),
		linkForward(hostL3, "acct2", testLinkC),
	} {
		if err := reg.PutForward(rt); err != nil {
			t.Fatalf("PutForward(%s) = %v", rt.Host, err)
		}
	}
	fleet := validForward(hostFleet, "home")
	fleet.Account = "acct1"
	if err := reg.PutForward(fleet); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []Route{
		{Host: hostPlain, Kind: "instance", App: "blog", Account: "acct1", Socket: "/s/blog"},
		{Host: hostPlaced, Kind: "instance", App: "shop", Account: "acct1", Socket: "/s/shop", Region: LinkPlacementPrefix + testLinkA},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert(%s) = %v", rt.Host, err)
		}
	}
	if got, err := reg.Get(hostPlaced); err != nil || got == nil || got.Region != LinkPlacementPrefix+testLinkA || got.IsForward() {
		t.Fatalf("fixture: ordinary row on L1's region = %+v, %v", got, err)
	}
	return reg
}

// routeSnapshot is every row's Get, keyed by host.
func routeSnapshot(t *testing.T, reg *Registry) map[string]*Route {
	t.Helper()
	all, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*Route{}
	for _, rt := range all {
		got, err := reg.Get(rt.Host)
		if err != nil {
			t.Fatal(err)
		}
		out[rt.Host] = got
	}
	return out
}

// assertOnlyChanged fails unless the hosts whose Get differs between
// before and reg now (added, deleted or changed) are exactly want, and
// every other host is byte-identical.
func assertOnlyChanged(t *testing.T, step string, before map[string]*Route, reg *Registry, want ...string) map[string]*Route {
	t.Helper()
	after := routeSnapshot(t, reg)
	var changed []string
	for h, b := range before {
		if !reflect.DeepEqual(b, after[h]) {
			changed = append(changed, h)
		}
	}
	for h := range after {
		if _, ok := before[h]; !ok {
			changed = append(changed, h)
		}
	}
	slices.Sort(changed)
	slices.Sort(want)
	if !slices.Equal(changed, want) {
		t.Errorf("%s: changed rows %v; want exactly %v", step, changed, want)
		for _, h := range changed {
			t.Logf("  %s: before %+v\n  after %+v", h, before[h], after[h])
		}
	}
	return after
}

func assertGone(t *testing.T, reg *Registry, hosts ...string) {
	t.Helper()
	for _, h := range hosts {
		if got, err := reg.Get(h); err != nil || got != nil {
			t.Errorf("%s still present: %+v, %v", h, got, err)
		}
	}
}

func TestPutLinkChannelPrunesOnlyItsLink(t *testing.T) {
	reg := newLinkWriterRegistry(t)
	snap := routeSnapshot(t, reg)
	if len(snap) != 7 {
		t.Fatalf("fixture holds %d rows; want 7", len(snap))
	}

	// A token rotation keeps the account: nothing is pruned.
	rotated := activeLink(testLinkA, "acct1", 2)
	rotated.TokenHash = testHash('c')
	putLink(t, reg, rotated)
	snap = assertOnlyChanged(t, "rotation", snap, reg)

	// A stale write does not apply and prunes nothing.
	if applied, err := reg.PutLinkChannel(activeLink(testLinkA, "acct2", 1)); err != nil || applied {
		t.Fatalf("stale write = %v, %v; want not applied", applied, err)
	}
	snap = assertOnlyChanged(t, "stale write", snap, reg)

	// L1 moves to acct2: its acct1 rows go; L2's acct1 row, L3's acct2 row,
	// the acct1 fleet row and both ordinary rows stay.
	putLink(t, reg, activeLink(testLinkA, "acct2", 3))
	snap = assertOnlyChanged(t, "account change", snap, reg, hostL1Shop, hostL1Blog)
	assertGone(t, reg, hostL1Shop, hostL1Blog)

	// An acct2 row on L1, then a write that revokes L1: only that row goes.
	if err := reg.PutForward(linkForward(hostL1Acct2, "acct2", testLinkA)); err != nil {
		t.Fatal(err)
	}
	snap = routeSnapshot(t, reg)
	revoked := activeLink(testLinkA, "acct2", 4)
	revoked.Status = "revoked"
	putLink(t, reg, revoked)
	assertOnlyChanged(t, "revoking write", snap, reg, hostL1Acct2)
	assertGone(t, reg, hostL1Acct2)
}

func TestRevokeLinkChannelDeletesOnlyItsLink(t *testing.T) {
	reg := newLinkWriterRegistry(t)
	snap := routeSnapshot(t, reg)

	// A link ID with no channel and no rows: recorded revoked, no row moves.
	if _, err := reg.RevokeLinkChannel("dddddddddddd"); err != nil {
		t.Fatal(err)
	}
	snap = assertOnlyChanged(t, "revoke an unknown link", snap, reg)

	if revoked, err := reg.RevokeLinkChannel(testLinkA); err != nil || !revoked {
		t.Fatalf("RevokeLinkChannel(L1) = %v, %v", revoked, err)
	}
	snap = assertOnlyChanged(t, "revoke L1", snap, reg, hostL1Shop, hostL1Blog)
	assertGone(t, reg, hostL1Shop, hostL1Blog)

	if revoked, err := reg.RevokeLinkChannel(testLinkA); err != nil || revoked {
		t.Fatalf("second RevokeLinkChannel(L1) = %v, %v; want false", revoked, err)
	}
	assertOnlyChanged(t, "revoke L1 again", snap, reg)
}

func TestDeleteLinkForwardDeletesOnlyItsRow(t *testing.T) {
	reg := newLinkWriterRegistry(t)
	snap := routeSnapshot(t, reg)

	// Against L1, no host that is not one of L1's forward rows is deleted:
	// another link's row, a fleet row, an ordinary row (one of them on L1's
	// region), an absent host.
	for _, h := range []string{hostL2, hostL3, hostFleet, hostPlain, hostPlaced, "absent.example.com"} {
		if deleted, err := reg.DeleteLinkForward(h, testLinkA); err != nil || deleted {
			t.Errorf("DeleteLinkForward(%s, L1) = %v, %v; want false", h, deleted, err)
		}
		snap = assertOnlyChanged(t, "DeleteLinkForward("+h+", L1)", snap, reg)
	}
	// Nor is one of L1's rows deleted against another link.
	if deleted, err := reg.DeleteLinkForward(hostL1Shop, testLinkB); err != nil || deleted {
		t.Errorf("DeleteLinkForward(L1 row, L2) = %v, %v; want false", deleted, err)
	}
	snap = assertOnlyChanged(t, "DeleteLinkForward(L1 row, L2)", snap, reg)

	// Its own row goes, and only that row: L1's other row stays.
	if deleted, err := reg.DeleteLinkForward(hostL1Shop, testLinkA); err != nil || !deleted {
		t.Fatalf("DeleteLinkForward(L1 row, L1) = %v, %v; want true", deleted, err)
	}
	assertOnlyChanged(t, "DeleteLinkForward(L1 row, L1)", snap, reg, hostL1Shop)
	assertGone(t, reg, hostL1Shop)
}
