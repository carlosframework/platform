package zonehost_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/zonehost"
	"github.com/carlosframework/platform/internal/zonehost/zonehosttest"
)

func TestManagedSetValidate(t *testing.T) {
	for _, tt := range []struct {
		name string
		apex []zonehost.ApexTarget
		bad  bool
	}{
		{"plain", []zonehost.ApexTarget{{IP: "192.0.2.1"}, {IP: "192.0.2.2"}}, false},
		{"latency", []zonehost.ApexTarget{{IP: "192.0.2.1", Region: "eu-west-1", SetID: "eu"}, {IP: "192.0.2.2", Region: "us-east-1", SetID: "us"}}, false},
		{"mixed", []zonehost.ApexTarget{{IP: "192.0.2.1", Region: "eu-west-1", SetID: "eu"}, {IP: "192.0.2.2"}}, true},
		{"duplicate ID", []zonehost.ApexTarget{{IP: "192.0.2.1", Region: "eu-west-1", SetID: "same"}, {IP: "192.0.2.2", Region: "us-east-1", SetID: "same"}}, true},
		{"missing ID", []zonehost.ApexTarget{{IP: "192.0.2.1", Region: "eu-west-1"}}, true},
		{"invalid A", []zonehost.ApexTarget{{IP: "::1"}}, true},
		{"plain ID", []zonehost.ApexTarget{{IP: "192.0.2.1", SetID: "unused"}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := (zonehost.ManagedSet{Apex: tt.apex}).Validate(); (err != nil) != tt.bad {
				t.Fatalf("Validate() = %v, want error %v", err, tt.bad)
			}
		})
	}
}

// An empty set is an unpointed zone: the zone exists, nothing points
// anywhere. www and proof records only make sense beside an apex.
func TestManagedSetValidateEmpty(t *testing.T) {
	if err := (zonehost.ManagedSet{}).Validate(); err != nil {
		t.Fatalf("empty set refused: %v", err)
	}
	if err := (zonehost.ManagedSet{WWW: true}).Validate(); err == nil {
		t.Fatal("www without apex accepted")
	}
	txt := []zonehost.TXT{{Name: "_carlos-challenge.shop.example", Value: "proof"}}
	if err := (zonehost.ManagedSet{TXT: txt}).Validate(); err == nil {
		t.Fatal("TXT without apex accepted")
	}
	if err := (zonehost.ManagedSet{}).ValidateForZone(zonehost.Zone{ID: "zone-1", Domain: "shop.example"}); err != nil {
		t.Fatalf("empty set refused for zone: %v", err)
	}
	// The canonical pointed set with no apex is refused, proofs or not.
	proof := func(host string) zonehost.TXT { return zonehost.TXT{Name: "_carlos-challenge." + host, Value: "proof"} }
	for _, p := range []func(string) zonehost.TXT{proof, nil} {
		if err := zonehost.ManagedFor("shop.example", nil, p).Validate(); err == nil {
			t.Fatal("ManagedFor with no apex accepted")
		}
	}
}

