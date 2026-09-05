package host

// The box half of a narrowed restart (discussion #16): that a request naming
// one route cycles one route, that the rules restart.go pays for — seed
// don't replay, never wake a sleeper, one cycle per host per pass — survive
// the narrowing, and that a selector this build cannot read cycles NOTHING.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// askScoped is a member's `carlos restart --host/--environment` landing in the
// bucket.
func askScoped(t *testing.T, ctx context.Context, s release.Store, acct, app, kind, value string) release.RestartRequest {
	t.Helper()
	req, err := release.AppendRestartScope(ctx, s, acct, app, release.RestartScope{Kind: kind, Value: value})
	if err != nil {
		t.Fatalf("AppendRestartScope %s/%s (%s %s): %v", acct, app, kind, value, err)
	}
	return req
}

// envRoute is a unit-backed instance bound to a named config bundle — the
// shape `--environment` exists for, and the shape only the root pass can
// cycle.
func envRoute(host, acct, app, env string) registry.Route {
	rt := unitRoute(host, acct, app)
	rt.Environment = env
	return rt
}

// titogoRoutes is the fixture the whole discussion is about, small: one app,
// several routes, two bundles between them, one on nothing.
func titogoRoutes() []registry.Route {
	return []registry.Route{
		envRoute("connect.example.com", "bab", "titogo", "relay"),
		envRoute("relay2.example.com", "bab", "titogo", "relay"),
		envRoute("platform.example.com", "bab", "titogo", "router"),
		unitRoute("bill.example.com", "bab", "titogo"),
	}
}

// ---- the agent's sweep -------------------------------------------------------

// TestRestartScopePassFirstSightIsSilent: a box that has never looked records
// where the log stands and asks for nothing. Without this, a box coming up
// after a request would cycle for it a second time — and a box whose memory
// was lost would cycle for every request still in the log.
func TestRestartScopePassFirstSightIsSilent(t *testing.T) {
	ctx, s := genKit(t)
	askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeHost, "bill.example.com")
	cache := map[[2]string]string{}
	work, errs := restartScopePass(ctx, titogoRoutes(), s, cache)
	if len(work) != 0 || len(errs) != 0 {
		t.Fatalf("first sight asked for %v (errs %v) — it must only record", work, errs)
	}
	if len(cache) != 1 {
		t.Fatalf("cache = %v, want the app recorded", cache)
	}
}

// TestRestartScopePassCarriesEveryRequestInAWindow is why the object is a log:
// two requests between two sweeps are TWO selectors, and collapsing them into
// the last one would silently drop a restart somebody was told was requested.
func TestRestartScopePassCarriesEveryRequestInAWindow(t *testing.T) {
	ctx, s := genKit(t)
	routes := titogoRoutes()
	cache := map[[2]string]string{}
	restartScopePass(ctx, routes, s, cache) // baseline

	askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeHost, "bill.example.com")
	askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeEnvironment, "router")
	work, _ := restartScopePass(ctx, routes, s, cache)
	if len(work) != 1 || len(work[0].requests) != 2 {
		t.Fatalf("work = %+v, want one app carrying both requests", work)
	}
	hosts := scopedHosts(routes, work[0].app, work[0].requests, func(registry.Route) bool { return true })
	if !slices.Equal(hosts, []string{"bill.example.com", "platform.example.com"}) {
		t.Fatalf("addressed %v, want exactly the two named routes", hosts)
	}
	// And an unmoved log asks for nothing on the next sweep.
	if work, _ := restartScopePass(ctx, routes, s, cache); len(work) != 0 {
		t.Fatalf("an unmoved log asked for %+v", work)
	}
}

// TestScopedHostsNarrowsToTheSelector is the whole complaint, tested: one
// credential delivered to one bundle must cycle the routes reading that
// bundle, not every route the app owns.
func TestScopedHostsNarrowsToTheSelector(t *testing.T) {
	routes := titogoRoutes()
	app := [2]string{"bab", "titogo"}
	all := func(registry.Route) bool { return true }

	got := scopedHosts(routes, app, []release.RestartRequest{
		{ID: "1", Scope: release.RestartScope{Kind: release.RestartScopeEnvironment, Value: "relay"}},
	}, all)
	if !slices.Equal(got, []string{"connect.example.com", "relay2.example.com"}) {
		t.Fatalf("environment relay addressed %v, want the two relay routes and nothing else", got)
	}
	got = scopedHosts(routes, app, []release.RestartRequest{
		{ID: "1", Scope: release.RestartScope{Kind: release.RestartScopeHost, Value: "bill.example.com"}},
	}, all)
	if !slices.Equal(got, []string{"bill.example.com"}) {
		t.Fatalf("host selector addressed %v, want the one route", got)
	}
	// Another account's route with the same host is not this app's route.
	other := append(routes, envRoute("connect.example.com", "zzz", "titogo", "relay"))
	got = scopedHosts(other, app, []release.RestartRequest{
		{ID: "1", Scope: release.RestartScope{Kind: release.RestartScopeHost, Value: "connect.example.com"}},
	}, all)
	if !slices.Equal(got, []string{"connect.example.com"}) {
		t.Fatalf("addressed %v — a host must be resolved within this account and app only", got)
	}
}

