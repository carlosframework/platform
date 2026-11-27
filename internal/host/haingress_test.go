package host

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestHAIngressMetadataCannotGrantLocalAuthority(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		t.Run(map[bool]string{false: "index disabled", true: "indexed"}[indexed], func(t *testing.T) {
			disarmView(t)
			previous := boxHAIngress.routes.Load()
			boxHAIngress.routes.Store(nil)
			boxHAIngress.epoch = 0
			t.Cleanup(func() { boxHAIngress.routes.Store(previous); boxHAIngress.epoch = 0 })
			w := newCIWorld(t)
			t.Setenv("CARLOS_REGION", "")
			rec := provision.Record{Schema: 1, Host: "ha.example.com", Slug: "ha", Account: w.acct, App: "shop", Channel: "stable", Pool: "ha", HA: true, CreatedAt: time.Now()}
			if err := provision.CreateRecord(t.Context(), w.live, rec); err != nil {
				t.Fatal(err)
			}
			if indexed {
				armView(t, w.live)
			}
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reg.Close() })
			cfg := provision.ReconcileConfig{DataDir: t.TempDir()}
			if err := reconcileSerializedAuth(t.Context(), w.live, reg, cfg, nil, newAssetAuthority(nil)); err != nil {
				t.Fatal(err)
			}
			rt, ok := boxHAIngress.lookup(rec.Host)
			if !ok || !rt.HA || rt.Pool != "ha" || rt.Socket != "" || rt.DBPath != "" || rt.Provisioned {
				t.Fatalf("routing metadata: %+v %v", rt, ok)
			}
			row, err := reg.Get(rec.Host)
			if err != nil || row != nil {
				t.Fatalf("ineligible row minted: %+v %v", row, err)
			}
			// The instance and sidecar scans share the hold's one record
			// listing (fleet first reconcile Task 5, walkshare.go); the HA
			// ingress scan rides the instance scan and lists nothing more.
			if !indexed && (w.live.count("List", "apps/") != 1 || w.live.count("List", "accounts/") != 1) {
				t.Fatalf("expected the instance and sidecar scans' one shared listing only: %v", w.live.got())
			}
			w.live.setFailList("accounts/")
			_ = reconcileSerializedAuth(t.Context(), w.live, reg, cfg, nil, newAssetAuthority(nil))
			if indexed {
				// Force the existing backstop to observe the failed listing.
				recordViewBackstop(t.Context(), armedRecordView.Load(), &backstopFullDue)
			}
			rt, ok = boxHAIngress.lookup(rec.Host)
			if !ok || rt.HA {
				t.Fatalf("failed refresh retained usable evidence: %+v %v", rt, ok)
			}
			w.live.setFailList("")
			if err := w.live.Delete(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host)); err != nil {
				t.Fatal(err)
			}
			if indexed {
				recordViewBackstop(t.Context(), armedRecordView.Load(), &backstopFullDue)
			}
			if err := reconcileSerializedAuth(t.Context(), w.live, reg, cfg, nil, newAssetAuthority(nil)); err != nil {
				t.Fatal(err)
			}
			if _, ok := boxHAIngress.lookup(rec.Host); ok {
				t.Fatal("complete deletion retained name")
			}
		})
	}
}

func TestHAIngressRegionalProjection(t *testing.T) {
	var p haIngressProjection
	rt := registry.Route{Host: "primary.example.com", Account: "bab", App: "shop", Region: "ie", Pool: "ha", HA: true}
	p.publish(map[string]registry.Route{rt.Host: rt}, nil)
	ordinary := registry.RegionalDomain{Host: "ordinary.example.com", Target: "ordinary-primary.example.com", Account: "bab", App: "shop", Region: "ie"}
	p.publishRegional(map[string]registry.RegionalDomain{ordinary.Host: ordinary}, true)
	if _, ok := p.lookup(ordinary.Host); ok {
		t.Fatal("HA projection claimed an ordinary regional route")
	}
	p.publishRegional(nil, false)
	if _, ok := p.lookup(ordinary.Host); ok {
		t.Fatal("failed refresh claimed an ordinary regional route")
	}
	row := registry.RegionalDomain{Host: "custom.example.com", Target: rt.Host, Account: rt.Account, App: rt.App, Region: rt.Region}
	p.publishRegional(map[string]registry.RegionalDomain{row.Host: row}, true)
	got, ok := p.lookup(row.Host)
	if !ok || got.Host != rt.Host {
		t.Fatalf("alias %+v %v", got, ok)
	}
	row.Region = "us"
	p.publishRegional(map[string]registry.RegionalDomain{row.Host: row}, true)
	if got, ok := p.lookup(row.Host); !ok || got.HA {
		t.Fatal("foreign region granted a target")
	}
	p.publish(nil, errors.New("unreadable"))
	if got, ok := p.lookup(rt.Host); !ok || got.HA {
		t.Fatal("stale primary usable")
	}
	p.publishRegional(nil, false)
	if got, ok := p.lookup(row.Host); !ok || got.HA {
		t.Fatal("stale regional alias usable")
	}
	p.publishRegional(nil, true)
	if _, ok := p.lookup(row.Host); ok {
		t.Fatal("deleted regional alias retained")
	}
}

func TestHAIngressAppReadErrorIsIsolated(t *testing.T) {
	for _, kind := range []string{"manifest", "tombstone"} {
		t.Run(kind, func(t *testing.T) {
			store := release.NewDirStore(t.TempDir())
			good := provision.Record{Schema: 1, Host: "good.example.com", Slug: "good", Account: release.OpsAccount, App: "good", Channel: "stable", Pool: "ha", HA: true}
			bad := good
			bad.Host, bad.Slug, bad.App = "bad.example.com", "bad", "bad"
			for _, rec := range []provision.Record{good, bad} {
				if err := provision.PutManifest(t.Context(), store, rec.Account, rec.App, provision.Manifest{Schema: 1, App: rec.App, Domain: "example.com"}); err != nil {
					t.Fatal(err)
				}
			}
			key := provision.ManifestKey(bad.Account, bad.App)
			if kind == "tombstone" {
				key = release.AppTombstoneKey(bad.Account, bad.App)
			}
			_, etag, _ := store.Get(t.Context(), key)
			if _, err := store.Put(t.Context(), key, []byte("invalid json"), etag); err != nil {
				t.Fatal(err)
			}
			routes, err := provision.HAIngressRoutesFromRecords(t.Context(), store, []provision.Record{bad, good}, "")
			var p haIngressProjection
			p.publish(routes, err)
			if rt, ok := p.lookup(good.Host); !ok || !rt.HA {
				t.Fatalf("good app lost ingress: %+v %v err=%v", rt, ok, err)
			}
			if rt, ok := p.lookup(bad.Host); !ok || rt.HA {
				t.Fatalf("bad app gained ingress: %+v %v", rt, ok)
			}
		})
	}
}
