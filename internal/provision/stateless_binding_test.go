package provision

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func TestStatelessBindingUsesExistingReconcile(t *testing.T) {
	s := dirStore(t)
	acct := writeAccountManifest(t, s, acctID, "Example")
	if err := PutManifest(ctx, s, acct, "shop", Manifest{Schema: 1, App: "shop", Domain: "example.com", Pool: "shop"}); err != nil {
		t.Fatal(err)
	}
	rec := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: acct, Pool: "shop", Region: "ie", Channel: "stable", CreatedAt: time.Unix(1, 0).In(time.FixedZone("fixture", 3600))}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	defer reg.Close()
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"shop"}, DataDir: t.TempDir()}
	seen := 0
	cfg.StatelessBinding = func(_ context.Context, r Record, rt registry.Route) error {
		seen++
		if r.Host != rec.Host || !r.CreatedAt.Equal(rec.CreatedAt) || !rt.Stateless || rt.ServingVersion != "v1" {
			t.Fatalf("wrong binding observation: %+v %+v", r, rt)
		}
		return nil
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if seen != 0 {
		t.Fatal("mint published before verified serving mode")
	}
	if err := reg.SetServingMode(rec.Host, "v1", true); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("binding callback count=%d", seen)
	}
	cfg.DryRun = true
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatal("dry run published binding")
	}
	cfg.DryRun = false
	if err := reg.SetServingMode(rec.Host, "v2", false); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatal("stateful row used coordinator publication")
	}
}

func TestStatelessBindingFailureContinuesReconcile(t *testing.T) {
	s := dirStore(t)
	acct := writeAccountManifest(t, s, acctID, "Example")
	if err := PutManifest(ctx, s, acct, "shop", Manifest{Schema: 1, App: "shop", Domain: "example.com", Pool: "shop"}); err != nil {
		t.Fatal(err)
	}
	records := make([]Record, 3)
	for i, slug := range []string{"a", "b", "retired"} {
		records[i] = Record{Schema: 1, Host: slug + ".example.com", Slug: slug, App: "shop", Account: acct, Pool: "shop", Region: "ie", Channel: "stable", CreatedAt: time.Unix(1, 0)}
		if err := CreateRecord(ctx, s, records[i]); err != nil {
			t.Fatal(err)
		}
	}
	reg := regWith(t)
	defer reg.Close()
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"shop"}, DataDir: t.TempDir()}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetServingMode(records[0].Host, "v1", true); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetChannel(records[1].Host, "drift"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteRecord(ctx, s, acct, "shop", records[2].Host); err != nil {
		t.Fatal(err)
	}
	cfg.Report = &ReconcileReport{}
	calls := 0
	cfg.StatelessBinding = func(_ context.Context, rec Record, _ registry.Route) error {
		calls++
		if rec.Host != records[0].Host {
			t.Fatalf("unexpected binding: %s", rec.Host)
		}
		return errors.New("binding unavailable")
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("callback calls=%d", calls)
	}
	if !cfg.Report.Complete[acct+"/shop"] {
		t.Fatal("binding failure lost applied-record bookkeeping")
	}
	if got := mustGet(t, reg, records[1].Host).Channel; got != "stable" {
		t.Fatalf("second record did not converge: %s", got)
	}
	if rt, err := reg.Get(records[2].Host); err != nil || rt != nil {
		t.Fatalf("removal did not run: %+v %v", rt, err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("failed binding was not retried: %d", calls)
	}
}