func TestManagedForProofsWithoutExtraNames(t *testing.T) {
	apex := []zonehost.ApexTarget{{IP: "192.0.2.1"}, {IP: "192.0.2.2"}}
	var asked []string
	proof := func(host string) zonehost.TXT {
		asked = append(asked, host)
		return zonehost.TXT{Name: "_carlos-challenge." + host, Value: "token:" + host}
	}
	got := zonehost.ManagedFor("shop.example", apex, proof)
	want := zonehost.ManagedSet{Apex: []zonehost.ApexTarget{{IP: "192.0.2.1"}, {IP: "192.0.2.2"}}, WWW: true, TXT: []zonehost.TXT{
		{Name: "_carlos-challenge.shop.example", Value: "token:shop.example"},
		{Name: "_carlos-challenge.www.shop.example", Value: "token:www.shop.example"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ManagedFor = %#v, want %#v", got, want)
	}
	if !reflect.DeepEqual(asked, []string{"shop.example", "www.shop.example"}) {
		t.Fatalf("proof asked for %v", asked)
	}
	if err := got.ValidateForZone(zonehost.Zone{ID: "zone-1", Domain: "shop.example"}); err != nil {
		t.Fatalf("canonical set refused: %v", err)
	}
	apex[0].IP = "192.0.2.9"
	if got.Apex[0].IP != "192.0.2.1" {
		t.Fatal("ManagedFor retained caller slice")
	}
	if again := zonehost.ManagedFor("shop.example", []zonehost.ApexTarget{{IP: "192.0.2.1"}, {IP: "192.0.2.2"}}, proof); !reflect.DeepEqual(again, want) {
		t.Fatalf("not deterministic: %#v", again)
	}

	bare := zonehost.ManagedFor("shop.example", apex, nil)
	if !bare.WWW || len(bare.TXT) != 0 || !reflect.DeepEqual(bare.Apex, apex) {
		t.Fatalf("ManagedFor without proof = %#v", bare)
	}
}

func TestFakeSetManagedEmptyClearsApex(t *testing.T) {
	ctx := context.Background()
	f := zonehosttest.New("ns1.brand.example")
	z, err := f.CreateZone(ctx, "shop.example", "key")
	if err != nil {
		t.Fatal(err)
	}
	proof := func(host string) zonehost.TXT { return zonehost.TXT{Name: "_carlos-challenge." + host, Value: "p"} }
	if err := f.SetManaged(ctx, z, zonehost.ManagedFor(z.Domain, []zonehost.ApexTarget{{IP: "192.0.2.1"}}, proof)); err != nil {
		t.Fatal(err)
	}
	if err := f.SetManaged(ctx, z, zonehost.ManagedSet{}); err != nil {
		t.Fatalf("empty set refused: %v", err)
	}
	got, ok := f.Managed[z.Domain]
	if !ok || len(got.Apex) != 0 || got.WWW || len(got.TXT) != 0 {
		t.Fatalf("managed after unpointing = %#v (present %v)", got, ok)
	}
	if f.Zones[z.Domain] != z {
		t.Fatal("unpointing removed the zone")
	}
	if err := f.SetManaged(ctx, z, zonehost.ManagedSet{WWW: true}); err == nil {
		t.Fatal("www without apex accepted")
	}
}

func TestFakeSetManagedReplaces(t *testing.T) {
	ctx := context.Background()
	f := zonehosttest.New("ns1.brand.example.")
	z, err := f.CreateZone(ctx, "shop.example", "key")
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.CreateZone(ctx, "shop.example", "key")
	if err != nil || again != z {
		t.Fatalf("retry: %v %v", again, err)
	}
	first := zonehost.ManagedSet{Apex: []zonehost.ApexTarget{{IP: "192.0.2.1"}}, WWW: true, TXT: []zonehost.TXT{{Name: "_carlos-challenge.shop.example", Value: "old"}}}
	if err := f.SetManaged(ctx, z, first); err != nil {
		t.Fatal(err)
	}
	next := zonehost.ManagedSet{Apex: []zonehost.ApexTarget{{IP: "192.0.2.2"}}}
	if err := f.SetManaged(ctx, z, next); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.Managed[z.Domain], next) {
		t.Fatalf("managed = %#v", f.Managed)
	}
	next.Apex[0].IP = "192.0.2.3"
	if f.Managed[z.Domain].Apex[0].IP != "192.0.2.2" {
		t.Fatal("fake retained caller slice")
	}
	bad := zonehost.ManagedSet{Apex: first.Apex, TXT: []zonehost.TXT{{Name: "verify.shop.example", Value: "customer"}}}
	if err := f.SetManaged(ctx, z, bad); err == nil {
		t.Fatal("unowned TXT accepted")
	}
	if err := f.DeleteZone(ctx, z); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteZone(ctx, z); err != nil {
		t.Fatal(err)
	}
	if len(f.Zones) != 0 || len(f.Managed) != 0 {
		t.Fatal("zone was not removed")
	}
	ns := f.Nameservers()
	ns[0] = "changed"
	if f.Nameservers()[0] != "ns1.brand.example" {
		t.Fatal("nameservers not isolated or normalized")
	}
}

func TestFakeOneShotErrors(t *testing.T) {
	ctx := context.Background()
	f := zonehosttest.New()
	boom := errors.New("injected")
	f.CreateErr = boom
	if _, err := f.CreateZone(ctx, "shop.example", "key"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	z, err := f.CreateZone(ctx, "shop.example", "key")
	if err != nil {
		t.Fatal(err)
	}
	f.SetErr = boom
	m := zonehost.ManagedSet{Apex: []zonehost.ApexTarget{{IP: "192.0.2.1"}}}
	if err := f.SetManaged(ctx, z, m); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if err := f.SetManaged(ctx, z, m); err != nil {
		t.Fatal(err)
	}
	if len(f.Calls) != 4 {
		t.Fatalf("calls = %v", f.Calls)
	}
}

func TestStaticApex(t *testing.T) {
	ips := []string{"192.0.2.1", "192.0.2.2"}
	src := zonehost.StaticApex(ips)
	ips[0] = "changed"
	got, err := src.ApexTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []zonehost.ApexTarget{{IP: "192.0.2.1"}, {IP: "192.0.2.2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %v", got)
	}
	got[0].IP = "changed"
	again, _ := src.ApexTargets(context.Background())
	if !reflect.DeepEqual(again, want) {
		t.Fatal("source retained returned slice")
	}
}
