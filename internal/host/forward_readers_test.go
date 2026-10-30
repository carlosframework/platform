package host

// Fleet public routes, Task 7 (spec §4.15): every host-side reader that must
// ignore a forward row does. Root egress (boxWhollyNested) skips an inert
// forward row, refuses one that is not inert, and still refuses every kind
// it does not know; retention and the expired-canary count skip a forward
// row (no bucket read for its app); and the root and agent selectors of
// §4.15 never admit an inert one.
//
// Accounts: fpOwner (domains.Sqid(7), "bah"), as in edgesfile_forward_test.go.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/ops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	frForward = "shop.bah.example.com"
	frNested  = "blog.bah.example.com"
)

// noUnitAsAgent is the unit reader for rows that name no unit the agent
// runs: every unit runs as someone else.
func noUnitAsAgent(string) (bool, error) { return false, nil }

// frEgressBox is a registry in its own data dir holding one nested managed
// instance (blog) and an inert forward row (shop), written by their own
// writers (Upsert, PutForward).
func frEgressBox(t *testing.T) (*registry.Registry, string) {
	t.Helper()
	reg, dd := egressRegistry(t)
	blog := nestedRow(dd, frNested)
	blog.App, blog.Account = "blog", fpOwner
	upsertRows(t, reg, blog)
	fpPutForward(t, reg, fpForward(frForward, "home", fpOwner))
	return reg, dd
}

// frRootRows is what root reads: the registry listed read-only, the
// production reader of registryEgressSource.
func frRootRows(t *testing.T, reg *registry.Registry) []registry.Route {
	t.Helper()
	rows, err := listRegistryReadOnly(reg.Path())
	if err != nil {
		t.Fatalf("listRegistryReadOnly: %v", err)
	}
	return rows
}

// TestEgressNestedWithAnInertForwardRow: an inert forward row runs no local
// process, so a box whose only other row is nested stays wholly nested. The
// skip is the forward row's own: beside a flat row, a sidecar or a kind this
// check does not know, the box is still refused and the reason names that
// other row.
func TestEgressNestedWithAnInertForwardRow(t *testing.T) {
	reg, dd := frEgressBox(t)
	rows := frRootRows(t, reg)
	var fw registry.Route
	for _, rt := range rows {
		if rt.Host == frForward {
			fw = rt
		}
	}
	if !fw.InertForward() {
		t.Fatalf("fixture: the forward row read back is not inert: %+v", fw)
	}
	if ok, reason := boxWhollyNested(rows, dd, noUnitAsAgent); !ok {
		t.Fatalf("a nested row and an inert forward row: boxWhollyNested = false (%q), want true", reason)
	}

	sidecar := registry.Route{Host: "worker.bah.example.com", Kind: "sidecar", App: "blog"}
	unknown := registry.Route{Host: "new.bah.example.com", Kind: "frobnicate"}
	for _, tc := range []struct {
		name   string
		extra  registry.Route
		reason string
	}{
		{"a flat row", flatRow(dd, "old.bah.example.com"), "old.bah.example.com is flat"},
		{"a sidecar member", sidecar, "worker.bah.example.com is a sidecar member"},
		{"an unknown kind", unknown, `new.bah.example.com is a "frobnicate" row, which this check does not know`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := boxWhollyNested(append(append([]registry.Route{}, rows...), tc.extra), dd, noUnitAsAgent)
			if ok {
				t.Fatalf("boxWhollyNested passed beside %s", tc.name)
			}
			if !strings.Contains(reason, tc.reason) {
				t.Fatalf("reason %q, want it to hold %q", reason, tc.reason)
			}
		})
	}
	// A "frobnicate" row alone is refused as it was before forward rows.
	if ok, reason := boxWhollyNested([]registry.Route{unknown}, dd, noUnitAsAgent); ok || !strings.Contains(reason, "new.bah.example.com") {
		t.Fatalf("a frobnicate row alone: boxWhollyNested = %v (%q), want false naming its host", ok, reason)
	}
}

