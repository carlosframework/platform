package host

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// genKit is the shared setup for the generation-poll tests: a directory
// store standing in for the deployment bucket, and a context. No registry
// — genPollPass takes routes, not a *registry.Registry, precisely so these
// tests need no bolt database (the loop does its own reg.List()).
func genKit(t *testing.T) (context.Context, release.Store) {
	t.Helper()
	return context.Background(), release.NewDirStore(t.TempDir())
}

// execRoute is the socket-exec instance shape appconfig.ExecConfigApps
// accepts (execSyncable): a non-platform, ready instance with a socket
// upstream. Field-for-field the fixture shape syncexec_test.go uses, so a
// change to the predicates fails these tests for the same reason it fails
// appconfig's.
func execRoute(host, acct, app string) registry.Route {
	return registry.Route{
		Host: host, Kind: "instance", App: app, Account: acct,
		Status: "ready", Socket: "/run/carlos/" + host + ".sock",
	}
}

// genEtag reads the app's generation etag straight from the store, so a
// test can assert the cache holds what the bucket actually reports rather
// than a value the test made up.
func genEtag(t *testing.T, ctx context.Context, s release.Store, acct, app string) string {
	t.Helper()
	_, etag, err := s.Get(ctx, appconfig.GenKey(acct, app))
	if err != nil {
		t.Fatalf("read generation %s/%s: %v", acct, app, err)
	}
	return etag
}

func touch(t *testing.T, ctx context.Context, s release.Store, acct, app string) {
	t.Helper()
	if err := appconfig.TouchGeneration(ctx, s, acct, app); err != nil {
		t.Fatalf("TouchGeneration %s/%s: %v", acct, app, err)
	}
}

// failingKeyStore fails Get for exactly one key — a transient bucket blip
// against a single app's generation object while every other key in the
// same pass resolves normally (the shape an S3 503 against one object
// takes). Same wrapper appconfig's syncexec_test.go uses, for the same
// reason.
type failingKeyStore struct {
	release.Store
	failKey string
	err     error
}

func (f *failingKeyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.failKey {
		return nil, "", f.err
	}
	return f.Store.Get(ctx, key)
}

