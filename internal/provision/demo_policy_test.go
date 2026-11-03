package provision

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoPolicyRoundTrip(t *testing.T) {
	id, _ := demo.NewIdentity(rand.Reader)
	rec := Record{Account: "shop", App: id.App, Host: id.Name + ".example.com", Region: "fleet/demo", FleetBox: "box", Demo: &demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	before, _ := json.Marshal(rec)
	rec.Channel = "edge"
	after, _ := json.Marshal(rec)
	if err := demoFixed(before, after); err != nil {
		t.Fatal(err)
	}
	rt := RouteFor(rec, t.TempDir(), "", true, nil)
	if !rt.IsDemo() || rt.DemoID != id.ID || rt.DemoLifetime != "life" {
		t.Fatalf("descriptor lost: %+v", rt)
	}
	fw := forwardRowFor(rec)
	if !fw.IsDemo() || fw.DemoID != id.ID {
		t.Fatal("forward lost demo")
	}
	rec.Demo = nil
	after, _ = json.Marshal(rec)
	if err := demoFixed(before, after); err == nil {
		t.Fatal("downgrade accepted")
	}
	if err := demoFixed([]byte(`{}`), []byte(`{"channel":"edge"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestDemoPolicyFailClosed(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().UTC()
	id, _ := demo.NewIdentity(rand.Reader)
	d := demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: now.Add(time.Hour).Unix()}
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	p := apppolicy.Policy{V: 1, Account: "shop", App: id.App, Revision: 1, SignedAt: now, Demo: &d, EgressMode: "deny-all", DefaultSize: "small"}
	rec := Record{Account: "shop", App: id.App, Host: d.Host, Region: "fleet/demo", FleetBox: "box", Demo: &d}
	rt := RouteFor(rec, t.TempDir(), "", true, nil)
	for _, name := range []string{"valid", "absent", "expired", "badSignature", "wrongLifetime", "wrongFleet", "missingMarker", "flat", "claimsMode", "nonDemoBox", "transient"} {
		t.Run(name, func(t *testing.T) {
			store := dirStore(t)
			policy := p
			route := rt
			box := cfg
			claims := false
			if name == "expired" {
				policy.SignedAt = now.Add(-apppolicy.Lifetime - time.Second)
			}
			wire, err := apppolicy.Sign(key, policy)
			if err != nil {
				t.Fatal(err)
			}
			if name == "badSignature" {
				wire[len(wire)/2] ^= 1
			}
			if name != "absent" {
				if _, err := store.Put(t.Context(), apppolicy.Key(p.Account, p.App), wire, ""); err != nil {
					t.Fatal(err)
				}
			}
			cache := NewPolicyCache(nil)
			cache.read(t.Context(), store, pub, [][2]string{{p.Account, p.App}}, now, readScope{})
			switch name {
			case "wrongLifetime":
				route.DemoLifetime = "other"
			case "wrongFleet":
				route.Region = "fleet/other"
			case "missingMarker":
				route.DemoID = ""
			case "flat":
				route.Socket = DefaultSocket(route.Host)
			case "claimsMode":
				claims = true
			case "nonDemoBox":
				box = demo.Config{}
			case "transient":
				cache.entries[[2]string{p.Account, p.App}].read = policyRead{state: policyTransient}
			}
			err = cache.AssertDemoRoute(box, route, claims, now)
			if (err == nil) != (name == "valid") {
				t.Fatalf("error=%v", err)
			}
		})
	}
	var cache *PolicyCache
	if err := cache.AssertDemoRoute(demo.Config{}, registry.Route{Host: "shop.example.com"}, false, now); err != nil {
		t.Fatal("ordinary no policy", err)
	}
}

func TestDemoPolicyRecordWriters(t *testing.T) {
	id, _ := demo.NewIdentity(rand.Reader)
	rec := Record{Schema: 1, Account: "shop", App: id.App, Host: id.Name + ".example.com", Slug: id.App, Region: "fleet/demo", FleetBox: "box", CreatedAt: time.Now().UTC(), Demo: &demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	store := dirStore(t)
	key := RecordKey(rec.Account, rec.App, rec.Host)
	before, _ := json.Marshal(rec)
	etag, _, err := WriteRecord(t.Context(), store, key, []byte(`{}`), before, "")
	if err != nil {
		t.Fatal(err)
	}
	rec.Channel = "edge"
	if err := UpdateRecord(t.Context(), store, rec, etag); err != nil {
		t.Fatal(err)
	}
	got, _, err := GetRecordETag(t.Context(), store, rec.Account, rec.App, rec.Host)
	if err != nil || got.Demo == nil || *got.Demo != *rec.Demo {
		t.Fatalf("writer roundtrip: %+v %v", got, err)
	}
	for _, change := range []func(*Record){func(r *Record) { r.Demo = nil }, func(r *Record) { r.FleetBox = "other" }, func(r *Record) { r.Region = "fleet/other" }, func(r *Record) { r.Runtime = RuntimeRootfsV1 }, func(r *Record) { r.Kind = "service" }, func(r *Record) { r.Move = &MoveState{} }} {
		bad := rec
		change(&bad)
		raw, _ := json.Marshal(bad)
		if err := demoFixed(before, raw); err == nil {
			t.Fatalf("changed authority accepted: %+v", bad)
		}
	}
	tomb, err := TombstoneBody(before)
	if err != nil {
		t.Fatal(err)
	}
	var retired Record
	if err := json.Unmarshal(tomb, &retired); err != nil {
		t.Fatal(err)
	}
	if retired.Demo == nil || *retired.Demo != *rec.Demo {
		t.Fatal("tombstone lost descriptor")
	}
	if err := demoFixed(before, tomb); err != nil {
		t.Fatal(err)
	}
}

func TestDemoPolicyOrdinaryRecordBaseline(t *testing.T) {
	if err := demoFixed([]byte(`{"created_at":"opaque"}`), []byte(`{"created_at":"opaque","channel":"edge"}`)); err != nil {
		t.Fatalf("demo gate parsed unrelated ordinary fields: %v", err)
	}
}
