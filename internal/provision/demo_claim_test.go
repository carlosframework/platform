package provision

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoClaimRecordHold(t *testing.T) {
	id, _ := demobuild.NewJobID()
	rec := Record{Schema: 1, Account: "shop", App: "tmp-demo-bright-otter-42", Host: "bright-otter-42.example.com", Region: "fleet/demo", FleetBox: "box", Channel: "edge", Demo: &demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}, DemoClaim: &democlaim.Hold{ID: id, Generation: 1}}
	raw, _ := json.Marshal(rec)
	t.Run("ordinaryWritersPreserve", func(t *testing.T) {
		s := dirStore(t)
		key := RecordKey(rec.Account, rec.App, rec.Host)
		etag, err := s.Put(t.Context(), key, raw, "")
		if err != nil {
			t.Fatal(err)
		}
		next := rec
		next.Channel = "stable"
		if err := UpdateRecord(t.Context(), s, next, etag); err != nil {
			t.Fatal(err)
		}
		got, _, err := GetRecordETag(t.Context(), s, rec.Account, rec.App, rec.Host)
		if err != nil || got.DemoClaim == nil || *got.DemoClaim != *rec.DemoClaim {
			t.Fatalf("hold lost: %+v %v", got, err)
		}
	})
	t.Run("ordinaryCannotSetClearOrEdit", func(t *testing.T) {
		plain := rec
		plain.DemoClaim = nil
		absent, _ := json.Marshal(plain)
		changed := rec
		changed.DemoClaim = &democlaim.Hold{ID: id, Generation: 2}
		edited, _ := json.Marshal(changed)
		for _, pair := range [][2][]byte{{absent, raw}, {raw, absent}, {raw, edited}, {[]byte(`{}`), raw}} {
			if err := demoFixed(pair[0], pair[1]); err == nil {
				t.Fatal("ordinary writer changed claim hold")
			}
		}
	})
	t.Run("tombstonePreservesHold", func(t *testing.T) {
		tomb, err := TombstoneBody(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := demoFixed(raw, tomb); err != nil {
			t.Fatal("retirement lost hold", err)
		}
	})
	t.Run("forwardKeepsShape", func(t *testing.T) {
		rt := forwardRowFor(rec)
		if rt.HoldOp != "" {
			t.Fatal("resident claim hold leaked into forward row")
		}
	})
	t.Run("mintHeld", func(t *testing.T) {
		rt := RouteFor(rec, t.TempDir(), "", true, nil)
		if rt.Status != "moving" || rt.HoldOp != "demo-claim/"+id {
			t.Fatalf("minted open: %+v", rt)
		}
	})
	t.Run("reconcileHoldsExistingAndOtherHoldStays", func(t *testing.T) {
		s := dirStore(t)
		if _, err := s.Put(t.Context(), RecordKey(rec.Account, rec.App, rec.Host), raw, ""); err != nil {
			t.Fatal(err)
		}
		reg, err := registry.Open(t.TempDir() + "/registry.db")
		if err != nil {
			t.Fatal(err)
		}
		defer reg.Close()
		plain := rec
		plain.DemoClaim = nil
		rt := RouteFor(plain, t.TempDir(), "", true, nil)
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		cfg := withDemoClaimHolds(ReconcileConfig{})
		status, op, ok := cfg.Hold(rec)
		if !ok {
			t.Fatal("no hold")
		}
		holdExisting(t.Context(), s, reg, cfg, rec, rt, status, op)
		got, _ := reg.Get(rec.Host)
		if got.HoldOp != op {
			t.Fatalf("not held: %+v", got)
		}
		if _, err := reg.ReleaseHold(rec.Host, op); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetHold(rec.Host, "releasing", "other"); err != nil {
			t.Fatal(err)
		}
		got, _ = reg.Get(rec.Host)
		holdExisting(t.Context(), s, reg, cfg, rec, *got, status, op)
		got, _ = reg.Get(rec.Host)
		if got.HoldOp != "other" {
			t.Fatal("stole hold")
		}
	})
}

func TestDemoClaimHoldWriter(t *testing.T) {
	s := dirStore(t)
	id, _ := demobuild.NewJobID()
	other, _ := demobuild.NewJobID()
	r := Record{Schema: 1, Account: "shop", App: "tmp-demo-bright-otter-42", Host: "bright-otter-42.example.com", Region: "fleet/demo", FleetBox: "box", Channel: "edge", RecordSeq: 1, Demo: &demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	raw, _ := json.Marshal(r)
	if _, err := s.Put(t.Context(), RecordKey(r.Account, r.App, r.Host), raw, ""); err != nil {
		t.Fatal(err)
	}
	hold := democlaim.Hold{ID: id, Generation: 1}
	if err := SetDemoClaimHold(t.Context(), s, r.Account, r.App, *r.Demo, "box", hold, false); err != nil {
		t.Fatal(err)
	}
	got, err := GetRecord(t.Context(), s, r.Account, r.App, r.Host)
	if err != nil || got.DemoClaim == nil || got.RecordSeq != 2 {
		t.Fatal("hold did not sequence", err)
	}
	if err := SetDemoClaimHold(t.Context(), s, r.Account, r.App, *r.Demo, "box", democlaim.Hold{ID: other, Generation: 1}, true); err == nil {
		t.Fatal("foreign hold cleared")
	}
	if err := SetDemoClaimHold(t.Context(), s, r.Account, r.App, *r.Demo, "other", hold, true); err == nil {
		t.Fatal("wrong box cleared hold")
	}
	if err := SetDemoClaimHold(t.Context(), s, r.Account, r.App, *r.Demo, "box", hold, true); err != nil {
		t.Fatal(err)
	}
	got, err = GetRecord(t.Context(), s, r.Account, r.App, r.Host)
	if err != nil || got.DemoClaim != nil || got.RecordSeq != 3 {
		t.Fatal("hold release did not sequence", err)
	}
}
