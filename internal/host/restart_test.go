package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// restartEtag reads an app's restart-generation etag straight from the store,
// so a test asserts on what the bucket actually reports rather than a value it
// made up.
func restartEtag(t *testing.T, ctx context.Context, s release.Store, acct, app string) string {
	t.Helper()
	_, etag, err := s.Get(ctx, release.RestartGenKey(acct, app))
	if err != nil {
		t.Fatalf("read restart generation %s/%s: %v", acct, app, err)
	}
	return etag
}

// askRestart is a member's `carlos restart` landing in the bucket: the one
// write the whole feature turns on.
func askRestart(t *testing.T, ctx context.Context, s release.Store, acct, app string) {
	t.Helper()
	if err := release.TouchRestartGen(ctx, s, acct, app); err != nil {
		t.Fatalf("TouchRestartGen %s/%s: %v", acct, app, err)
	}
}

// namedUnitRoute is the addr-backed, operator-named-unit shape issue #110
// added and #113's second case is about: a console. Only the ROOT pass can
// cycle it.
func namedUnitRoute(host, acct, app, unit string) registry.Route {
	rt := execRoute(host, acct, app)
	rt.Socket = ""
	rt.Addr = "127.0.0.1:9000"
	rt.Unit = unit
	return rt
}

// recordingRestart is the root pass's dispatch seam: every host it was asked
// to cycle, in order, plus an optional per-host failure.
type recordingRestart struct {
	hosts []string
	fail  map[string]error
}

func (r *recordingRestart) fn(host string) error {
	r.hosts = append(r.hosts, host)
	if err, ok := r.fail[host]; ok {
		return err
	}
	return nil
}

// ---- the agent's sweep -------------------------------------------------------

func TestRestartGenPassFirstSightIsSilent(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven") // requested before this box ever looked
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	moved, errs := restartGenPass(ctx, routes, s, cache)
	if len(moved) != 0 {
		t.Fatalf("first sight moved %v — a box that has just started must not cycle everything it serves", moved)
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if got, want := cache[[2]string{"bab", "eleven"}], restartEtag(t, ctx, s, "bab", "eleven"); got != want {
		t.Fatalf("cache etag = %q, want the store's %q", got, want)
	}
}

func TestRestartGenPassMovementAsksOnce(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "eleven"), // same app, two routes
	}
	cache := map[[2]string]string{}
	restartGenPass(ctx, routes, s, cache) // baseline

	askRestart(t, ctx, s, "bab", "eleven")
	moved, errs := restartGenPass(ctx, routes, s, cache)
	if len(errs) != 0 {
		t.Fatalf("unexpected read errors: %v", errs)
	}
	if len(moved) != 1 || moved[0] != [2]string{"bab", "eleven"} {
		t.Fatalf("moved = %v, want exactly one app entry (one request, one ask)", moved)
	}
	if moved, _ := restartGenPass(ctx, routes, s, cache); len(moved) != 0 {
		t.Fatalf("the pass after a request moved %v — a stale cache would ask forever", moved)
	}
}

func TestRestartGenPassAbsentStaysSilentAndFirstRequestMoves(t *testing.T) {
	ctx, s := genKit(t)
	routes := []registry.Route{execRoute("a.example.com", "bab", "eleven")}
	cache := map[[2]string]string{}

	// An app nobody has ever restarted: absent, legal, forever.
	for i := range 2 {
		moved, errs := restartGenPass(ctx, routes, s, cache)
		if len(moved) != 0 {
			t.Fatalf("pass %d: an app with no restart generation moved %v", i, moved)
		}
		if len(errs) != 0 {
			t.Fatalf("pass %d: absent is not a read error: %v", i, errs)
		}
	}
	if got := cache[[2]string{"bab", "eleven"}]; got != genAbsent {
		t.Fatalf("cache = %q, want the known-absent sentinel %q", got, genAbsent)
	}

	// Its FIRST ever request: absent -> present is movement, or the very first
	// `carlos restart` for an app would be the one that never works.
	askRestart(t, ctx, s, "bab", "eleven")
	moved, _ := restartGenPass(ctx, routes, s, cache)
	if len(moved) != 1 {
		t.Fatalf("absent -> present moved %v, want the app", moved)
	}
}