func TestGenPollPassFirstSightIsSilent(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	changed, errs := genPollPass(ctx, routes, s, cache)
	if changed {
		t.Fatal("first sight of an app must not trigger a sync (boot would re-bounce the world)")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	want := genEtag(t, ctx, s, "bab", "eleven")
	if got := cache[[2]string{"bab", "eleven"}]; got != want {
		t.Fatalf("cache etag = %q, want the store's %q", got, want)
	}
}

func TestGenPollPassUnchangedIsSilent(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	genPollPass(ctx, routes, s, cache)
	changed, errs := genPollPass(ctx, routes, s, cache)
	if changed {
		t.Fatal("an unmoved generation etag must not trigger a sync")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
}

func TestGenPollPassTouchedGenerationTriggersSync(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache)

	touch(t, ctx, s, "bab", "eleven")
	changed, errs := genPollPass(ctx, routes, s, cache)
	if !changed {
		t.Fatal("a moved generation etag must trigger a sync")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	want := genEtag(t, ctx, s, "bab", "eleven")
	if got := cache[[2]string{"bab", "eleven"}]; got != want {
		t.Fatalf("cache etag = %q, want the new %q (a stale cache would re-sync forever)", got, want)
	}
	if changed, _ := genPollPass(ctx, routes, s, cache); changed {
		t.Fatal("the pass after a change must be silent again")
	}
}

func TestGenPollPassAbsentGenerationStaysSilent(t *testing.T) {
	ctx, s := genKit(t)
	// No touch at all: an app last written by a pre-generation CLI. Legal
	// forever — the hourly configSyncLoop is its floor.
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	for i := range 2 {
		changed, errs := genPollPass(ctx, routes, s, cache)
		if changed {
			t.Fatalf("pass %d: an app with no generation object must never trigger a sync", i)
		}
		if len(errs) != 0 {
			t.Fatalf("pass %d: absent is not a read error: %v", i, errs)
		}
	}
	if got := cache[[2]string{"bab", "eleven"}]; got != genAbsent {
		t.Fatalf("cache = %q, want the known-absent sentinel %q", got, genAbsent)
	}
}

func TestGenPollPassAbsentToPresentTriggersSync(t *testing.T) {
	ctx, s := genKit(t)
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache) // records known-absent

	touch(t, ctx, s, "bab", "eleven") // the app's first ever config write
	changed, errs := genPollPass(ctx, routes, s, cache)
	if !changed {
		t.Fatal("absent -> present is the first write to an old app: it must sync")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
}

func TestGenPollPassOneChangedAppSyncsOnce(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	touch(t, ctx, s, "bab", "titogo")
	routes := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, s, cache)

	touch(t, ctx, s, "bab", "titogo")
	changed, errs := genPollPass(ctx, routes, s, cache)
	if !changed {
		t.Fatal("one moved app in the set must report the pass as changed")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	// One flag for the whole pass: the caller runs ONE SyncExec, which
	// resolves every app itself. The unchanged app's cache entry must be
	// carried forward untouched so it doesn't re-fire next tick.
	if got, want := cache[[2]string{"bab", "eleven"}], genEtag(t, ctx, s, "bab", "eleven"); got != want {
		t.Fatalf("unchanged app's cache = %q, want %q", got, want)
	}
	if changed, _ := genPollPass(ctx, routes, s, cache); changed {
		t.Fatal("the next pass must be silent for both apps")
	}
}

func TestGenPollPassDropsVanishedApps(t *testing.T) {
	ctx, s := genKit(t)
	touch(t, ctx, s, "bab", "eleven")
	touch(t, ctx, s, "bab", "titogo")
	both := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	one := both[:1]
	cache := map[[2]string]string{}
	genPollPass(ctx, both, s, cache)

	genPollPass(ctx, one, s, cache) // titogo's route is gone
	if _, ok := cache[[2]string{"bab", "titogo"}]; ok {
		t.Fatal("a route that left the registry must leave no cache entry behind")
	}
	// The proof that dropping matters: while the app was unrouted its
	// config moved. Re-adding the route must record silently (first sight
	// again), not fire a sync off a remembered etag — a route being
	// re-added already gets fresh config from the spawn path.
	touch(t, ctx, s, "bab", "titogo")
	changed, errs := genPollPass(ctx, both, s, cache)
	if changed {
		t.Fatal("a re-added app is a first sight, not a change")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
}

func TestGenPollPassReadErrorLeavesCacheAndKeepsGoing(t *testing.T) {
	ctx, dir := genKit(t)
	touch(t, ctx, dir, "bab", "eleven")
	touch(t, ctx, dir, "bab", "titogo")
	routes := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	cache := map[[2]string]string{}
	genPollPass(ctx, routes, dir, cache)
	elevenEtag := cache[[2]string{"bab", "eleven"}]

	// eleven's generation object goes unreadable; titogo's moves.
	boom := errors.New("bucket said no")
	s := &failingKeyStore{Store: dir, failKey: appconfig.GenKey("bab", "eleven"), err: boom}
	touch(t, ctx, dir, "bab", "titogo")

	changed, errs := genPollPass(ctx, routes, s, cache)
	if !changed {
		t.Fatal("one app failing must not stop the others being evaluated")
	}
	if len(errs) != 1 {
		t.Fatalf("read errors = %v, want exactly one (aggregated into one log line per pass)", errs)
	}
	if !errors.Is(errs[0], boom) {
		t.Fatalf("read error = %v, want it to wrap %v", errs[0], boom)
	}
	if got := cache[[2]string{"bab", "eleven"}]; got != elevenEtag {
		t.Fatalf("unreadable app's cache = %q, want it untouched at %q (a cleared entry would re-fire on recovery)", got, elevenEtag)
	}
}