// TestEgressRefusesEachNonInertForwardRow: for every forbidden column, the
// same box with the forward row's column corrupted by raw SQL (persisted and
// read back) is not wholly nested, and the reason names the forward host. A
// corrupt backing is refused by the backing check that runs before the kind
// switch; every other column by the forward case's own reason.
func TestEgressRefusesEachNonInertForwardRow(t *testing.T) {
	if len(registry.ForwardForbidden) == 0 {
		t.Fatal("ForwardForbidden is empty")
	}
	for _, c := range registry.ForwardForbidden {
		t.Run(c.Column, func(t *testing.T) {
			reg, dd := frEgressBox(t)
			if ok, reason := boxWhollyNested(frRootRows(t, reg), dd, noUnitAsAgent); !ok {
				t.Fatalf("before the corruption: boxWhollyNested = false (%q)", reason)
			}
			corruptRow(t, reg.Path(), frForward, c)
			ok, reason := boxWhollyNested(frRootRows(t, reg), dd, noUnitAsAgent)
			if ok {
				t.Fatalf("%s corrupted: boxWhollyNested = true", c.Column)
			}
			want := frForward + " is a forward row with a local backend"
			if c.Column == "backing" {
				want = frForward + ` has backing "x"`
			}
			if !strings.HasPrefix(reason, want) {
				t.Fatalf("%s corrupted: reason %q, want %q", c.Column, reason, want)
			}
		})
	}
}

// frStore is a DirStore that records every key read and deleted.
type frStore struct {
	*release.DirStore
	mu      sync.Mutex
	gets    []string
	deletes []string
}

func (s *frStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets = append(s.gets, key)
	s.mu.Unlock()
	return s.DirStore.Get(ctx, key)
}

func (s *frStore) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	s.deletes = append(s.deletes, key)
	s.mu.Unlock()
	return s.DirStore.Delete(ctx, key)
}

func (s *frStore) seen(keys []string, want func(string) bool) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, k := range keys {
		if want(k) {
			out = append(out, k)
		}
	}
	return out
}

// TestRetentionIgnoresForwardRows: the hub's forward row for shop brings
// shop into no retention pass (spec §4.15 rev 2): shop's record is never
// read and none of its versions is deleted. In the same pass blog, an
// instance row with the same record and versions, has its two oldest
// pruned. The record keeps 20, release.KeepFloor (the brief's keep 1 is
// below the floor and refused); 22 versions leave two eligible.
func TestRetentionIgnoresForwardRows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ds := release.NewDirStore(dir)
	now := time.Now()
	base := now.Add(-30 * 24 * time.Hour)
	vname := func(i int) string { return "v" + string(rune('0'+i/10)) + string(rune('0'+i%10)) }
	for _, app := range []string{"shop", "blog"} {
		for i := 1; i <= 22; i++ {
			stampKey(t, ds, dir, release.ManifestKey(fpOwner, app, vname(i)), base.Add(time.Duration(i)*time.Hour))
		}
		if err := release.SetRetention(ctx, ds, fpOwner, app, release.KeepFloor, "test", now); err != nil {
			t.Fatal(err)
		}
	}
	_, pub := retentionKeys(t)
	reg := testRegistry(t)
	fpPutForward(t, reg, fpForward(frForward, "home", fpOwner))
	upsertRows(t, reg, registry.Route{Host: frNested, Kind: "instance", App: "blog", Account: fpOwner,
		Version: "v22", Status: "ready"})

	s := &frStore{DirStore: ds}
	if err := retentionPass(ctx, s, &boxReports{status: release.NewDirStore(t.TempDir())}, pub, reg); err != nil {
		t.Fatal(err)
	}

	if got := s.seen(s.gets, func(k string) bool { return k == release.RetentionKey(fpOwner, "shop") }); len(got) != 0 {
		t.Errorf("shop's retention record was read %d times, want 0", len(got))
	}
	shopPrefix := release.AppPrefix(fpOwner, "shop")
	if got := s.seen(s.deletes, func(k string) bool { return strings.HasPrefix(k, shopPrefix) }); len(got) != 0 {
		t.Errorf("retention deleted under shop: %v", got)
	}
	for i := 1; i <= 22; i++ {
		if _, _, err := ds.Get(ctx, release.ManifestKey(fpOwner, "shop", vname(i))); err != nil {
			t.Errorf("shop %s pruned: %v", vname(i), err)
		}
	}
	// The positive control, same pass: blog's record was read and its two
	// oldest are gone.
	if got := s.seen(s.gets, func(k string) bool { return k == release.RetentionKey(fpOwner, "blog") }); len(got) == 0 {
		t.Error("blog's retention record was never read")
	}
	for _, gone := range []string{"v01", "v02"} {
		if _, _, err := ds.Get(ctx, release.ManifestKey(fpOwner, "blog", gone)); err == nil {
			t.Errorf("blog %s still present, want pruned", gone)
		}
	}
	for _, kept := range []string{"v03", "v22"} {
		if _, _, err := ds.Get(ctx, release.ManifestKey(fpOwner, "blog", kept)); err != nil {
			t.Errorf("blog %s pruned, want kept: %v", kept, err)
		}
	}
}

