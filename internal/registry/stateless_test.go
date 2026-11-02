package registry

import (
	"path/filepath"
	"testing"
)

func TestStatelessRouteProjection(t *testing.T) {
	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "remote"
		}
		t.Run(name, func(t *testing.T) {
			r := openTestRegistry(t)
			if remote {
				r, _ = remoteTestRegistry(t)
			}
			rt := Route{Host: "shop.example.com", Kind: "instance", Status: "ready"}
			if err := r.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			before, err := r.Fingerprint()
			if err != nil {
				t.Fatal(err)
			}
			snapshotBefore, err := r.SnapshotFingerprint()
			if err != nil {
				t.Fatal(err)
			}
			rt.Stateless = true
			if err := r.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			got, err := r.Get(rt.Host)
			if err != nil || got == nil || !got.Stateless {
				t.Fatalf("route = %+v, %v", got, err)
			}
			after, err := r.Fingerprint()
			if err != nil || after == before {
				t.Fatalf("mode did not change fingerprint: %v", err)
			}
			snapshotAfter, err := r.SnapshotFingerprint()
			if err != nil || snapshotBefore == snapshotAfter {
				t.Fatalf("mode did not change snapshot: %v", err)
			}
			rt.Stateless = false
			if err := r.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			got, err = r.Get(rt.Host)
			if err != nil || got == nil || got.Stateless {
				t.Fatalf("stateful route = %+v, %v", got, err)
			}
			snapshotCleared, err := r.SnapshotFingerprint()
			if err != nil || snapshotCleared != snapshotBefore {
				t.Fatalf("cleared mode changed snapshot: %v", err)
			}
			rt.Kind, rt.Region, rt.Stateless = KindForward, "fleet/shop", true
			rt.Host = "forward.example.com"
			if err := r.PutForward(rt); err != nil {
				t.Fatal(err)
			}
			got, err = r.Get(rt.Host)
			if err != nil || got == nil || !got.Stateless || !got.InertForward() {
				t.Fatalf("forward = %+v, %v", got, err)
			}
		})
	}
}

func TestStatelessRegistryMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := Route{Host: "shop.example.com", Kind: "instance", Status: "ready"}
	if err := r.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	// Recreate the pre-column shape with a populated legacy route.
	if _, err := r.sql.Exec("ALTER TABLE routes DROP COLUMN stateless"); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := r.Get(rt.Host)
	if err != nil || got == nil || got.Stateless {
		t.Fatalf("legacy route = %+v, %v", got, err)
	}
	rt.Stateless = true
	if err := r.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	got, err = r.Get(rt.Host)
	if err != nil || got == nil || !got.Stateless {
		t.Fatalf("migrated route = %+v, %v", got, err)
	}
}

func TestStatelessInitialProjection(t *testing.T) {
	for _, remote := range []bool{false, true} {
		var r *Registry
		if remote {
			r, _ = remoteTestRegistry(t)
		} else {
			var err error
			r, err = Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
		}
		rt := Route{Host: "shop.example.com", Kind: "instance", Socket: "/run/shop.sock", Account: "bab", App: "shop", Version: "staged"}
		if err := r.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		observed, err := r.Get(rt.Host)
		if err != nil {
			t.Fatal(err)
		}
		stale := *observed
		stale.Incarnation++
		if err := r.SeedStateless(stale, true); err == nil {
			t.Fatal("stale lifetime seeded residency")
		}
		if err := r.SeedStateless(*observed, true); err != nil {
			t.Fatal(err)
		}
		got, err := r.Get(rt.Host)
		if err != nil || !got.Stateless || got.ServingVersion != "" || got.Version != "staged" {
			t.Fatalf("seed=%+v %v", got, err)
		}
		if err := r.SeedStateless(*observed, false); err == nil {
			t.Fatal("stale projection cleared residency")
		}
		if err := r.SeedStateless(*got, false); err != nil {
			t.Fatal(err)
		}
		got, err = r.Get(rt.Host)
		if err != nil || got.Stateless || got.ServingVersion != "" || got.Version != "staged" {
			t.Fatalf("unseed=%+v %v", got, err)
		}
		if err := r.SetGoodBuild(rt.Host, GoodBuild{}, GoodBuild{Version: "v1", Digest: "digest"}); err != nil {
			t.Fatal(err)
		}
		got, _ = r.Get(rt.Host)
		if err := r.SeedStateless(*got, true); err == nil {
			t.Fatal("known-good row was seeded")
		}
		if err := r.SetGoodBuild(rt.Host, got.Good(), GoodBuild{}); err != nil {
			t.Fatal(err)
		}
		if err := r.SetServingMode(rt.Host, "v1", false); err != nil {
			t.Fatal(err)
		}
		got, _ = r.Get(rt.Host)
		if err := r.SeedStateless(*got, true); err == nil {
			t.Fatal("serving stateful row was seeded")
		}
		if err := r.SetServingMode(rt.Host, "v2", true); err != nil {
			t.Fatal(err)
		}
		got, _ = r.Get(rt.Host)
		if err := r.SeedStateless(*got, false); err == nil {
			t.Fatal("serving stateless row was unseeded")
		}
	}
}