func TestRestartGenPassReadErrorLeavesCacheAndKeepsGoing(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven")
	askRestart(t, ctx, s, "bab", "titogo")
	routes := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	cache := map[[2]string]string{}
	restartGenPass(ctx, routes, s, cache)
	before := cache[[2]string{"bab", "eleven"}]

	askRestart(t, ctx, s, "bab", "titogo") // a real request on the app that CAN be read
	blip := &failingKeyStore{Store: s, failKey: release.RestartGenKey("bab", "eleven"), err: errors.New("503 slow down")}
	moved, errs := restartGenPass(ctx, routes, blip, cache)
	if len(errs) != 1 {
		t.Fatalf("read errors = %v, want exactly one", errs)
	}
	if len(moved) != 1 || moved[0] != [2]string{"bab", "titogo"} {
		t.Fatalf("moved = %v, want only the readable app — one bad object must not stop the pass", moved)
	}
	if got := cache[[2]string{"bab", "eleven"}]; got != before {
		t.Fatalf("cache for the unreadable app = %q, want it untouched at %q (a cleared entry is a bogus first sight)", got, before)
	}
}

func TestRestartGenPassDropsVanishedApps(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven")
	both := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "titogo"),
	}
	cache := map[[2]string]string{}
	restartGenPass(ctx, both, s, cache)

	restartGenPass(ctx, both[:1], s, cache) // titogo's route is gone
	if _, ok := cache[[2]string{"bab", "titogo"}]; ok {
		t.Fatal("a route that left the box kept its cache entry")
	}
	moved, _ := restartGenPass(ctx, both, s, cache) // and comes back
	if len(moved) != 0 {
		t.Fatalf("a re-added app moved %v, want a silent first sight", moved)
	}
}

// TestRestartGenPassIgnoresNonAdoptableRoutes: the membership predicate is
// release.Adoptable, the same one the adopt pass moves. A platform alias
// shares its canonical route's process, and a mid-provision route must not be
// disturbed — neither is an app this box should be reading a restart signal
// for.
func TestRestartGenPassIgnoresNonAdoptableRoutes(t *testing.T) {
	ctx, s := genKit(t)
	alias := execRoute("alias.oncarlos.com", "bab", "eleven")
	alias.Platform = true
	pending := execRoute("new.example.com", "bab", "titogo")
	pending.Status = "creating"

	cache := map[[2]string]string{}
	restartGenPass(ctx, []registry.Route{alias, pending}, s, cache)
	if len(cache) != 0 {
		t.Fatalf("cache = %v, want empty (neither route is adoptable)", cache)
	}
}

// ---- the agent's own children ------------------------------------------------

func TestBounceExecRoutesCyclesOnlyWhatRootCannot(t *testing.T) {
	moved := [][2]string{{"bab", "eleven"}}
	routes := []registry.Route{
		execRoute("exec.example.com", "bab", "eleven"),                            // the agent's child
		unitRoute("unit.example.com", "bab", "eleven"),                            // carlos-app@ — root's
		namedUnitRoute("console.example.com", "bab", "eleven", "console.service"), // #110 — root's
		execRoute("other.example.com", "bab", "titogo"),                           // a different app
	}
	var bounced []string
	n := bounceExecRoutes(routes, moved, func(h string) bool {
		bounced = append(bounced, h)
		return true
	})
	if n != 1 || !slices.Equal(bounced, []string{"exec.example.com"}) {
		t.Fatalf("bounced %v (n=%d), want only the exec-backed route of the moved app", bounced, n)
	}
}

// TestBounceExecRoutesReachesAWarmHibernator: a hibernate-flagged route is
// included on purpose. Bounce cannot start anything, so a SLEEPING instance is
// untouched — but a warm one is exactly the wedged instance `carlos restart`
// exists for, and leaving it serving would be the feature failing at its own
// headline case.
func TestBounceExecRoutesReachesAWarmHibernator(t *testing.T) {
	rt := execRoute("warm.example.com", "bab", "eleven")
	rt.Hibernate = true
	var bounced []string
	// The activator's own contract: false when not awake, true when it stopped
	// something. Here it is awake.
	bounceExecRoutes([]registry.Route{rt}, [][2]string{{"bab", "eleven"}}, func(h string) bool {
		bounced = append(bounced, h)
		return true
	})
	if !slices.Equal(bounced, []string{"warm.example.com"}) {
		t.Fatalf("bounced %v, want the warm hibernator", bounced)
	}
}

func TestBounceExecRoutesWithoutAnActivator(t *testing.T) {
	routes := []registry.Route{execRoute("exec.example.com", "bab", "eleven")}
	if n := bounceExecRoutes(routes, [][2]string{{"bab", "eleven"}}, nil); n != 0 {
		t.Fatalf("bounced %d with no activator armed, want 0 and no panic", n)
	}
}

