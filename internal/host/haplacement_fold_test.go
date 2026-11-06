package host

import (
	"context"
	"crypto/ed25519"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// These test-only declarations call the production map's private constructor
// and methods. No parser, projection, fold, forwarder or chooser is substituted.
// Keeping them here avoids adding a production API solely for a host witness.
//
//go:linkname coldEdgeHomeMap github.com/carlosframework/platform/internal/edge.(*Edge).newHomeMap
func coldEdgeHomeMap(*edge.Edge) unsafe.Pointer

//go:linkname coldHomeRefresh github.com/carlosframework/platform/internal/edge.(*homeMap).Refresh
func coldHomeRefresh(unsafe.Pointer, context.Context) error

//go:linkname coldHomeSnapshot github.com/carlosframework/platform/internal/edge.(*homeMap).wakeSnapshot
func coldHomeSnapshot(unsafe.Pointer, registry.Route, time.Time) boxchoice.WakeSnapshot

func testColdPlacementFoldBudget(t *testing.T) {
	fixture := locktest.NewLockFixture(t)
	t.Setenv("CARLOS_REGION_HA", "1")
	store, err := release.NewS3StoreIn(t.Context(), fixture.Bucket, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	reg, _, svc, _ := wakeFixture(t, coldPlacementHost, time.Hour, nil)
	for _, ref := range []string{"leo", "sophie"} {
		var last []byte
		ident := edgesFile{ServedPools: (provision.ReconcileConfig{}).ServedPools(), Box: ref, Region: "eu-west-1", Placement: "ie", DataBucket: fixture.Bucket, SecretsKeyFP: "shared", HibernationConfigured: true, Capabilities: []string{capRegionHA1}, Headroom: &edgeHeadroom{MemFreeMiB: 300, MemTotalMiB: 1000, DiskFreeMiB: 300, DiskTotalMiB: 1000}}
		if err := edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Put(t.Context(), "control/edge-mesh-key", []byte(strings.Repeat("a", 64)), ""); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, svc)
	if err != nil {
		t.Fatal(err)
	}
	edge.WithBoxLabel("leo")(e)
	e.EnableStatic(store, ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey), t.TempDir())
	m := coldEdgeHomeMap(e)
	if m == nil {
		t.Fatal("production map not armed")
	}
	before := len(fixture.Requests())
	if err := coldHomeRefresh(m, t.Context()); err != nil {
		t.Fatal(err)
	}
	requests := fixture.Requests()[before:]
	edgeGets, lists, keyGets := 0, 0, 0
	for _, r := range requests {
		switch {
		case strings.HasPrefix(r, "GET control/edges/"):
			edgeGets++
		case strings.HasPrefix(r, "LIST control/edges/"):
			lists++
		case strings.HasPrefix(r, "GET control/edge-mesh-key"):
			keyGets++
		default:
			t.Fatalf("unexpected fold call: %s", r)
		}
	}
	if edgeGets != 2 || lists != 1 || keyGets != 2 {
		t.Fatalf("full B=2 fold: %v", requests)
	}
	rt, err := reg.Get(coldPlacementHost)
	if err != nil || rt == nil {
		t.Fatal(rt, err)
	}
	before = len(fixture.Requests())
	snapshot := coldHomeSnapshot(m, *rt, time.Now())
	_ = svc.AwakeApps()
	if !snapshot.Enabled || !snapshot.Usable || len(snapshot.Serving) != 2 {
		t.Fatalf("actual projection not usable: %+v", snapshot)
	}
	if got := fixture.Requests()[before:]; len(got) != 0 {
		t.Fatalf("projection read storage: %v", got)
	}
}
