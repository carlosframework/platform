package provision_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The forward phase never mints a row the hub's edge would refuse (spec
// §4.3 and §4.4: the writer and the edge agree). Run through the exported
// pass, then asked of the edge's one refusal decision, edge.FleetArmVerdict,
// on the hub (hub and tunnels both armed). For each owner and fleet case
// the two agree both ways: a row is minted exactly when the edge would serve
// it; the phase's own extra refusals (a replica, a pool) only ever mint less.
func TestForwardPhaseMintsOnlyRowsTheHubEdgeServes(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	var accts []string
	for _, id := range []int64{7, 8} {
		sqid := domains.Sqid(id)
		body := fmt.Sprintf(`{"id":%d,"sqid":%q,"name":"Account %d","created_at":"2026-08-02T09:00:00Z"}`, id, sqid, id)
		if _, err := s.Put(ctx, "accounts/"+sqid+"/account.json", []byte(body), ""); err != nil {
			t.Fatal(err)
		}
		accts = append(accts, sqid)
	}
	bah, baj := accts[0], accts[1]
	if bah != "bah" || baj != "baj" {
		t.Fatalf("fixture: sqids %q %q, want bah and baj", bah, baj)
	}
	owners := map[string]string{"home": bah, "away": baj, "orphan": ""}

	type tc struct {
		acct, region, role, pool string
		ownerCase                bool // the edge's rule alone decides: agreement both ways
	}
	var cases []tc
	for _, acct := range []string{bah, baj} {
		for _, f := range []string{"home", "away", "orphan", "nowhere"} {
			cases = append(cases, tc{acct: acct, region: "fleet/" + f, ownerCase: true})
		}
	}
	cases = append(cases,
		tc{acct: bah, region: "fleet/home", role: "replica"},
		tc{acct: bah, region: "fleet/home", pool: "p1"})
	recs := map[string]tc{}
	for i, c := range cases {
		host := fmt.Sprintf("h%d.example.com", i)
		rec := provision.Record{Schema: 1, Host: host, Slug: fmt.Sprintf("h%d", i), App: "shop",
			Account: c.acct, Region: c.region, Role: c.role, Pool: c.pool, Channel: "stable", CreatedAt: time.Now()}
		if err := provision.CreateRecord(ctx, s, rec); err != nil {
			t.Fatalf("create %s: %v", host, err)
		}
		recs[host] = c
	}

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := provision.ReconcileConfig{Region: "uk", DataDir: "/data",
		FleetOwners: func() (map[string]string, error) { return owners, nil }}
	if err := provision.Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rows, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	minted := map[string]registry.Route{}
	for _, rt := range rows {
		if rt.IsForward() {
			minted[rt.Host] = rt
		}
	}
	verdict := edge.FleetArmVerdict(rows, edge.ForwardOwners{Fleets: owners}, true, true)
	for host, why := range verdict.Refused {
		if _, ok := minted[host]; ok {
			t.Errorf("the phase minted %s and the hub's edge refuses it: %s", host, why)
		}
	}
	served := 0
	for host, c := range recs {
		rt, isMinted := minted[host]
		if isMinted {
			served++
			if !rt.InertForward() {
				t.Errorf("%s: minted a row that is not inert: %+v", host, rt)
			}
		}
		if !c.ownerCase {
			if isMinted {
				t.Errorf("%s (role %q pool %q): minted", host, c.role, c.pool)
			}
			continue
		}
		// What the edge says of the row this record would give.
		would := registry.Route{Host: host, Kind: registry.KindForward, App: "shop", Account: c.acct,
			Region: c.region, Channel: "stable", Status: "ready", Provisioned: true}
		ok, why := edge.FleetServeEligible(would, true, edge.ForwardOwners{Fleets: owners})
		if ok != isMinted {
			t.Errorf("%s (account %s, %s): minted %v, the edge eligible %v (%s)", host, c.acct, c.region, isMinted, ok, why)
		}
	}
	if served != 2 || !strings.HasPrefix(minted["h0.example.com"].Region, "fleet/home") {
		t.Errorf("minted %d rows (%v), want 2: bah on home and baj on away", served, minted)
	}
}
