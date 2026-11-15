package host

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// #964 (a): a fleet box's startup HA ingress pass makes no records listing.
// Its region is a fleet placement, whose records HAIngressRoutesFromRecords
// never routes, so the scan could only list and read the account's records
// for nothing. The startup alias pass still runs. Where no projection exists
// the empty one is published; one a pass already published (a retired HA
// record's refusal marker) stands (Astra review, P2). A platform box still
// scans (the control, which also shows the counting store sees the scan).
func TestHAIngressStartupFleetBoxListsNoRecords(t *testing.T) {
	for _, c := range []struct {
		name, region string
		scans        bool
		marker       bool // a refusal marker published before startup
	}{
		{"fleet", "fleet/acme", false, false},
		{"fleet keeps a published marker", "fleet/acme", false, true},
		{"platform box", "ie", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CARLOS_REGION", c.region)
			t.Setenv("CARLOS_REGION_HA", "1")
			if armedRecordView.Load() != nil {
				t.Fatal("fixture: a record view is armed")
			}
			isolateHAIngress(t)
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reg.Close() })
			if c.marker {
				boxHAIngress.publish(map[string]registry.Route{"gone.example.com": {}}, nil)
			}
			live := newCICountingStore(t)
			opened := 0
			runHAIngressStartup(t.Context(), func(context.Context) (release.Store, error) {
				opened++
				return startupAliasStore{live}, nil
			}, newBoxJudge(claimsOffEnv), reg)

			records := 0
			for _, call := range live.got() {
				method, key, _ := strings.Cut(call, " ")
				if strings.HasPrefix(method, "List") && (strings.HasPrefix(key, "apps/") || strings.HasPrefix(key, "accounts/")) {
					records++
				}
			}
			if c.scans != (records > 0) {
				t.Fatalf("%d records listings, want scan=%v: %v", records, c.scans, live.got())
			}
			if opened == 0 {
				t.Fatal("the startup alias pass did not open the store")
			}
			r := boxHAIngress.routes.Load()
			if r == nil {
				t.Fatal("no projection published")
			}
			if rt, known := (*r)["gone.example.com"]; c.marker != known || rt.HA {
				t.Fatalf("projection %v: the published refusal marker kept=%v, want %v", *r, known, c.marker)
			}
			if !c.marker && len(*r) != 0 {
				t.Fatalf("projection %v, want empty", *r)
			}
		})
	}
}

// isolateHAIngress clears the box's HA ingress projection, alias claim cache
// and asset authority for one test and restores them after, as
// testHAIngressStartupForwards does.
func isolateHAIngress(t *testing.T) {
	t.Helper()
	oldRoutes, oldNames, oldAliases, oldEpoch := boxHAIngress.routes.Load(), boxHAIngress.regional.Load(), boxHAIngress.aliases.Load(), boxHAIngress.epoch
	oldAuthority := boxAssetAuthority
	boxHAIngress.routes.Store(nil)
	boxHAIngress.regional.Store(nil)
	boxHAIngress.aliases.Store(nil)
	boxHAIngress.epoch = 0
	aliasClaimCache.Reset()
	boxAssetAuthority = newAssetAuthority(nil)
	t.Cleanup(func() {
		boxHAIngress.routes.Store(oldRoutes)
		boxHAIngress.regional.Store(oldNames)
		boxHAIngress.aliases.Store(oldAliases)
		boxHAIngress.epoch = oldEpoch
		aliasClaimCache.Reset()
		boxAssetAuthority = oldAuthority
	})
}

// #964 (b): a fleet box's startup HA ingress refresh does not wait on
// reconcileMu, so a reconcile pass already in flight (or the first fast
// tick's) is never held behind it. A platform box still serializes with the
// instance pass: with reconcileMu held, its refresh waits out the attempt.
func TestHAIngressStartupFleetBoxDoesNotHoldReconcile(t *testing.T) {
	for _, c := range []struct {
		name, region string
		waits        bool
	}{
		{"fleet", "fleet/acme", false},
		{"platform box", "ie", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CARLOS_REGION", c.region)
			t.Setenv("CARLOS_REGION_HA", "1")
			isolateHAIngress(t)
			reconcileMu.Lock()
			defer reconcileMu.Unlock()
			opened := false
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			err := refreshHAIngressAtStart(ctx, func(context.Context) (release.Store, error) {
				opened = true
				return startupAliasStore{newCICountingStore(t)}, nil
			}, newBoxJudge(claimsOffEnv))
			if c.waits {
				if !errors.Is(err, context.DeadlineExceeded) || opened {
					t.Fatalf("platform box: err=%v opened=%v, want it to wait on reconcileMu", err, opened)
				}
				return
			}
			if err != nil || opened {
				t.Fatalf("fleet box: err=%v opened=%v, want an immediate return without the store", err, opened)
			}
			if r := boxHAIngress.routes.Load(); r == nil || len(*r) != 0 {
				t.Fatalf("fleet box: projection %v, want the empty one", r)
			}
		})
	}
}
