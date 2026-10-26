//go:build linux

package layout

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// #338, production-wired: the layout pass nests a host whose platform alias
// (the domains pass's apex mint, which copies the host's socket) names the
// host's flat socket. After the move the alias names the nested socket,
// after the revert the flat one again, and after a crash and recovery the
// nested one. Another account's alias on the same path never moves.
func TestConvergeCarriesThePlatformAliasWithTheHost(t *testing.T) {
	const apex, foreign = "shop.abc.example.com", "shop.xyz.example.com"
	setup := func(t *testing.T) (*Pass, string) {
		t.Helper()
		p, _ := box(t)
		rt, err := p.Registry.Get(host)
		if err != nil || rt == nil {
			t.Fatal(rt, err)
		}
		owned := *rt
		owned.App, owned.Account = "shop", "abc"
		flat := owned.Socket
		for _, row := range []registry.Route{
			owned,
			{Host: apex, Kind: "instance", App: "shop", Account: "abc", Platform: true, Socket: flat, Status: "ready"},
			{Host: foreign, Kind: "instance", App: "shop", Account: "xyz", Platform: true, Socket: flat, Status: "ready"},
		} {
			if err := p.Registry.Upsert(row); err != nil {
				t.Fatal(err)
			}
		}
		return p, flat
	}
	aliasAt := func(t *testing.T, p *Pass, h string) string {
		t.Helper()
		rt, err := p.Registry.Get(h)
		if err != nil || rt == nil {
			t.Fatal(rt, err)
		}
		return rt.Socket
	}

	t.Run("converge and revert", func(t *testing.T) {
		p, flat := setup(t)
		if r := byHost(t, p.Converge(context.Background(), ModeNested))[host]; r.Outcome != "migrated" {
			t.Fatalf("converge: %+v", r)
		}
		nested := endpoints(t, p, host, ModeNested).Socket
		if got := aliasAt(t, p, apex); got != nested {
			t.Errorf("alias after nesting = %q, want %q", got, nested)
		}
		if got := aliasAt(t, p, foreign); got != flat {
			t.Errorf("another account's alias moved to %q", got)
		}
		if r := byHost(t, p.Converge(context.Background(), ModeFlat))[host]; r.Outcome != "reverted" {
			t.Fatalf("revert: %+v", r)
		}
		if got := aliasAt(t, p, apex); got != flat {
			t.Errorf("alias after the revert = %q, want %q", got, flat)
		}
	})

	t.Run("recovery", func(t *testing.T) {
		p, flat := setup(t)
		p.abortAt = "after-files"
		p.Converge(context.Background(), ModeNested)
		p.abortAt = ""
		if got := aliasAt(t, p, apex); got != flat {
			t.Fatalf("alias moved before the row: %q", got)
		}
		if r := byHost(t, p.Recover(context.Background(), ""))[host]; r.Outcome != "recovered" {
			t.Fatalf("recover: %+v", r)
		}
		if got, want := aliasAt(t, p, apex), endpoints(t, p, host, ModeNested).Socket; got != want {
			t.Errorf("alias after recovery = %q, want %q", got, want)
		}
		if got := aliasAt(t, p, foreign); got != flat {
			t.Errorf("another account's alias moved to %q", got)
		}
	})
}