// TestScopedHostsIgnoresAnUnknownSelector: the forward-compatibility rule at
// the point it matters. A `--region` invented after this binary shipped must
// address nothing here, never fall back to the app.
func TestScopedHostsIgnoresAnUnknownSelector(t *testing.T) {
	got := scopedHosts(titogoRoutes(), [2]string{"bab", "titogo"}, []release.RestartRequest{
		{ID: "1", Scope: release.RestartScope{Kind: "region", Value: "eu-west-1"}},
	}, func(registry.Route) bool { return true })
	if len(got) != 0 {
		t.Fatalf("an unreadable selector addressed %v — a box must never widen what it cannot understand", got)
	}
}

// TestScopedHostsDeduplicates: two requests naming the same route mean one
// cycle of it. A verb whose job is stopping processes must not manufacture a
// second stop out of somebody typing the same thing twice.
func TestScopedHostsDeduplicates(t *testing.T) {
	got := scopedHosts(titogoRoutes(), [2]string{"bab", "titogo"}, []release.RestartRequest{
		{ID: "1", Scope: release.RestartScope{Kind: release.RestartScopeHost, Value: "connect.example.com"}},
		{ID: "2", Scope: release.RestartScope{Kind: release.RestartScopeEnvironment, Value: "relay"}},
	}, func(registry.Route) bool { return true })
	if !slices.Equal(got, []string{"connect.example.com", "relay2.example.com"}) {
		t.Fatalf("addressed %v, want each route once", got)
	}
}

// TestBounceScopedRoutesCyclesOnlyItsOwnChildren: the agent's half reaches
// exec children and nothing else, exactly as the app-wide bounce does — the
// two halves must never cycle one process twice.
func TestBounceScopedRoutesCyclesOnlyItsOwnChildren(t *testing.T) {
	routes := []registry.Route{
		execRoute("exec.example.com", "bab", "titogo"),
		unitRoute("unit.example.com", "bab", "titogo"),
	}
	routes[0].Environment, routes[1].Environment = "relay", "relay"
	var bounced []string
	n := bounceScopedRoutes(routes, []scopedRestart{{
		app:      [2]string{"bab", "titogo"},
		requests: []release.RestartRequest{{ID: "1", Scope: release.RestartScope{Kind: release.RestartScopeEnvironment, Value: "relay"}}},
	}}, func(h string) bool { bounced = append(bounced, h); return true })
	if n != 1 || !slices.Equal(bounced, []string{"exec.example.com"}) {
		t.Fatalf("bounced %v (n=%d), want the exec child only — the unit route is root's", bounced, n)
	}
}

// TestRestartRequestLegCarriesBothSignals: an app-wide request and a narrowed
// one can land in the same poll window, and the leg that stopped at the first
// would leave the other to the hourly floor.
func TestRestartRequestLegCarriesBothSignals(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := []registry.Route{
		execRoute("a.example.com", "bab", "eleven"),
		execRoute("b.example.com", "bab", "eleven"),
	}
	routes[1].Environment = "relay"
	mem := newRestartMemory()
	var bounced []string
	bounce := func(h string) bool { bounced = append(bounced, h); return true }
	if asked := restartRequestLeg(ctx, routes, s, dd, bounce, mem); asked {
		t.Fatal("the baselining leg asked for a root pass")
	}
	askScoped(t, ctx, s, "bab", "eleven", release.RestartScopeEnvironment, "relay")
	if asked := restartRequestLeg(ctx, routes, s, dd, bounce, mem); !asked {
		t.Fatal("a narrowed request did not ask for a root pass")
	}
	if !slices.Equal(bounced, []string{"b.example.com"}) {
		t.Fatalf("bounced %v, want only the route reading relay", bounced)
	}
	if _, err := os.Stat(filepath.Join(dd, restartRequestMarker)); err != nil {
		t.Fatalf("no marker after a narrowed request: %v", err)
	}
}

// ---- the root pass -----------------------------------------------------------

