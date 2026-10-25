package provision

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/release"
)

// rateLimitFixture is an account "ops" with a "shop" app on example.com and
// one record for shop.example.com, ready to Reconcile.
func rateLimitFixture(t *testing.T) (*release.DirStore, string, Record) {
	t.Helper()
	s := dirStore(t)
	sqid := writeAccountManifest(t, s, acctID, "Ops")
	if err := PutManifest(ctx, s, sqid, "shop", Manifest{
		Schema: 1, App: "shop", Domain: "example.com", Pool: "shop", Seed: []string{"seed"},
	}); err != nil {
		t.Fatal(err)
	}
	rec := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop",
		Account: sqid, Pool: "shop", Region: "ie", Channel: "stable", CreatedAt: time.Now()}
	return s, sqid, rec
}

// The owned-converge arm moves a row's rate_limit column to the record's
// canonical value in both directions, through the real Reconcile pass, and a
// freshly minted row carries it from RouteFor.
func TestReconcileConvergesRateLimit(t *testing.T) {
	s, sqid, rec := rateLimitFixture(t)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"shop"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := *mustGet(t, reg, "shop.example.com")
	if before.RateLimit != "" {
		t.Fatalf("minted RateLimit = %q, want defaults", before.RateLimit)
	}

	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	// Paths out of order: the column is the canonical (sorted) form.
	set := ratelimit.Settings{Rule: ratelimit.Rule{Rate: 50}, Paths: []ratelimit.PathRule{
		{Prefix: "/b/", Rule: ratelimit.Rule{Rate: 2}},
		{Prefix: "/a/", Rule: ratelimit.Rule{Rate: 1}},
	}}
	rec.RateLimit = &set
	putReplace(t, s, RecordKey(sqid, "shop", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "shop.example.com")
	if after.RateLimit != set.Canonical() {
		t.Errorf("RateLimit = %q, want %q", after.RateLimit, set.Canonical())
	}
	if !strings.Contains(logged.String(), "converged shop.example.com rate limit default -> custom") {
		t.Errorf("no default -> custom line logged; log was:\n%s", logged.String())
	}
	if strings.Contains(logged.String(), `"rate"`) || strings.Contains(logged.String(), "/a/") {
		t.Errorf("the settings JSON reached the log:\n%s", logged.String())
	}
	after.RateLimit = before.RateLimit
	if after != before {
		t.Errorf("converging rate_limit touched another column:\n before %+v\n after  %+v", before, after)
	}

	// A second pass changes nothing and logs nothing.
	logged.Reset()
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "rate limit") {
		t.Errorf("an unchanged record converged again:\n%s", logged.String())
	}

	// A record with the zero Settings, and one with the field removed, are
	// both the defaults, and clearing reaches the row either way.
	for _, step := range []struct {
		name string
		set  *ratelimit.Settings
	}{
		{"zero settings", &ratelimit.Settings{}},
		{"field removed", nil},
	} {
		// Put custom limits back first so each step is a custom -> default move.
		rec.RateLimit = &set
		putReplace(t, s, RecordKey(sqid, "shop", rec.Host), mustJSON(t, rec))
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, reg, "shop.example.com").RateLimit; got != set.Canonical() {
			t.Fatalf("%s: setup: RateLimit = %q, want custom", step.name, got)
		}

		rec.RateLimit = step.set
		putReplace(t, s, RecordKey(sqid, "shop", rec.Host), mustJSON(t, rec))
		logged.Reset()
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, reg, "shop.example.com").RateLimit; got != "" {
			t.Errorf("%s: RateLimit = %q, want it cleared", step.name, got)
		}
		if !strings.Contains(logged.String(), "converged shop.example.com rate limit custom -> default") {
			t.Errorf("%s: no custom -> default line logged; log was:\n%s", step.name, logged.String())
		}
	}
}

func TestReconcileMintsRateLimit(t *testing.T) {
	s, _, rec := rateLimitFixture(t)
	set := ratelimit.Settings{BusyAt: 20}
	rec.RateLimit = &set
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"shop"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "shop.example.com").RateLimit; got != set.Canonical() {
		t.Errorf("minted RateLimit = %q, want %q", got, set.Canonical())
	}
}