// ---- the root pass -----------------------------------------------------------

func marksOf(t *testing.T, path string) *restartMarks {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read marks: %v", err)
	}
	m := &restartMarks{}
	if err := json.Unmarshal(raw, m); err != nil {
		t.Fatalf("decode marks %s: %v", raw, err)
	}
	return m
}

// TestRestartPassSeedsWithoutReplaying is the expensive lesson this repo has
// already paid for once: a box that has never recorded a baseline records one
// and restarts NOTHING. Every app on a freshly upgraded box has a restart
// generation the moment anyone has ever used the verb, and cycling them all on
// the first pass would take the box out.
func TestRestartPassSeedsWithoutReplaying(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven")
	askRestart(t, ctx, s, "bab", "titogo")
	routes := []registry.Route{
		unitRoute("a.example.com", "bab", "eleven"),
		unitRoute("b.example.com", "bab", "titogo"),
	}
	path := filepath.Join(t.TempDir(), "restart-marks.json")
	rec := &recordingRestart{}

	restartPass(ctx, routes, s, path, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("the seeding pass cycled %v, want nothing", rec.hosts)
	}
	m := marksOf(t, path)
	if len(m.Apps) != 2 {
		t.Fatalf("marks = %v, want both apps baselined", m.Apps)
	}
	// And the very next pass is a quiet one, not a replay.
	restartPass(ctx, routes, s, path, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("the pass after seeding cycled %v, want nothing", rec.hosts)
	}
}

// TestRestartPassCyclesOnMovement is the feature working: baseline, request,
// dispatch — for every non-hibernating route of THAT app and no other.
func TestRestartPassCyclesOnMovement(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven")
	askRestart(t, ctx, s, "bab", "titogo")
	sleeping := unitRoute("sleep.example.com", "bab", "eleven")
	sleeping.Hibernate = true
	routes := []registry.Route{
		unitRoute("a.example.com", "bab", "eleven"),
		namedUnitRoute("console.example.com", "bab", "eleven", "console.service"),
		sleeping,
		unitRoute("z.example.com", "bab", "titogo"), // a bystander app
	}
	path := filepath.Join(t.TempDir(), "restart-marks.json")
	rec := &recordingRestart{}
	restartPass(ctx, routes, s, path, rec.fn) // baseline

	askRestart(t, ctx, s, "bab", "eleven")
	restartPass(ctx, routes, s, path, rec.fn)

	slices.Sort(rec.hosts)
	want := []string{"a.example.com", "console.example.com"}
	if !slices.Equal(rec.hosts, want) {
		t.Fatalf("cycled %v, want %v — the hibernating route must be left asleep and another app's route untouched",
			rec.hosts, want)
	}
	if got, want := marksOf(t, path).Apps[restartMarkKey("bab", "eleven")], restartEtag(t, ctx, s, "bab", "eleven"); got != want {
		t.Fatalf("mark = %q, want the etag just acted on %q", got, want)
	}
	// Idempotent: the same request is not served twice.
	rec.hosts = nil
	restartPass(ctx, routes, s, path, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("a second pass on the same generation cycled %v, want nothing", rec.hosts)
	}
}

// TestRestartPassActsOnAnAppsFirstEverRequest: under a KNOWN baseline, an app
// with no mark at all is movement, not a first sight. It has to be: the object
// only comes into existence when somebody asks, so treating "no mark yet" as
// something to seed would drop the first `carlos restart` for every app,
// forever.
func TestRestartPassActsOnAnAppsFirstEverRequest(t *testing.T) {
	ctx, s := genKit(t)
	routes := []registry.Route{unitRoute("a.example.com", "bab", "eleven")}
	path := filepath.Join(t.TempDir(), "restart-marks.json")
	rec := &recordingRestart{}

	restartPass(ctx, routes, s, path, rec.fn) // baseline: the app has no object at all
	if m := marksOf(t, path); len(m.Apps) != 0 {
		t.Fatalf("marks = %v, want no entry for an app with no restart generation", m.Apps)
	}

	askRestart(t, ctx, s, "bab", "eleven")
	restartPass(ctx, routes, s, path, rec.fn)
	if !slices.Equal(rec.hosts, []string{"a.example.com"}) {
		t.Fatalf("cycled %v, want the app's route on its first ever request", rec.hosts)
	}
}