// TestExpiredCanariesIgnoreForwardRows: a forward row on canary/x keeps its
// Channel for display only, so the count skips it and reads no pointer for
// shop. The positive control in the same call: blog's instance row on its
// own expired canary/x is read and counted, so the answer is 1.
func TestExpiredCanariesIgnoreForwardRows(t *testing.T) {
	ctx := context.Background()
	ds := release.NewDirStore(t.TempDir())
	priv, pub := testCanaryKeys(t)
	expired := time.Now().Add(-(release.CanaryTTL + 24*time.Hour))
	writeBackdatedPointer(t, ds, priv, fpOwner, "shop", "canary/x", "v1", expired)
	writeBackdatedPointer(t, ds, priv, fpOwner, "blog", "canary/x", "v1", expired)

	reg := testRegistry(t)
	fw := fpForward(frForward, "home", fpOwner)
	fw.Channel = "canary/x"
	fpPutForward(t, reg, fw)
	upsertRows(t, reg, registry.Route{Host: frNested, Kind: "instance", App: "blog", Account: fpOwner,
		Channel: "canary/x", Status: "ready"})
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}

	s := &countingStore{Store: ds}
	got := countExpiredCanaries(ctx, routes, s, pub, time.Now())
	if got == nil {
		t.Fatal("count = nil (unknown), want 1 (blog only)")
	}
	if *got != 1 {
		t.Errorf("count = %d, want 1 (blog only)", *got)
	}
	shopPrefix := release.AppPrefix(fpOwner, "shop")
	for k, n := range s.gets {
		if strings.HasPrefix(k, shopPrefix) {
			t.Errorf("read %s %d times for a forward row", k, n)
		}
	}
	if s.gets[release.ChannelKey(fpOwner, "blog", "canary/x")] != 1 {
		t.Errorf("blog's pointer reads = %d, want 1", s.gets[release.ChannelKey(fpOwner, "blog", "canary/x")])
	}
}

// TestReadersIgnoreInertForwardRows: the §4.15 selectors that pass with no
// code change, pinned (preflight 3.4: each case is shown failing by a
// one-line mutation in the report). Each is asked about an inert forward row
// as root and the agent read it: from the registry, after PutForward.
func TestReadersIgnoreInertForwardRows(t *testing.T) {
	reg, dd := frEgressBox(t)
	var fw registry.Route
	for _, rt := range frRootRows(t, reg) {
		if rt.Host == frForward {
			fw = rt
		}
	}
	if !fw.InertForward() {
		t.Fatalf("fixture: the forward row read back is not inert: %+v", fw)
	}

	for _, tc := range []struct {
		name string
		got  bool
	}{
		{"release.Adoptable", release.Adoptable(fw)},
		{"release.SidecarAdoptable", release.SidecarAdoptable(fw)},
		{"release.CapabilityRoute", release.CapabilityRoute(fw)},
		{"restartEligible", restartEligible(fw)},
		{"keepsBuildState, claims off", keepsBuildState(fw, false)},
		{"keepsBuildState, claims on", keepsBuildState(fw, true)},
		{"activator.ActivatorManaged", activator.ActivatorManaged(fw)},
	} {
		if tc.got {
			t.Errorf("%s admits an inert forward row", tc.name)
		}
	}

	// ops.FleetDBs: a database file at the forward host's default path is
	// claimed by no row, so it is not replicated.
	planted := provision.DefaultDBPath(dd, frForward)
	if err := os.WriteFile(planted, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbs, err := ops.FleetDBs(reg, dd)
	if err != nil {
		t.Fatalf("FleetDBs: %v", err)
	}
	for _, p := range dbs {
		if filepath.Clean(p) == filepath.Clean(planted) {
			t.Errorf("FleetDBs replicates %s for the forward row", p)
		}
	}

	// The staged-version sweep: the forward row pins nothing and does not
	// stop the sweep, so a staged build nothing else names is removed.
	opt := t.TempDir()
	stageSweepVersion(t, opt, fpOwner, "v1", "shop", 48*time.Hour)
	sweepStagedVersions(fakeLister{routes: []registry.Route{fw}}, opt, noGenerations(t), 6*time.Hour, time.Now())
	if staged(t, opt, "v1") {
		t.Error("staged-version sweep: v1 survived with only an inert forward row on the box")
	}
}