// TestRestartPassCyclesOnlyTheNarrowedRoutes is the fix itself: a request
// naming one environment cycles the routes on it, and leaves the other
// seventeen production routes running.
func TestRestartPassCyclesOnlyTheNarrowedRoutes(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := titogoRoutes()
	marks := restartMarksPath(dd)

	restartPass(ctx, routes, s, marks, (&recordingRestart{}).fn) // baseline
	askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeEnvironment, "relay")
	rec := &recordingRestart{}
	restartPass(ctx, routes, s, marks, rec.fn)
	if !slices.Equal(rec.hosts, []string{"connect.example.com", "relay2.example.com"}) {
		t.Fatalf("cycled %v, want only the routes reading relay", rec.hosts)
	}
	// And the request is not served twice.
	rec2 := &recordingRestart{}
	restartPass(ctx, routes, s, marks, rec2.fn)
	if len(rec2.hosts) != 0 {
		t.Fatalf("a second pass cycled %v for a request already served", rec2.hosts)
	}
}

// TestRestartPassSeedsNarrowedRequestsWithoutReplaying: a box that has never
// looked at the log records where it stands and cycles nothing — the property
// that keeps a lost marks file from bouncing a box's whole route table.
func TestRestartPassSeedsNarrowedRequestsWithoutReplaying(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := titogoRoutes()
	req := askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeHost, "bill.example.com")

	rec := &recordingRestart{}
	restartPass(ctx, routes, s, restartMarksPath(dd), rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("the seeding pass cycled %v", rec.hosts)
	}
	m := marksOf(t, restartMarksPath(dd))
	if got := m.Scopes[restartMarkKey("bab", "titogo")]; got != req.ID {
		t.Fatalf("scope mark = %q, want the newest request %q", got, req.ID)
	}
}

// TestRestartPassLeavesAHibernatingRouteAsleep: the load-bearing one. A
// narrowed request that names a sleeping instance must not wake it — the
// instance execs fresh on its next wake, which IS the restart.
func TestRestartPassLeavesAHibernatingRouteAsleep(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	sleeper := envRoute("sleeper.example.com", "bab", "titogo", "relay")
	sleeper.Hibernate = true
	routes := append(titogoRoutes(), sleeper)
	marks := restartMarksPath(dd)

	restartPass(ctx, routes, s, marks, (&recordingRestart{}).fn)
	askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeEnvironment, "relay")
	rec := &recordingRestart{}
	restartPass(ctx, routes, s, marks, rec.fn)
	if slices.Contains(rec.hosts, "sleeper.example.com") {
		t.Fatalf("cycled %v — a hibernating instance was woken by a restart request", rec.hosts)
	}
	if !slices.Equal(rec.hosts, []string{"connect.example.com", "relay2.example.com"}) {
		t.Fatalf("cycled %v, want the two awake relay routes", rec.hosts)
	}
}

// TestRestartPassCyclesEachHostOnceAcrossBothSignals: an app-wide request and
// a narrowed one landing in the same window are one cycle per route, not two.
func TestRestartPassCyclesEachHostOnceAcrossBothSignals(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := titogoRoutes()
	marks := restartMarksPath(dd)

	restartPass(ctx, routes, s, marks, (&recordingRestart{}).fn)
	askRestart(t, ctx, s, "bab", "titogo")
	askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeEnvironment, "relay")
	rec := &recordingRestart{}
	restartPass(ctx, routes, s, marks, rec.fn)
	slices.Sort(rec.hosts)
	want := []string{"bill.example.com", "connect.example.com", "platform.example.com", "relay2.example.com"}
	if !slices.Equal(rec.hosts, want) {
		t.Fatalf("cycled %v, want each route exactly once: %v", rec.hosts, want)
	}
}

