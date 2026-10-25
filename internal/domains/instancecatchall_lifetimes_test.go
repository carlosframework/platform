package domains_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The catch-all alias pass under the box's real wiring: the lifetime judge
// rides in provision.WithLifetimes, as fastConvergeLoop and instancesLoop
// arm it, and ReconcileAliases reads it back through
// domains.InstanceObserverFrom (final review F3).
func TestInstanceCatchallAliasesUnderTheLifetimeJudge(t *testing.T) {
	put := func(t *testing.T, s release.Store, key string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	slot := func(t *testing.T, s release.Store, host, state string) {
		t.Helper()
		if _, err := provision.WriteHostIncarnation(ctx, s, host, provision.HostIncarnation{Incarnation: 1, State: state, Account: "bab", App: "shop"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	record := func(t *testing.T, s release.Store, host string) {
		t.Helper()
		put(t, s, provision.RecordKey("bab", "shop", host), provision.Record{Schema: 1, Host: host, Slug: "team",
			App: "shop", Account: "bab", Channel: "stable", Incarnation: 1, CreatedAt: time.Now().UTC()})
	}
	world := func(t *testing.T) (release.Store, *registry.Registry) {
		t.Helper()
		s := dirStore(t)
		put(t, s, domains.ClaimKey("shop.example.com"), domains.Claim{Schema: 1, Host: "shop.example.com", Account: "bab", App: "site"})
		put(t, s, domains.ClaimKey("*.shop.example.com"), domains.Claim{Schema: 1, Host: "*.shop.example.com", Account: "bab", App: "shop", Instances: true})
		slot(t, s, "team.new.example.com", provision.SlotLive)
		record(t, s, "team.new.example.com")
		reg := regWith(t, registry.Route{Host: "team.new.example.com", Slug: "team", App: "shop", Account: "bab", Kind: "instance", Status: "ready"})
		if err := reg.SetProvisioned("team.new.example.com", true); err != nil {
			t.Fatal(err)
		}
		return s, reg
	}
	alias := func(t *testing.T, reg *registry.Registry) string {
		t.Helper()
		as, err := reg.ListAliases()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range as {
			if a.Alias == "team.shop.example.com" {
				return a.Host
			}
		}
		return ""
	}
	pass := func(t *testing.T, judged bool, s release.Store, reg *registry.Registry) {
		t.Helper()
		c := ctx
		if judged {
			c = provision.WithLifetimes(ctx, provision.NewLifetimeJudge())
		}
		if err := domains.ReconcileAliases(c, s, reg, time.Now, nil, nil); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("a stale body keeps the live instance's name", func(t *testing.T) {
		s, reg := world(t)
		pass(t, true, s, reg)
		if got := alias(t, reg); got != "team.new.example.com" {
			t.Fatalf("precondition: the name derives, got %q", got)
		}
		// The old lifetime of team.old.example.com is retired; its body is
		// the late stale body the plan permits.
		slot(t, s, "team.old.example.com", provision.SlotRetired)
		record(t, s, "team.old.example.com")
		pass(t, true, s, reg)
		if got := alias(t, reg); got != "team.new.example.com" {
			t.Fatalf("judged, a stale body removed the name: alias -> %q", got)
		}
		// With no judge (claims on, or before the cutover) it is today's
		// key count: two keys share the label and the name goes.
		pass(t, false, s, reg)
		if got := alias(t, reg); got != "" {
			t.Fatalf("unjudged, the shared label kept its name: alias -> %q", got)
		}
	})
	t.Run("a corrupt body keeps the name as it is", func(t *testing.T) {
		s, reg := world(t)
		pass(t, true, s, reg)
		if _, err := s.Put(ctx, provision.RecordKey("bab", "shop", "team.old.example.com"), []byte("{not a record"), ""); err != nil {
			t.Fatal(err)
		}
		pass(t, true, s, reg)
		if got := alias(t, reg); got != "team.new.example.com" {
			t.Fatalf("judged, a corrupt body removed the name: alias -> %q", got)
		}
	})
}
