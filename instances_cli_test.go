// Tests for the `carlos instances enable` core — flag parsing/validation and
// printing live in instances_cli.go's runInstancesEnable, which os.Exit()s on
// a bad invocation via log.Fatal and so isn't itself a good unit-test target
// (no established env-verb argv test harness exists in this package —
// appconfig_cli.go, the pattern this verb follows, has none either). What's
// tested directly instead is instancesEnable, the core PutManifest wrapper,
// and parseSeed, the -seed flag's whitespace-split helper.
package main

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestInstancesEnableWritesManifest(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	m := provision.Manifest{
		Schema: 1, App: "tito", Domain: "go.tito.io", Pool: "tito", Channel: "stable",
		Regions: []string{"ie"}, Seed: []string{"seed", "-v"},
	}

	if err := instancesEnable(ctx, s, "bad", "tito", m); err != nil {
		t.Fatalf("instancesEnable: %v", err)
	}

	got, err := provision.GetManifest(ctx, s, "bad", "tito")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if got.App != m.App || got.Domain != m.Domain || got.Pool != m.Pool ||
		got.Channel != m.Channel || len(got.Regions) != 1 || got.Regions[0] != "ie" ||
		len(got.Seed) != 2 || got.Seed[0] != "seed" || got.Seed[1] != "-v" {
		t.Errorf("GetManifest after instancesEnable mismatch: got %+v, want %+v", got, m)
	}

	// Re-running with a changed pool must update the manifest in place — a
	// CAS upsert, not a create-only write (the "carlos env set" pattern
	// spec §3.1 names).
	m.Pool = "other"
	if err := instancesEnable(ctx, s, "bad", "tito", m); err != nil {
		t.Fatalf("instancesEnable (update): %v", err)
	}
	got, err = provision.GetManifest(ctx, s, "bad", "tito")
	if err != nil {
		t.Fatalf("GetManifest after update: %v", err)
	}
	if got.Pool != "other" {
		t.Errorf("Pool after update = %q, want %q", got.Pool, "other")
	}
}

func TestParseSeed(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"seed", []string{"seed"}},
		{"seed -v", []string{"seed", "-v"}},
		{"  seed   -v  ", []string{"seed", "-v"}},
	}
	for _, c := range cases {
		got := parseSeed(c.in)
		if len(got) != len(c.want) {
			t.Errorf("parseSeed(%q) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("parseSeed(%q) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}
