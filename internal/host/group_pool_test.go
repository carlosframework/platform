package host

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestGroupPoolIsolation(t *testing.T) {
	t.Setenv("CARLOS_REGION_HA", "1")
	store := release.NewDirStore(t.TempDir())
	acct := domains.Sqid(2)
	body, _ := json.Marshal(map[string]any{"id": 2, "sqid": acct, "name": "fixture", "created_at": time.Now()})
	if _, err := store.Put(t.Context(), "accounts/"+acct+"/account.json", body, ""); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(t.Context(), store, acct, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	records := []provision.Record{}
	for i, pool := range []string{"", "hapair"} {
		r := provision.Record{Schema: 1, Host: fmt.Sprintf("host%d.example.com", i), Slug: fmt.Sprintf("host%d", i), Account: acct, App: "shop", Channel: "stable", Pool: pool, Region: "ie", HA: true, Incarnation: 1, CreatedAt: time.Now()}
		if err := provision.CreateRecord(t.Context(), store, r); err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
	}
	regs := map[string]*registry.Registry{}
	peers := []struct {
		name  string
		pools []string
	}{{"shared", []string{""}}, {"hapair", []string{"hapair"}}, {"combined", []string{"", "hapair"}}}
	for _, peer := range peers {
		reg := edgesTestRegistry(t)
		t.Run(peer.name, func(t *testing.T) {
			configured := append([]string(nil), peer.pools...)
			for i, pool := range configured {
				if pool == "" {
					configured[i] = "@shared"
				}
			}
			t.Setenv("CARLOS_POOLS", strings.Join(configured, ","))
			regs[peer.name] = reg
			if err := provision.Reconcile(t.Context(), store, reg, provision.ReconcileConfig{Region: "ie", Pools: peer.pools, DataDir: t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			for _, r := range records {
				want := peer.name == "combined" || (peer.name == "shared") == (r.Pool == "")
				row, err := reg.Get(r.Host)
				if err != nil {
					t.Fatal(err)
				}
				if (row != nil) != want {
					t.Fatalf("reconcile %s/%q row=%v", peer.name, r.Pool, row)
				}
				if got := CanAdopt(provision.DepartureHost{Host: r.Host, Kind: "instance", HA: true, Lifetime: "life", Placement: "ie", Pool: r.Pool}, LocalPolicy{Scope: hadeparture.Scope{Placement: "ie"}, Pools: peer.pools}); got != want {
					t.Fatalf("CanAdopt %s/%q=%v", peer.name, r.Pool, got)
				}
			}
			var last []byte
			yes, no := true, false

			ident := edgesFile{ServedPools: (provision.ReconcileConfig{Pools: peer.pools}).ServedPools(), Box: peer.name, Region: "eu-west-1", Placement: "ie", DataBucket: "data", SecretsKeyFP: "shared", HibernationConfigured: true, Capabilities: []string{capRegionHA1}, BoxRole: "serve", Admitted: &yes, Drained: &no, Headroom: &edgeHeadroom{MemFreeMiB: 300, MemTotalMiB: 1000, DiskFreeMiB: 300, DiskTotalMiB: 1000}}
			if err := edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, true); err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := store.Put(t.Context(), "control/edge-mesh-key", []byte(strings.Repeat("a", 64)), ""); err != nil {
		t.Fatal(err)
	}
	// A combined reader must see both pools without letting one pool's peers
	// become candidates for the other. The fold uses real published records.
	reg := regs["combined"]
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	edge.WithBoxLabel("combined")(e)
	e.EnableStatic(store, ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey), t.TempDir())
	m := coldEdgeHomeMap(e)
	if m == nil {
		t.Fatal("map not armed")
	}
	if err := coldHomeRefresh(m, t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		row, err := reg.Get(r.Host)
		if err != nil || row == nil {
			t.Fatal(row, err)
		}
		snap := coldHomeSnapshot(m, *row, time.Now())
		names := map[string]bool{}
		for _, c := range snap.Serving {
			names[c.BoxID] = true
		}
		want := "shared"
		if r.Pool != "" {
			want = "hapair"
		}
		if !snap.Usable || len(names) != 2 || !names["combined"] || !names[want] {
			t.Fatalf("wakeSnapshot %q: %+v", r.Pool, snap)
		}
	}
}