// TestRestartPassAdvancesTheMarkOnAFailedDispatch: a restart request is a
// point-in-time event, not a desired state. A named unit that will not come
// back must be reported, not retried on every pass until the end of time.
func TestRestartPassAdvancesTheMarkOnAFailedDispatch(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{namedUnitRoute("console.example.com", "bab", "eleven", "wrong.service")}
	path := filepath.Join(t.TempDir(), "restart-marks.json")
	rec := &recordingRestart{fail: map[string]error{"console.example.com": errors.New("Unit wrong.service not loaded")}}
	restartPass(ctx, routes, s, path, rec.fn) // baseline

	askRestart(t, ctx, s, "bab", "eleven")
	restartPass(ctx, routes, s, path, rec.fn)
	if len(rec.hosts) != 1 {
		t.Fatalf("dispatched %v, want one attempt", rec.hosts)
	}
	rec.hosts = nil
	restartPass(ctx, routes, s, path, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("a failed dispatch was retried (%v) — the request must not become a standing order", rec.hosts)
	}
}

// TestRestartPassUnreadableMarksReBaseline: a wiped or corrupt marks file
// fails toward NOT restarting. The cost is one dropped request, logged and
// re-runnable; the alternative is a box that cycles everything it serves the
// moment a state file goes missing.
func TestRestartPassUnreadableMarksReBaseline(t *testing.T) {
	ctx, s := genKit(t)
	askRestart(t, ctx, s, "bab", "eleven")
	routes := []registry.Route{unitRoute("a.example.com", "bab", "eleven")}
	path := filepath.Join(t.TempDir(), "restart-marks.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &recordingRestart{}

	restartPass(ctx, routes, s, path, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("a corrupt marks file cycled %v, want nothing", rec.hosts)
	}
	if got, want := marksOf(t, path).Apps[restartMarkKey("bab", "eleven")], restartEtag(t, ctx, s, "bab", "eleven"); got != want {
		t.Fatalf("re-baselined mark = %q, want %q", got, want)
	}
}

// ---- the handover between the two halves -------------------------------------

// TestSeedRestartMarksIsCreateOnly: the agent writes the baseline within
// seconds of starting so a request made before the root pass has ever run is
// not silently dropped — but it must never overwrite a mark the root pass has
// already advanced, or a served request would be served again.
func TestSeedRestartMarksIsCreateOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restart-marks.json")
	cache := map[[2]string]string{
		{"bab", "eleven"}: "etag-1",
		{"bab", "titogo"}: genAbsent, // never asked for: nothing to baseline
	}
	if err := seedRestartMarks(path, cache); err != nil {
		t.Fatalf("seed: %v", err)
	}
	m := marksOf(t, path)
	if len(m.Apps) != 1 || m.Apps[restartMarkKey("bab", "eleven")] != "etag-1" {
		t.Fatalf("seeded marks = %v, want only the app that has an object", m.Apps)
	}

	cache[[2]string{"bab", "eleven"}] = "etag-2"
	if err := seedRestartMarks(path, cache); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	if got := marksOf(t, path).Apps[restartMarkKey("bab", "eleven")]; got != "etag-1" {
		t.Fatalf("mark = %q after a second seed, want the original %q — seeding must never overwrite", got, "etag-1")
	}
}

// TestSeededBaselineIsWhatTheRootPassTrusts closes the handover: the agent
// seeds, a member then asks, and the root pass — running for the FIRST time,
// with no memory of its own — still cycles. Without the seed that pass would
// baseline instead and the request would vanish having been answered
// "requested".
func TestSeededBaselineIsWhatTheRootPassTrusts(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := []registry.Route{unitRoute("a.example.com", "bab", "eleven")}
	askRestart(t, ctx, s, "bab", "eleven") // an older request, already served

	// The agent's first tick: baseline in memory, baseline on disk.
	cache := map[[2]string]string{}
	restartGenPass(ctx, routes, s, cache)
	if err := seedRestartMarks(restartMarksPath(dd), cache); err != nil {
		t.Fatalf("seed: %v", err)
	}

	askRestart(t, ctx, s, "bab", "eleven") // the member types `carlos restart`
	moved, _ := restartGenPass(ctx, routes, s, cache)
	if len(moved) != 1 {
		t.Fatalf("the agent missed the request: moved = %v", moved)
	}
	rec := &recordingRestart{}
	restartPass(ctx, routes, s, restartMarksPath(dd), rec.fn)
	if !slices.Equal(rec.hosts, []string{"a.example.com"}) {
		t.Fatalf("the first root pass cycled %v, want the requested route", rec.hosts)
	}
}
