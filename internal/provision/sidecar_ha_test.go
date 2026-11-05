package provision

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSidecarHABirthOnly(t *testing.T) {
	for _, stamped := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "born-HA"}[stamped], func(t *testing.T) {
			f := sidecarSetup(t)
			f.putManifest(t, "shop", SidecarManifest{Schema: 1, App: "shop", Args: []string{"work"}})
			rec := SidecarRecord{Schema: 1, Name: "bot", Host: f.host("bot", "shop"), App: "shop", Account: f.sqid, Channel: "stable", CreatedAt: time.Now().UTC()}
			raw, _ := json.Marshal(rec)
			var fields map[string]any
			_ = json.Unmarshal(raw, &fields)
			if stamped {
				fields["ha"] = true
			}
			raw, _ = json.Marshal(fields)
			if _, err := f.store.Put(ctx, SidecarRecordKey(f.sqid, "shop", "bot"), raw, ""); err != nil {
				t.Fatal(err)
			}
			index := &LifetimeIndex{}
			inv := &DepartureInventory{}
			pass := inv.Begin("one", time.Now(), time.Now(), true)
			pass.family("instance", nil, true)
			f.reconcile(t, ReconcileConfig{Lifetimes: index, Departures: pass})
			rt := hasRoute(t, f.reg, rec.Host, "sidecar missing")
			if rt.HA != stamped {
				t.Errorf("HA=%v, want %v", rt.HA, stamped)
			}
			if !rt.IsSidecar() || rt.Socket != "" || rt.Addr != "" {
				t.Fatalf("dialable sidecar: %+v", rt)
			}
			if stamped && rt.DBPath != NestedDBPath(f.dir, rec.Host) {
				t.Errorf("HA sidecar is not nested: %s", rt.DBPath)
			}
			life, ok := index.Lookup(rec.Host)
			want, _ := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if !ok || life.ID != want || life.HA != stamped {
				t.Errorf("lifetime %+v, found %v", life, ok)
			}
			snapshot := inv.Snapshot()
			if !snapshot.Complete || len(snapshot.Records) != 1 || snapshot.Records[0].HA != stamped {
				t.Errorf("inventory %+v", snapshot)
			}
			index.Replace(nil)
			if got, ok := index.Lookup(rec.Host); !ok || got.ID != want {
				t.Errorf("instance pass discarded sidecar lifetime: %+v %v", got, ok)
			}
		})
	}
}