// TestRestartPassIgnoresAnUnreadableSelector: the box-level half of the
// never-widen rule. A request this build cannot interpret cycles nothing, and
// the mark still advances so the pass does not re-read it hourly forever.
func TestRestartPassIgnoresAnUnreadableSelector(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := titogoRoutes()
	marks := restartMarksPath(dd)
	restartPass(ctx, routes, s, marks, (&recordingRestart{}).fn)

	// Written straight to the bucket, because AppendRestartScope refuses to
	// write a kind it does not know — this is a NEWER console's request
	// reaching an older box, which is the case that matters.
	raw, err := json.Marshal(release.ScopedRestartGeneration{Schema: 1, Requests: []release.RestartRequest{
		{ID: "future-1", Scope: release.RestartScope{Kind: "region", Value: "eu-west-1"}},
	}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := s.Put(ctx, release.RestartScopeKey("bab", "titogo"), raw, ""); err != nil {
		t.Fatalf("put a future request: %v", err)
	}
	rec := &recordingRestart{}
	restartPass(ctx, routes, s, marks, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("cycled %v for a selector this build cannot read — it must cycle nothing", rec.hosts)
	}
	if got := marksOf(t, marks).Scopes[restartMarkKey("bab", "titogo")]; got != "future-1" {
		t.Fatalf("scope mark = %q, want the request stepped over rather than re-read forever", got)
	}
}

// TestRestartPassReBaselinesALostPosition: a box away long enough for its mark
// to roll off the log re-baselines and cycles nothing. A dropped request is
// recoverable by typing the verb again; a replayed one is not.
func TestRestartPassReBaselinesALostPosition(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := titogoRoutes()
	marks := restartMarksPath(dd)
	restartPass(ctx, routes, s, marks, (&recordingRestart{}).fn)

	raw, err := json.Marshal(release.ScopedRestartGeneration{Schema: 1, Requests: []release.RestartRequest{
		{ID: "gone", Scope: release.RestartScope{Kind: release.RestartScopeHost, Value: "bill.example.com"}},
	}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := s.Put(ctx, release.RestartScopeKey("bab", "titogo"), raw, ""); err != nil {
		t.Fatalf("seed a log: %v", err)
	}
	// This box acted up to a request that has since been trimmed away.
	m := marksOf(t, marks)
	m.Scopes[restartMarkKey("bab", "titogo")] = "rolled-off"
	saveMarks(t, marks, m)

	rec := &recordingRestart{}
	restartPass(ctx, routes, s, marks, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("cycled %v after losing its position — it must re-baseline instead", rec.hosts)
	}
	if got := marksOf(t, marks).Scopes[restartMarkKey("bab", "titogo")]; got != "gone" {
		t.Fatalf("scope mark = %q, want the re-baseline to the log's newest", got)
	}
}

// TestRestartPassReadsAMarksFileThatPredatesNarrowing is the on-disk half of
// the additive rule. A marks file written by the binary before this feature
// has no `scopes` key at all: that must read as "this box has never looked at
// the log" — a first sight, so a seed — and never as an empty memory that
// makes every request in the log look new.
func TestRestartPassReadsAMarksFileThatPredatesNarrowing(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := titogoRoutes()
	marks := restartMarksPath(dd)
	askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeEnvironment, "relay")

	// Exactly what the old binary wrote: schema, apps, nothing else.
	old := map[string]any{"schema": 1, "apps": map[string]string{
		restartMarkKey("bab", "titogo"): genAbsent, // no app-wide object; the old binary recorded the absence
	}}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(marks, raw, 0o644); err != nil {
		t.Fatalf("write old marks: %v", err)
	}
	rec := &recordingRestart{}
	restartPass(ctx, routes, s, marks, rec.fn)
	if len(rec.hosts) != 0 {
		t.Fatalf("an upgraded box cycled %v on its first read of the log — that is a replay", rec.hosts)
	}
	if marksOf(t, marks).Scopes[restartMarkKey("bab", "titogo")] == "" {
		t.Fatal("the upgraded box recorded no scope mark, so it would re-seed forever")
	}
}

// TestRestartPassAdvancesTheScopeMarkOnAFailedDispatch: a request is a
// point-in-time event, not a desired state. A unit that will not come back
// must not be retried on every pass forever for something somebody asked once.
func TestRestartPassAdvancesTheScopeMarkOnAFailedDispatch(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	routes := titogoRoutes()
	marks := restartMarksPath(dd)
	restartPass(ctx, routes, s, marks, (&recordingRestart{}).fn)

	req := askScoped(t, ctx, s, "bab", "titogo", release.RestartScopeHost, "bill.example.com")
	rec := &recordingRestart{fail: map[string]error{"bill.example.com": os.ErrPermission}}
	restartPass(ctx, routes, s, marks, rec.fn)
	if !slices.Equal(rec.hosts, []string{"bill.example.com"}) {
		t.Fatalf("tried %v, want the named route", rec.hosts)
	}
	if got := marksOf(t, marks).Scopes[restartMarkKey("bab", "titogo")]; got != req.ID {
		t.Fatalf("scope mark = %q after a failed dispatch, want %q — an unadvanced mark retries forever", got, req.ID)
	}
}

// saveMarks rewrites the marks file the way the pass does, so a test can put
// this box's memory where it needs it.
func saveMarks(t *testing.T, path string, m *restartMarks) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal marks: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write marks: %v", err)
	}
}
