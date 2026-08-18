package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// wakeSidecarRoute is sidecarRoute (restart_test.go) with Slug set — the
// field a sidecar route carries its short name on (registry.Route.Slug's
// doc comment; provision's reconciler stamps it from the sidecar record).
// sidecarWakePass keys entirely off it, so a fixture that omits it is
// useless here even though restart_test.go's sidecarRoute never needed it.
func wakeSidecarRoute(host, acct, app, slug string) registry.Route {
	rt := sidecarRoute(host, acct, app)
	rt.Slug = slug
	return rt
}

// touchSidecarWake writes a sidecar-wake object directly, standing in for
// the console door Task 12 has not built yet on this branch — exactly the
// role racingRestartPutStore's raw JSON plays in restartgen_test.go. Every
// call produces a BYTE-DIFFERENT body (an incrementing generation), because
// DirStore's etag is content-derived and a byte-identical rewrite would not
// move it.
func touchSidecarWake(t *testing.T, ctx context.Context, s release.Store, acct, app, name string, gen int) {
	t.Helper()
	body, err := json.Marshal(release.SidecarWake{
		Schema: 1, Generation: gen, At: "2026-08-17T23:05:00Z",
		By: "member:bdm", Reason: "test wake",
	})
	if err != nil {
		t.Fatalf("marshal sidecar wake: %v", err)
	}
	key := release.SidecarWakeKey(acct, app, name)
	_, etag, err := s.Get(ctx, key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read sidecar wake %s: %v", key, err)
	}
	if errors.Is(err, os.ErrNotExist) {
		etag = ""
	}
	if _, err := s.Put(ctx, key, body, etag); err != nil {
		t.Fatalf("put sidecar wake %s: %v", key, err)
	}
}

func TestSidecarWakePassEtagMoveWakesExactlyThatSidecar(t *testing.T) {
	ctx, s := genKit(t)
	routes := []registry.Route{
		wakeSidecarRoute("bot.eleven.sidecar.internal", "bdm", "eleven", "bot"),
		wakeSidecarRoute("other.eleven.sidecar.internal", "bdm", "eleven", "other"),
	}
	cache := map[[3]string]string{}
	// Seed: first sight of both, silently.
	sidecarWakePass(ctx, routes, s, cache, nil)

	touchSidecarWake(t, ctx, s, "bdm", "eleven", "bot", 1)
	var woken []string
	wake := func(rt registry.Route) error { woken = append(woken, rt.Host); return nil }
	got, errs := sidecarWakePass(ctx, routes, s, cache, wake)
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if !slices.Equal(got, []string{"bot.eleven.sidecar.internal"}) {
		t.Fatalf("sidecarWakePass returned %v, want exactly the moved sidecar", got)
	}
	if !slices.Equal(woken, []string{"bot.eleven.sidecar.internal"}) {
		t.Fatalf("woken = %v, want exactly the named sidecar and nothing else", woken)
	}
}

func TestSidecarWakePassUnchangedEtagWakesNothing(t *testing.T) {
	ctx, s := genKit(t)
	routes := []registry.Route{wakeSidecarRoute("bot.eleven.sidecar.internal", "bdm", "eleven", "bot")}
	touchSidecarWake(t, ctx, s, "bdm", "eleven", "bot", 1)
	cache := map[[3]string]string{}
	sidecarWakePass(ctx, routes, s, cache, nil) // seed

	var woken []string
	wake := func(rt registry.Route) error { woken = append(woken, rt.Host); return nil }
	got, errs := sidecarWakePass(ctx, routes, s, cache, wake)
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if len(got) != 0 || len(woken) != 0 {
		t.Fatalf("unchanged etag woke %v (returned %v), want none", woken, got)
	}
}

// TestSidecarWakePassFirstSightDoesNotReplay is the no-replay-on-absence
// rule: an unseeded cache must not treat "I have never looked at this
// before" as movement, or every agent restart would wake every sidecar
// this app has ever asked to wake — a thundering herd on boot.
func TestSidecarWakePassFirstSightDoesNotReplay(t *testing.T) {
	ctx, s := genKit(t)
	// Wake object already exists BEFORE this box ever looks — the shape a
	// long-lived wake request or a box that just (re)started sees.
	touchSidecarWake(t, ctx, s, "bdm", "eleven", "bot", 1)
	routes := []registry.Route{wakeSidecarRoute("bot.eleven.sidecar.internal", "bdm", "eleven", "bot")}
	cache := map[[3]string]string{}

	var woken []string
	wake := func(rt registry.Route) error { woken = append(woken, rt.Host); return nil }
	got, errs := sidecarWakePass(ctx, routes, s, cache, wake)
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if len(got) != 0 || len(woken) != 0 {
		t.Fatalf("first sight woke %v (returned %v) — a box that just started must not replay every past wake", woken, got)
	}
	want := touchedEtag(t, ctx, s, "bdm", "eleven", "bot")
	if got := cache[[3]string{"bdm", "eleven", "bot"}]; got != want {
		t.Fatalf("cache etag = %q, want the store's %q", got, want)
	}

	// A SECOND wake request after the seed IS movement.
	touchSidecarWake(t, ctx, s, "bdm", "eleven", "bot", 2)
	got, errs = sidecarWakePass(ctx, routes, s, cache, wake)
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if !slices.Equal(got, []string{"bot.eleven.sidecar.internal"}) || !slices.Equal(woken, []string{"bot.eleven.sidecar.internal"}) {
		t.Fatalf("second request returned %v, woken %v, want the sidecar woken exactly once", got, woken)
	}
}

func touchedEtag(t *testing.T, ctx context.Context, s release.Store, acct, app, name string) string {
	t.Helper()
	_, etag, err := s.Get(ctx, release.SidecarWakeKey(acct, app, name))
	if err != nil {
		t.Fatalf("read sidecar wake: %v", err)
	}
	return etag
}

// TestSidecarWakePassReadErrorDoesNotSuppressOthers: a transient read
// failure against one sidecar's wake object must not blind the pass to a
// real move on a different one in the same tick.
func TestSidecarWakePassReadErrorDoesNotSuppressOthers(t *testing.T) {
	ctx, s0 := genKit(t)
	routes := []registry.Route{
		wakeSidecarRoute("bot.eleven.sidecar.internal", "bdm", "eleven", "bot"),
		wakeSidecarRoute("worker.titogo.sidecar.internal", "bdm", "titogo", "worker"),
	}
	cache := map[[3]string]string{}
	sidecarWakePass(ctx, routes, s0, cache, nil) // seed both, absent

	touchSidecarWake(t, ctx, s0, "bdm", "eleven", "bot", 1)
	touchSidecarWake(t, ctx, s0, "bdm", "titogo", "worker", 1)
	failing := &failingKeyStore{Store: s0, failKey: release.SidecarWakeKey("bdm", "eleven", "bot"), err: errors.New("bucket blip")}

	var woken []string
	wake := func(rt registry.Route) error { woken = append(woken, rt.Host); return nil }
	got, errs := sidecarWakePass(ctx, routes, failing, cache, wake)
	if len(errs) != 1 {
		t.Fatalf("errs = %v, want exactly one (the failing key)", errs)
	}
	if !slices.Equal(got, []string{"worker.titogo.sidecar.internal"}) || !slices.Equal(woken, []string{"worker.titogo.sidecar.internal"}) {
		t.Fatalf("returned %v, woken %v, want only the unaffected sidecar moved", got, woken)
	}
}

// TestSidecarWakePassIgnoresUnservedSidecar: a wake object naming a sidecar
// this box does not serve is never even read, let alone acted on or
// reported as an error — the pass only ever asks about routes this box
// actually has.
func TestSidecarWakePassIgnoresUnservedSidecar(t *testing.T) {
	ctx, s := genKit(t)
	// A wake request for a sidecar this box has no route for at all.
	touchSidecarWake(t, ctx, s, "bdm", "eleven", "ghost", 1)
	routes := []registry.Route{wakeSidecarRoute("bot.eleven.sidecar.internal", "bdm", "eleven", "bot")}
	cache := map[[3]string]string{}
	sidecarWakePass(ctx, routes, s, cache, nil) // seed

	touchSidecarWake(t, ctx, s, "bdm", "eleven", "ghost", 2) // "ghost" moves again
	var woken []string
	wake := func(rt registry.Route) error { woken = append(woken, rt.Host); return nil }
	got, errs := sidecarWakePass(ctx, routes, s, cache, wake)
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if len(got) != 0 || len(woken) != 0 {
		t.Fatalf("an unserved sidecar's wake object produced %v (woken %v), want none", got, woken)
	}
	if _, ok := cache[[3]string{"bdm", "eleven", "ghost"}]; ok {
		t.Fatal("a sidecar this box does not serve must never appear in its cache")
	}
}

// TestSidecarWakePassIgnoresNonSidecarRouteWithMatchingSlug: Slug is not a
// sidecar-only field (registry.Route.Slug's doc comment — it is the
// app-account short name usable on a root domain, stamped on ordinary
// routes too), so an ordinary instance route that happens to carry the same
// Slug as a real sidecar name must never be mistaken for that sidecar and
// must never trigger a read of, or a wake from, its wake object.
func TestSidecarWakePassIgnoresNonSidecarRouteWithMatchingSlug(t *testing.T) {
	ctx, s := genKit(t)
	touchSidecarWake(t, ctx, s, "bdm", "eleven", "bot", 1)
	notSidecar := execRoute("app.example.com", "bdm", "eleven")
	notSidecar.Slug = "bot" // same name a sidecar could carry, wrong Kind
	routes := []registry.Route{notSidecar}
	cache := map[[3]string]string{}

	var woken []string
	wake := func(rt registry.Route) error { woken = append(woken, rt.Host); return nil }
	got, errs := sidecarWakePass(ctx, routes, s, cache, wake)
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if len(got) != 0 || len(woken) != 0 {
		t.Fatalf("a non-sidecar route with a matching Slug produced %v (woken %v), want none", got, woken)
	}
	if len(cache) != 0 {
		t.Fatalf("cache = %v, want empty — a non-sidecar route must never seed a sidecar cache entry", cache)
	}
}
