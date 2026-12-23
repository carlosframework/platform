package console

import (
	"bufio"
	"context"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/certwarm"
	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/zonehost"
	"github.com/carlosframework/platform/internal/zonehost/zonehosttest"
)

// The CI walk (spec Part 2, §2.5 step 2): every HTML screen in the route
// inventory, requested through the production-wired fixture over the S3
// fake with latency on, timed to first byte and counted in remote calls.
// Exceptions live in testdata/perf-budgets.txt.

// perfTarget is one request the walk makes for a screen: a path (with its
// query), the status it must answer, and whether it is made signed out or
// with the CLI's bearer token (a perfCLIScreens door).
type perfTarget struct {
	Path      string
	Expect    int
	Anonymous bool
	CLI       bool
	// Arrange, when set, runs before the target's views and returns what
	// puts the console back after them: configuration only this screen
	// needs, which would change what the others show.
	Arrange func(t *testing.T, fx *consoleFixture) (undo func())
}

// perfScreenTarget is one walked request: its screen, the target and the
// screen's budgets record (nil when it has none).
type perfScreenTarget struct {
	Screen string
	Target perfTarget
	Record *perfRecord
}

// perfQuiesce runs after every walked request, before its call count is
// read, so background loads the request started are counted against it.
// Plan 2 fills it in.
var perfQuiesce = func(fx *consoleFixture) {}

// perfColdReset runs before a screen's cold request, so that it meets a
// console that has cached nothing for it: no app-tab frames (appframe.go),
// no remembered account manifests and no metrics sweep (metricsview.go),
// unless one is in flight.
var perfColdReset = func(fx *consoleFixture) {
	fx.srv.frames.forgetAll()
	fx.srv.manifestSeen.Clear()
	mc := &fx.srv.metricsCache
	mc.mu.Lock()
	if !mc.sweeping {
		mc.at, mc.boxes, mc.alerts = time.Time{}, nil, nil
	}
	mc.mu.Unlock()
}

// perfEnforce is whether timing fails the walk: only in CI, where the
// machine is quiet enough to hold to a number. Call counts and fixture
// checks fail everywhere.
func perfEnforce() bool { return os.Getenv("CI") != "" || os.Getenv("AMADAN_CI") != "" }

// The walk's budgets are the console's own (internal/perf): a warm view,
// one that made no S3 or host call before its first byte, has 150 ms; a
// cold view 500 ms; and no view of a screen may take longer than 500 ms. A
// write has 500 ms from when its body was read. The console's sample for
// each request says which a view was (perf.Recorder.Last).
const (
	perfBudget      = perf.WarmBudget
	perfColdBudget  = perf.ColdBudget
	perfWorstBudget = perf.ColdBudget
	perfWriteBudget = perf.WriteBudget
	// perfTotalBudget was 10 s while the screens that read remotely on
	// every view were over records, requested twice with latency off. The
	// two-tier rule times them (a cold view and one repeat each, about 5 s
	// of injected latency in all), so the walk takes about 11 s.
	perfTotalBudget = 15 * time.Second
)

// perfBudgetOf is the first-byte budget of a read of class (perf.ClassWarm
// or perf.ClassCold).
func perfBudgetOf(class string) time.Duration {
	if class == perf.ClassCold {
		return perfColdBudget
	}
	return perfBudget
}

// perfRemeasure is whether the walk times the screens with an over record
// as it times the rest, and prints whether each would pass, without
// failing on them: CARLOS_PERF_REMEASURE=1, for the round that re-checks
// the records. Off, an over screen is requested twice with latency off and
// only its calls are printed, which keeps the walk inside perfTotalBudget.
func perfRemeasure() bool { return os.Getenv("CARLOS_PERF_REMEASURE") != "" }

// perfSeeds is what newPerfFixture seeded that perfTargets needs to spell
// a path, and the walk's in-flight counter, keyed by fixture.
type perfSeeds struct {
	invite, emailLink string
	// lapsed is the sqid of the account seeded on the lapse path, for
	// the keep page.
	lapsed   string
	inflight *atomic.Int32
}

var perfSeeded sync.Map // *consoleFixture -> *perfSeeds

func perfSeedsOf(fx *consoleFixture) *perfSeeds {
	v, ok := perfSeeded.Load(fx)
	if !ok {
		panic("perf: fixture not built by newPerfFixture")
	}
	return v.(*perfSeeds)
}

// newPerfFixture is the console under the walk: newConsoleFixtureWith over
// the S3 fake with the walk's latency (off until a test enables it), the
// app-host client from the same perfLatency, and every section a screen
// renders seeded so its loops run.
func newPerfFixture(t *testing.T) (*consoleFixture, *perfLatency) {
	t.Helper()
	lat := &perfLatency{S3Delay: 25 * time.Millisecond, HostDelay: 40 * time.Millisecond}
	seeds := &perfSeeds{inflight: new(atomic.Int32)}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{
		WithKey:   true,
		S3:        lat,
		AppClient: lat.AppClient(),
		Wrap: func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seeds.inflight.Add(1)
				defer seeds.inflight.Add(-1)
				h.ServeHTTP(w, r)
			})
		},
	})
	perfSeeded.Store(fx, seeds)
	t.Cleanup(func() { perfSeeded.Delete(fx) })
	perfSeed(t, fx, seeds)
	return fx, lat
}

// perfSeed adds the walk's seeds on top of the fixture's own (kass with v1
// and v2, channels stable and canary/x, routes kass.carlosapp.dev and
// docs.kass.carlosapp.dev), so every loop a screen runs has rows to run
// over. Everything is written straight into fx.rel (the DirStore under the
// S3 fake), the registry file or the console store, so none of it is
// counted.
func perfSeed(t *testing.T, fx *consoleFixture, seeds *perfSeeds) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	acct := fx.sqid
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	// /fleet/store is for the operators the deployment lists, too.
	fx.srv.cfg.StoreOperators = []string{"paul@keymail.dev"}

	// /invite/{token}: an invite to the address signed in, which answers
	// the confirm page.
	tok, err := fx.st.CreateInvite(OpsAccountID, "paul@keymail.dev", "paul@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	seeds.invite = tok
	// /auth/email/link?t=: a live sign-in link; its GET never spends it.
	link, _, _, err := fx.st.CreateEmailChallenge(t.Context(), EmailChallenge{Purpose: ChallengeSignIn, Address: "paul@keymail.dev",
		FlowHash: hashToken("perf-walk-flow")}, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	seeds.emailLink = link

	// The registry: a customer fleet with one box, and routes for the
	// instance records below.
	reg := openTestReg(t, fx)
	if _, err := reg.CreateFleet(registry.Fleet{Name: "fleet-a", Account: acct, Bucket: "fleet-a-data"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "fleet-a", Label: "pi-1", TokenHash: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []registry.Route{
		{Host: "beta.kass.carlosapp.dev", Kind: "instance", Status: "ready", Version: "v2", App: "kass", Channel: "beta", Addr: "127.0.0.1:9002"},
		{Host: "staging.kass.carlosapp.dev", Kind: "instance", Status: "ready", Version: "v1", App: "kass", Channel: "stable", Addr: "127.0.0.1:9003"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	reg.Close()
	writeFleetHeartbeat(t, fx, "fleet-a", status.Box{GeneratedAt: now, Label: "pi-1",
		Metrics: &status.BoxMetrics{MemTotalBytes: pi64(2 << 30), MemAvailBytes: pi64(1 << 30), Load1: p(0.4),
			DiskFreeBytes: pi64(5 << 30), Release: "v1", Tunnel: "connected"}})

	// A pipeline (beta then stable) with v2 on beta, so a promote of v2 to
	// stable is the next rung, and one pending change waiting on it.
	if _, err := release.SetPipeline(ctx, fx.rel, fx.priv, acct, "kass",
		[]release.PipelineChannel{{Name: "beta"}, {Name: "stable"}}, "fixture"); err != nil {
		t.Fatal(err)
	}
	seedChannel(t, fx, "kass", "beta", "v2")
	if _, err := fx.st.ProposeChange(OpsAccountID, "kass", "promote", []byte(`{"version":"v1","channel":"beta"}`), 2,
		"paul@keymail.dev", false, now); err != nil {
		t.Fatal(err)
	}
	// Two tags and a retention policy.
	for _, v := range []string{"v1", "v2"} {
		if _, _, err := release.EnsureTag(ctx, fx.rel, acct, "kass", v, "fixture", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.SetRetention(ctx, fx.rel, acct, "kass", 25, "fixture", now); err != nil {
		t.Fatal(err)
	}

	// Three instance records: one behind a password gate, one with a rate
	// limit, one bound to an environment.
	gate, err := bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range []provision.Record{
		{Host: "kass.carlosapp.dev", Channel: "stable", Gate: string(gate)},
		{Host: "beta.kass.carlosapp.dev", Channel: "beta", RateLimit: &ratelimit.Settings{Rule: ratelimit.Rule{Rate: 500}}},
		{Host: "staging.kass.carlosapp.dev", Channel: "stable", Environment: "staging"},
	} {
		rec.Schema, rec.App, rec.Account, rec.Region, rec.CreatedAt, rec.CreatedBy = 1, "kass", acct, "ie", now, "paul@keymail.dev"
		rec.Slug = strings.Split(rec.Host, ".")[0]
		if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}

	// Two config environments, each with a store of its own.
	for _, env := range []string{"staging", "production"} {
		if _, err := appconfig.ApplyEnvironment(ctx, fx.rel, acct, "kass", env, map[string]appconfig.Var{
			"APP_ORIGIN": {Kind: "env", Value: "https://" + env + ".example.com"},
			"API_KEY":    {Kind: "secret", Envelope: "sealed-envelope-bytes"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		bucket := "carlos-" + acct + "-kass-" + env
		if _, err := objstore.PutIn(ctx, fx.rel, acct, "kass", env, &objstore.Record{
			Declared:    &objstore.Declared{EnvPrefix: "CARLOS_STORE", At: now, By: "paul@keymail.dev"},
			Grant:       &objstore.GrantBlock{Backend: "mem", Bucket: bucket, Source: objstore.GrantSourceOperator, At: now, By: "op"},
			Provisioned: &objstore.Provisioned{Bucket: bucket, Region: "eu-west-1", IAMUser: "u", KeyID: "K", At: now},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	// A pending storage application for /fleet/store's queue.
	putEntitlement(t, fx, acct, &objstore.Entitlement{Applied: &objstore.Applied{By: "paul@keymail.dev", At: now, Note: "for uploads"}})
	// A mail sender, and feature flags.
	putMailRecord(t, fx, "kass", &mail.Record{
		Declared:    &mail.Declared{EnvPrefix: "CARLOS_SMTP", From: "hi@shop.example.com", At: now},
		Grant:       &mail.GrantBlock{Domains: []string{"shop.example.com"}, DailyCap: 500, At: now},
		Provisioned: &mail.Provisioned{KeyID: "AKIAEXAMPLE", Active: true, At: now},
	})
	if _, _, err := release.UpdateFeatures(ctx, fx.rel, acct, "kass", map[string]string{"beta": "on", "checkout": "v2"}, nil,
		"paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	// A custom domain claim, failing to get its certificate.
	seedClaim(t, fx, domains.Claim{Schema: 1, Host: "shop.example.com", Account: acct, App: "kass",
		CreatedAt: now.UTC().Format(time.RFC3339), CreatedBy: "paul@keymail.dev"})
	warm, err := certwarm.Record{Host: "shop.example.com", Attempts: 1, Class: certwarm.ClassOther,
		NextAttemptAt: now.Add(time.Hour).Unix()}.Encode(now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, certwarm.Key("shop.example.com"), warm, ""); err != nil {
		t.Fatal(err)
	}

	// A trashed app.
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop-old", "paul@keymail.dev", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "shop-old", "v1")
	if err := release.TrashApp(ctx, fx.rel, acct, "shop-old", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TrashAppRow(OpsAccountID, "shop-old", now); err != nil {
		t.Fatal(err)
	}

	// Two boxes: an edges file, a status snapshot and a metrics chunk each.
	for _, box := range []string{"box-a", "box-b"} {
		putStatusEdges(t, fx, box, map[string]any{"kass.carlosapp.dev": map[string]any{"role": "home", "stamp": 1}})
		if err := status.WriteBox(ctx, fx.rel, status.Box{GeneratedAt: now, Label: box, Region: "eu-west-1",
			Routes: status.RouteCounts{Static: 1, Resident: 1}}); err != nil {
			t.Fatal(err)
		}
		at := now.UTC().Add(-time.Minute)
		writeChunk(t, fx.rel, box, metrics.HourOf(at), []metrics.Sample{{At: at, Host: metrics.HostSample{CPUFrac: p(0.5)}}})
	}
	seedFleetJSON(t, fx)

	// One log chunk, one error chunk and one analytics day for kass. The
	// two log lines sit two seconds apart in one clock hour: the Logs
	// tab's poll reads from a second before its cursor (the newer line),
	// so lines in different hours would make the poll skip the chunk's
	// hour at some times of day and read it at others.
	logAt := now.Add(-10 * time.Minute)
	if applog.HourOf(logAt) != applog.HourOf(logAt.Add(2*time.Second)) {
		logAt = logAt.Add(-2 * time.Second)
	}
	recs := []applog.Record{
		{TS: logAt, Box: "box-a", Host: "kass.carlosapp.dev", Stream: applog.StreamApp, Msg: "listening on socket", Seq: 100},
		{TS: logAt.Add(2 * time.Second), Box: "box-a", Host: "kass.carlosapp.dev", Stream: applog.StreamPlatform, Level: applog.LevelError,
			Msg: "wake failed: nothing is promoted for this instance's channel", Seq: 101},
	}
	body, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, mustKey(t)(applog.ChunkKey(acct, "kass", "box-a", applog.HourOf(recs[0].TS), recs[0].Seq, len(body))), body, ""); err != nil {
		t.Fatal(err)
	}
	errs := []apperr.Record{{TS: now.Add(-3 * time.Minute), Box: "box-a", Host: "kass.carlosapp.dev",
		Source: apperr.SourceEdge, Kind: apperr.KindHTTP, Name: "500 POST /checkout", Path: "/checkout", Status: 500,
		Release: "v1", FP: "edge500", FPV: 1, Count: 12, First: now.Add(-9 * time.Minute), Last: now.Add(-3 * time.Minute), Seq: 200}}
	eb, err := apperr.EncodeChunk(errs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, mustKey(t)(apperr.ChunkKey(acct, "kass", "box-a", apperr.HourOf(errs[0].TS), 200, len(eb))), eb, ""); err != nil {
		t.Fatal(err)
	}
	when := seedTime()
	m := analytics.NewMeter(t.TempDir(), "box-a", func() time.Time { return when })
	for i := 0; i < 5; i++ {
		m.Observe(analytics.Obs{Acct: acct, App: "kass", Host: "kass.carlosapp.dev", Method: "GET", Status: 200,
			ContentType: "text/html", Path: "/pricing", RefererHost: "example.com", UA: "Mozilla/5.0 Safari",
			ClientIP: "203.0.113." + strconv.Itoa(i), Bytes: 1000, When: when})
	}
	for k, ds := range m.Drain() {
		for _, d := range ds {
			if err := analytics.UpsertDay(ctx, fx.rel, k.Acct, k.App, d); err != nil {
				t.Fatal(err)
			}
		}
	}

	// A plan catalogue, so the plan pages are live, and an account paul
	// owns on the lapse path for the keep page: two apps and three
	// instance records, free for eight days after paying, so the grace
	// pass has turned the two newest off (keepFixture's shape).
	perfSeedLapsed(t, fx, seeds)

	// The operator pages' tables, populated (opdashboard_test.go).
	seedOperatorScale(t, fx)

	// Flagship's shape: boxes in three regions, several apps, one with
	// many instances across them (perfhotroutes_test.go).
	perfSeedFlagship(t, fx)

	// Every object was written seconds ago, and readers that trust an
	// object's stamp only once it has settled (domains.ClaimCache's
	// modSettle, two seconds) would re-read them for the first moments of
	// the walk and not after: the counts would depend on the clock. Age
	// them all half a minute, as a console that has been up a while sees.
	perfAgeObjects(t, fx, 30*time.Second)

	// 1,100 reports from boxes long gone, past the listing horizon: every
	// box listing is two pages, and none of them is read.
	perfSeedGoneBoxes(t, fx, 1100)
}

// perfSeedLapsed turns the plan catalogue on and seeds the lapsed
// account the keep page lists.
func perfSeedLapsed(t *testing.T, fx *consoleFixture, seeds *perfSeeds) {
	t.Helper()
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	if err := fx.st.AddMember(acct.ID, "paul@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The grace pass mails the account's owners its notice: to a fake
	// for the seeding only, so the walk's pages run on the console's own
	// mail wiring.
	prevMail, prevFederated := fx.srv.consoleMail, fx.srv.sendFederated
	fx.srv.consoleMail, fx.srv.sendFederated = &fakeConsoleMail{ready: true}, nil
	defer func() { fx.srv.consoleMail, fx.srv.sendFederated = prevMail, prevFederated }()
	base := time.Now().Add(-8 * 24 * time.Hour)
	lapseApp_(t, fx, acct, "shop", base.Add(-100*time.Hour))
	lapseInstanceRec(t, fx, acct, "shop", "shop-1.example.com", base.Add(-99*time.Hour))
	lapseApp_(t, fx, acct, "blog", base.Add(-98*time.Hour))
	lapseInstanceRec(t, fx, acct, "blog", "blog-1.example.com", base.Add(-97*time.Hour-time.Minute))
	lapseInstanceRec(t, fx, acct, "shop", "shop-2.example.com", base.Add(-97*time.Hour))
	lapseInstanceRec(t, fx, acct, "shop", "shop-3.example.com", base.Add(-96*time.Hour))
	applyPlan(t, fx, acct, "personal", nil, nil, base.Add(-time.Hour))
	applyPlan(t, fx, acct, "free", nil, nil, base)
	fx.srv.planGracePass(context.Background(), time.Now())
	if got, want := disabledOf(t, fx, acct), []string{"shop-3.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("perf fixture: the lapsed account's disabled = %v, want %v", got, want)
	}
	seeds.lapsed = acct.Sqid
}

// perfAgeObjects sets every object's modification time in the fixture's
// DirStore back by age.
func perfAgeObjects(t *testing.T, fx *consoleFixture, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	err := filepath.WalkDir(perfBucketRoot(t, fx), func(p string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		return os.Chtimes(p, at, at)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// perfBucketRoot is the directory the fixture's DirStore keeps its objects in.
func perfBucketRoot(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	ds, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T, want *deletableStore", fx.rel)
	}
	return ds.root
}

// perfSeedGoneBoxes writes n status/boxes/ reports straight to the
// DirStore's files (Put fsyncs each one, which is slow at this count) and
// ages them two days.
func perfSeedGoneBoxes(t *testing.T, fx *consoleFixture, n int) {
	t.Helper()
	dir := filepath.Join(perfBucketRoot(t, fx), "status", "boxes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for i := 0; i < n; i++ {
		label := fmt.Sprintf("gone-%04d", i)
		path := filepath.Join(dir, label+".json")
		body := fmt.Sprintf(`{"generated_at":%q,"label":%q}`, old.UTC().Format(time.RFC3339), label)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

// perfTargets maps every screen with a path parameter, and every
// parameter-less screen that does not answer 200 at its bare path, to the
// requests the walk makes for it.
func perfTargets(fx *consoleFixture) map[string][]perfTarget {
	seeds := perfSeedsOf(fx)
	app := fx.path("/apps/kass")
	ok := func(p string) []perfTarget { return []perfTarget{{Path: p, Expect: http.StatusOK}} }
	m := map[string][]perfTarget{
		"GET /{$}":                                  {{Path: "/", Expect: http.StatusFound}, {Path: "/", Expect: http.StatusOK, Anonymous: true}},
		"GET /auth/signin":                          {{Path: "/auth/signin", Expect: http.StatusSeeOther, Anonymous: true}},
		"GET /auth/confirm":                         ok("/auth/confirm"),
		"GET /auth/cli/tokens":                      {{Path: "/auth/cli/tokens", Expect: http.StatusSeeOther}},
		"GET /auth/email/link":                      {{Path: "/auth/email/link?t=" + url.QueryEscape(seeds.emailLink), Expect: http.StatusOK, Anonymous: true}},
		"GET /apps":                                 {{Path: "/apps", Expect: http.StatusFound}},
		"GET /apps/{app}":                           {{Path: "/apps/kass", Expect: http.StatusFound}},
		"/fleet/architecture":                       ok("/fleet/architecture"),
		"GET /invite/{token}":                       ok("/invite/" + seeds.invite),
		"GET /a/{sqid}/{$}":                         ok(fx.path("/")),
		"GET /a/{sqid}/index":                       ok(fx.path("/index")),
		"GET /a/{sqid}/apps/new":                    ok(fx.path("/apps/new")),
		"GET /a/{sqid}/domains":                     ok(fx.path("/domains")),
		"GET /a/{sqid}/domains/{domain}":            ok(fx.path("/domains/example.com")),
		"GET /a/{sqid}/fleet":                       ok(fx.path("/fleet")),
		"GET /a/{sqid}/fleet/byo":                   ok(fx.path("/fleet/byo")),
		"GET /a/{sqid}/fleets/{fleet}":              ok(fx.path("/fleets/fleet-a")),
		"GET /a/{sqid}/settings":                    ok(fx.path("/settings")),
		"GET /a/{sqid}/settings/dpa":                ok(fx.path("/settings/dpa")),
		"GET /a/{sqid}/team":                        ok(fx.path("/team")),
		"GET /a/{sqid}/trash":                       ok(fx.path("/trash")),
		"GET /a/{sqid}/apps/{app}":                  ok(app),
		"GET /a/{sqid}/apps/{app}/index":            ok(app + "/index"),
		"GET /a/{sqid}/apps/{app}/settings/index":   ok(app + "/settings/index"),
		"GET /a/{sqid}/apps/{app}/instances/{host}": ok(app + "/instances/kass.carlosapp.dev"),
		"GET /a/{sqid}/plan/keep":                   ok("/a/" + seeds.lapsed + "/plan/keep"),
	}
	// The walk runs with billing off (no Config.Billing), so the billing
	// page, its two Checkout returns and the upgrade entry answer the gate's
	// 404 on their first line, before any account or provider read
	// (billingpage.go, billingcheckout.go). That is their real answer in
	// this configuration.
	for _, p := range []string{"billing", "billing/continue", "billing/done"} {
		m["GET /a/{sqid}/"+p] = []perfTarget{{Path: fx.path("/" + p), Expect: http.StatusNotFound}}
	}
	// The walk's world has no PDF engine (and the owner no acceptance), so
	// the DPA PDF answers the plain 404 before any render (dpapdfroute.go).
	m["GET /a/{sqid}/settings/dpa.pdf"] = []perfTarget{{Path: fx.path("/settings/dpa.pdf"), Expect: http.StatusNotFound}}
	// GET /upgrade has no parameter but is gated the same way (billingpage.go).
	m["GET /upgrade"] = []perfTarget{{Path: "/upgrade", Expect: http.StatusNotFound}}
	// The operator billing pages answer the missing-route 404 with billing
	// off, after operatorOnly and before any read (opbilling.go).
	for _, p := range []string{"/fleet/billing", "/fleet/billing/accounts", "/fleet/billing/payments"} {
		m[p] = []perfTarget{{Path: p, Expect: http.StatusNotFound}}
	}
	// The walk also leaves domain buying unconfigured. The account's three
	// pages answer domainBuyAccountGate's 404 before any purchase or
	// provider read. The old app-scoped pages only redirect: the buy page
	// at once, a purchase after reading it (an unknown one is the 404).
	for _, p := range []string{"buy", "purchases/{id}", "purchases/{id}/status"} {
		m["GET /a/{sqid}/domains/"+p] = []perfTarget{{
			Path: fx.path("/domains/" + strings.ReplaceAll(p, "{id}", "dp_0000000000000001")), Expect: http.StatusNotFound}}
		want := http.StatusNotFound
		if p == "buy" {
			want = http.StatusSeeOther
		}
		m["GET /a/{sqid}/apps/{app}/domains/"+p] = []perfTarget{{
			Path: app + "/domains/" + strings.ReplaceAll(p, "{id}", "dp_0000000000000001"), Expect: want}}
	}
	// The transfer form is drawn only with buying on, so its views turn it
	// on for themselves (perfArrangeTransfer).
	m["GET /a/{sqid}/domains/transfer/{domain}"] = []perfTarget{{
		Path: fx.path("/domains/transfer/example.org"), Expect: http.StatusOK, Arrange: perfArrangeTransfer}}
	for _, tab := range []string{"account-review", "activity", "analytics", "availability", "errors",
		"instances", "logs", "logs/data", "protection", "protection/data", "settings"} {
		m["GET /a/{sqid}/apps/{app}/"+tab] = ok(app + "/" + tab)
	}
	// An app's icon by a hash it does not have: the same read as one it has.
	m["GET /a/{sqid}/apps/{app}/icon/{hash}"] = []perfTarget{{Path: app + "/icon/0000000000000000", Expect: http.StatusNotFound}}
	// The live door (analyticslive.go): the tab's numbers part and the
	// Overview card's, each read through the traffic memo.
	m["GET /a/{sqid}/apps/{app}/analytics/live"] = []perfTarget{
		{Path: app + "/analytics/live?view=tab&range=7d", Expect: http.StatusOK},
		{Path: app + "/analytics/live?view=card", Expect: http.StatusOK},
	}
	// /deployments is a 303 to Releases; the fixture's page 2 of Versions is
	// the empty-page state, which still runs the listing.
	m["GET /a/{sqid}/apps/{app}/deployments"] = []perfTarget{{Path: app + "/deployments", Expect: http.StatusSeeOther}}
	// GET /pipeline is a 303 to the settings section, which the sections
	// below walk as /settings/pipeline.
	m["GET /a/{sqid}/apps/{app}/pipeline"] = []perfTarget{{Path: app + "/pipeline", Expect: http.StatusSeeOther}}
	m["GET /a/{sqid}/apps/{app}/releases"] = []perfTarget{
		{Path: app + "/releases", Expect: http.StatusOK},
		{Path: app + "/releases?page=2", Expect: http.StatusOK},
	}
	var sections []string
	for s := range appSettingsSections {
		sections = append(sections, s)
	}
	slices.Sort(sections)
	for _, s := range sections {
		m["GET /a/{sqid}/apps/{app}/settings/{section}"] = append(m["GET /a/{sqid}/apps/{app}/settings/{section}"],
			perfTarget{Path: app + "/settings/" + s, Expect: http.StatusOK})
	}
	// Advanced folded into General; its old URL is a 303 to /settings.
	m["GET /a/{sqid}/apps/{app}/settings/{section}"] = append(m["GET /a/{sqid}/apps/{app}/settings/{section}"],
		perfTarget{Path: app + "/settings/advanced", Expect: http.StatusSeeOther})
	for screen, ts := range perfOperatorTargets() {
		m[screen] = ts
	}
	// The CLI doors, asked as `carlos instances list` and `carlos system
	// status` ask them: the many-instance app's list, and the status read.
	m["GET /api/cli/apps/{account}/{app}/instances"] = []perfTarget{{
		Path: "/api/cli/apps/" + fx.sqid + "/" + perfFlagshipApp + "/instances", Expect: http.StatusOK, CLI: true}}
	m["GET /api/cli/system/status"] = []perfTarget{{Path: "/api/cli/system/status", Expect: http.StatusOK, CLI: true}}
	return m
}

// perfArrangeTransfer turns domain buying on for the transfer form's views
// only: the walk otherwise leaves it off, so the buy pages answer their
// gate's 404. A registrar fake whose transfer check passes for
// example.org, a catalog that moves .org, the account's saved contact, and
// public DNS faked: LookupNS, and the DS lookup answered by a DNS server on
// 127.0.0.1. No public network. The returned func puts it all back.
func perfArrangeTransfer(t *testing.T, fx *consoleFixture) func() {
	t.Helper()
	srv := fx.srv
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("perf: account %s: %+v %v", fx.sqid, acct, err)
	}
	cfg := srv.cfg
	was := struct {
		reg      registrar.Registrar
		zone     zonehost.Host
		catalog  *domainreg.Catalog
		ns       func(context.Context, string) ([]*net.NS, error)
		ds       func(context.Context, string) (bool, error)
		resolver string
		billing  *billingRuntime
	}{cfg.Registrar, cfg.ZoneHost, cfg.DomainCatalog, cfg.LookupNS, cfg.LookupDS, cfg.DNSServer, srv.billing}

	reg := registrartest.New()
	reg.TransferChecks["example.org"] = registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "usd", Minor: 800}}
	usd := func(n int64) map[string]int64 { return map[string]int64{"usd": n} }
	srv.cfg.Registrar = reg
	srv.cfg.ZoneHost = zonehosttest.New("ns1.carloku.test", "ns2.carloku.test", "ns3.carloku.test", "ns4.carloku.test")
	srv.cfg.DomainCatalog = &domainreg.Catalog{Version: "perf", DailyCap: 3, TLDs: map[string]domainreg.TLD{"org": {
		Register: usd(1500), Renew: usd(1300), Transfer: usd(1200), Transferable: true, MaxCost: registrar.Money{Currency: "usd", Minor: 1000}}}}
	srv.cfg.LookupNS = func(context.Context, string) ([]*net.NS, error) {
		return []*net.NS{{Host: "ns1.example-dns.test."}, {Host: "ns2.example-dns.test."}}, nil
	}
	srv.cfg.LookupDS = nil
	srv.cfg.DNSServer = newDSResponder(t, func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeSuccess, false, nil) }, nil).addr
	billingCfg, _ := testBillingConfig(t, examplePlanCatalog(t))
	srv.billing = newBillingRuntime(billingCfg)
	srv.billing.ready.Store(true)
	sc, err := fx.st.AddSavedContact(context.Background(), acct.ID, purchaseContact(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// The form serves only a domain on the account's Domains page:
	// www.example.org attached to kass, registered elsewhere.
	adClaim(t, fx, acct, "kass", "www.example.org")
	if !srv.domainBuyReady() {
		t.Fatal("perf: buying is still off for the transfer form")
	}
	return func() {
		srv.cfg.Registrar, srv.cfg.ZoneHost, srv.cfg.DomainCatalog = was.reg, was.zone, was.catalog
		srv.cfg.LookupNS, srv.cfg.LookupDS, srv.cfg.DNSServer, srv.billing = was.ns, was.ds, was.resolver, was.billing
		if err := fx.st.RemoveSavedContact(context.Background(), acct.ID, sc.ID); err != nil {
			t.Error(err)
		}
		if err := fx.rel.Delete(context.Background(), domains.ClaimKey("www.example.org")); err != nil {
			t.Error(err)
		}
	}
}

// perfOperatorTargets is the operator pages' views that a query selects,
// which route enumeration cannot see (it registers patterns), each over
// seedOperatorScale's rows: TestPerfTargetsCoverOperatorViews holds every
// value of show and every feed kind to a target. Activity's other kind is
// there too: its NOT IN is the likeliest slow query.
func perfOperatorTargets() map[string][]perfTarget {
	ok := func(paths ...string) []perfTarget {
		var out []perfTarget
		for _, p := range paths {
			out = append(out, perfTarget{Path: p, Expect: http.StatusOK})
		}
		return out
	}
	activity := ok("/fleet/activity")
	for _, k := range feedKinds[1:] {
		activity = append(activity, ok("/fleet/activity?kind="+k.Key)...)
	}
	// One of the scale accounts, and a page 2,000 rows back from its newest.
	activity = append(activity, ok("/fleet/activity?account="+opScaleAccount(3),
		"/fleet/activity?before="+strconv.Itoa(opScaleAuditBase+1000))...)
	// One scale person's rows (audit_by_actor), alone, with a kind, and
	// with an account.
	activity = append(activity, ok("/fleet/activity?who=person-0@example.com",
		"/fleet/activity?who=person-0@example.com&kind=deploys",
		"/fleet/activity?who=person-0@example.com&account="+opScaleAccount(0))...)
	return map[string][]perfTarget{
		"GET /fleet/people": ok("/fleet/people", "/fleet/people?show=accounts", "/fleet/people?q=person-1",
			"/fleet/people?show=accounts&q=shop-1", "/fleet/people?page=3"),
		"GET /fleet/activity": activity,
		// A scale person: an owner with apps, other members and audit rows.
		"GET /fleet/people/{address}": ok("/fleet/people/person-0@example.com"),
	}
}

// perfReadBudgets reads testdata/perf-budgets.txt for perfWalkTargets,
// which has no test to fail; the walk loads it through loadPerfBudgets
// first, so a bad file is reported there.
func perfReadBudgets() map[string]perfRecord {
	f, err := os.Open("testdata/perf-budgets.txt")
	if err != nil {
		panic(err)
	}
	defer f.Close()
	recs, err := parsePerfBudgets(f)
	if err != nil {
		panic(fmt.Sprintf("testdata/perf-budgets.txt:\n%v", err))
	}
	return recs
}

// perfWalkTargets is every request the walk makes, in inventory order:
// each screen's perfTargets entries, or {its path, 200} for a screen
// without parameters, with its budgets record. skip screens are left out.
// A screen with parameters and no entry is left out too; the walk's
// structural checks fail on it before anything is requested.
func perfWalkTargets(fx *consoleFixture) []perfScreenTarget {
	recs := perfReadBudgets()
	targets := perfTargets(fx)
	var out []perfScreenTarget
	for _, screen := range perfInventory(fx.srv.claimEntries.snapshot()) {
		var rec *perfRecord
		if r, ok := recs[screen]; ok {
			rec = &r
		}
		if rec != nil && rec.Kind == "skip" {
			continue
		}
		ts, ok := targets[screen]
		if !ok {
			path, params := perfScreenPath(screen)
			if params {
				continue
			}
			ts = []perfTarget{{Path: path, Expect: http.StatusOK}}
		}
		for _, tg := range ts {
			out = append(out, perfScreenTarget{Screen: screen, Target: tg, Record: rec})
		}
	}
	return out
}

// perfStructural is the walk's fixture checks, made before anything is
// measured: a parameterised screen with no target, a target or record
// naming no screen, a skip record on a screen that also has targets. A
// record may also name one of writes, the writes the walk makes
// (perfWriteScreens); only an over record means anything there.
func perfStructural(inventory []string, targets map[string][]perfTarget, recs map[string]perfRecord, writes ...string) []string {
	inInv := map[string]bool{}
	var problems []string
	for _, s := range writes {
		if rec, ok := recs[s]; ok && rec.Kind != "over" {
			problems = append(problems, fmt.Sprintf("perf-budgets.txt line %d: %s is a write the walk makes; only an over record applies to it", rec.Line, s))
		}
	}
	for _, s := range inventory {
		inInv[s] = true
		_, has := targets[s]
		rec, hasRec := recs[s]
		if _, params := perfScreenPath(s); params && !has && !(hasRec && rec.Kind == "skip") {
			problems = append(problems, fmt.Sprintf("%s: has a path parameter and no perfTargets entry", s))
		}
		if has && hasRec && rec.Kind == "skip" {
			problems = append(problems, fmt.Sprintf("%s: skip record (line %d) on a screen that also has perfTargets", s, rec.Line))
		}
	}
	for _, s := range slices.Sorted(mapKeys(targets)) {
		if !inInv[s] {
			problems = append(problems, fmt.Sprintf("perfTargets names %q, which is not in the inventory: stale, delete it", s))
		}
	}
	for _, s := range slices.Sorted(mapKeys(recs)) {
		if !inInv[s] && !slices.Contains(writes, s) {
			problems = append(problems, fmt.Sprintf("perf-budgets.txt line %d names %q, which is not in the inventory: stale, delete it", recs[s].Line, s))
		}
	}
	return problems
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// perfClients are the walk's two browsers, Paul signed in (an operator and
// the ops account's owner) and a signed-out one, and Paul's CLI.
type perfClients struct{ paul, anon, cli *http.Client }

func (c perfClients) of(tg perfTarget) *http.Client {
	switch {
	case tg.Anonymous:
		return c.anon
	case tg.CLI:
		return c.cli
	}
	return c.paul
}

// perfCLIClient is a client that sends token as the CLI does, a bearer
// Authorization header on every request.
func perfCLIClient(token string) *http.Client {
	return &http.Client{Transport: perfBearer{token: token}}
}

type perfBearer struct{ token string }

func (b perfBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// perfResult is one walked request's measurement. class and latency are
// the console's own sample's: whether it was warm or cold (or a write),
// and the time it judged (a write's, from its body read).
type perfResult struct {
	ttfb      time.Duration
	status    int
	s3, host  int64
	err       error
	notIdle   bool
	location  string
	bodyStart string
	class     string
	latency   time.Duration
}

// perfSampled fills r's class and latency from the console's newest
// sample, which is r's: the walk makes one request at a time and waits for
// its handler to return.
func perfSampled(fx *consoleFixture, r *perfResult) {
	if s, ok := fx.srv.perf.Last(); ok {
		r.class = s.Class
		r.latency = time.Duration(s.Latency * float64(time.Millisecond))
	}
}

// perfOnce makes one request and reads it to the end; TTFB is httptrace's
// GotFirstResponseByte, as Rastrillo's perftest measures it. afterHeaders,
// when set, runs as soon as the response headers are in (a cold request
// turns latency off there). It then waits for the handler to return, runs
// perfQuiesce, and reads the call delta.
func perfOnce(fx *consoleFixture, lat *perfLatency, c *http.Client, tg perfTarget, afterHeaders func()) perfResult {
	seeds := perfSeedsOf(fx)
	s0, h0 := lat.Calls()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var first time.Time
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotFirstResponseByte: func() { first = time.Now() }})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fx.ts.URL+tg.Path, nil)
	if err != nil {
		return perfResult{err: err}
	}
	start := time.Now()
	resp, err := c.Do(req)
	if afterHeaders != nil {
		afterHeaders()
	}
	if err != nil {
		return perfResult{err: err}
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	r := perfResult{ttfb: first.Sub(start), status: resp.StatusCode, err: err, location: resp.Header.Get("Location")}
	if len(body) > 300 {
		body = body[:300]
	}
	r.bodyStart = string(body)
	r.notIdle = !perfIdle(seeds.inflight, 2*time.Second)
	perfSampled(fx, &r)
	perfQuiesce(fx)
	s1, h1 := lat.Calls()
	r.s3, r.host = s1-s0, h1-h0
	return r
}

// perfMedian is the median of ds, which it sorts; zero for none.
func perfMedian(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	slices.Sort(ds)
	if n := len(ds); n%2 == 0 {
		return (ds[n/2-1] + ds[n/2]) / 2
	}
	return ds[len(ds)/2]
}

// perfIdle waits up to grace for every handler to return.
func perfIdle(inflight *atomic.Int32, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	for inflight.Load() > 0 {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

func ms(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64)
}

// perfOverBudgetLine marks the perf middleware's over-budget warning:
// expected here, since the walk and the session run pages under injected
// latency.
const perfOverBudgetLine = "request over performance budget"

// perfCaptureLogs sends the console's log output (the standard log
// package, which slog.Default writes through) to a buffer for the rest of
// the test, and returns the lines that are not over-budget warnings. At
// the end of the test it puts those lines in the test's output, so an
// application error logged behind a good status is seen on a failure
// (and with -v) rather than discarded with the expected warnings.
func perfCaptureLogs(t *testing.T) func() []string {
	t.Helper()
	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	unexpected := func() []string {
		var out []string
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.TrimSpace(line) == "" || strings.Contains(line, perfOverBudgetLine) {
				continue
			}
			out = append(out, line)
		}
		return out
	}
	t.Cleanup(func() {
		log.SetOutput(prev)
		if lines := unexpected(); len(lines) > 0 {
			t.Logf("console log, over-budget warnings left out (%d lines):\n%s", len(lines), strings.Join(lines, "\n"))
		}
	})
	return unexpected
}

func TestConsoleScreensMeetTheBudget(t *testing.T) {
	began := time.Now()
	perfCaptureLogs(t)

	fx, lat := newPerfFixture(t)
	recs := loadPerfBudgets(t)
	inventory := perfInventory(fx.srv.claimEntries.snapshot())
	if problems := perfStructural(inventory, perfTargets(fx), recs, perfWriteScreens...); len(problems) > 0 {
		for _, p := range problems {
			t.Error(p)
		}
		t.FailNow()
	}
	clients := perfClients{paul: signInPaul(t, fx), anon: newBrowser(t),
		cli: perfCLIClient(cliToken(t, fx, "paul@keymail.dev", "code-perf-walk-cli"))}
	enforce := perfEnforce()
	timing := func(format string, a ...any) {
		t.Helper()
		if enforce {
			t.Errorf(format, a...)
		} else {
			t.Logf("(not enforced locally) "+format, a...)
		}
	}
	check := func(label string, tg perfTarget, r perfResult) bool {
		t.Helper()
		switch {
		case r.err != nil:
			t.Errorf("%s: %v", label, r.err)
		case r.notIdle:
			t.Errorf("%s: a handler was still running 2s after its response", label)
		case r.status != tg.Expect:
			t.Errorf("%s: answered %d (Location %q), want %d: seed what it shows or set Expect:\n%s", label, r.status, r.location, tg.Expect, r.bodyStart)
		default:
			return true
		}
		return false
	}

	remeasure := perfRemeasure()
	// verdicts is, per screen with an over record, what fails under the
	// rule when remeasuring ("" for a target that passes).
	verdicts := map[string][]string{}
	var verdictOrder []string
	var table []string
	// undo puts back what the last target's Arrange changed, before the
	// next target and after the last.
	var undo func()
	putBack := func() {
		if undo != nil {
			undo()
			undo = nil
		}
	}
	defer putBack()
	for _, w := range perfWalkTargets(fx) {
		putBack()
		tg := w.Target
		if tg.Arrange != nil {
			undo = tg.Arrange(t, fx)
		}
		label := w.Screen + " " + tg.Path
		if tg.Anonymous {
			label += " (signed out)"
		}
		c := clients.of(tg)
		kind := ""
		if w.Record != nil {
			kind = w.Record.Kind
		}
		if kind == "over" && !remeasure {
			lat.Enable(false)
			var r perfResult
			for i := 0; i < 2; i++ {
				r = perfOnce(fx, lat, c, tg, nil)
				check(label, tg, r)
			}
			t.Logf("%s: over (%s): %d S3 and %d host calls warm", label, w.Record.Reason, r.s3, r.host)
			table = append(table, fmt.Sprintf("%s\t-\t-\t-\t-\t%d+%d\tover", label, r.s3, r.host))
			continue
		}

		// fails is what this target breaks of the rule: errors in CI for
		// a screen with no over record, a verdict for one with.
		var fails []string
		fail := func(format string, a ...any) { fails = append(fails, fmt.Sprintf(format, a...)) }

		cold, coldCalls := "-", ""
		if kind != "deferred" {
			perfColdReset(fx)
			lat.Enable(true)
			// Latency goes off once the headers are in and stays off until
			// perfQuiesce is done, so the background loads the cold view
			// started cost the test milliseconds.
			r := perfOnce(fx, lat, c, tg, func() { lat.Enable(false) })
			if check(label+" (cold)", tg, r) {
				cold, coldCalls = ms(r.ttfb), fmt.Sprintf(" (%d+%d %s)", r.s3, r.host, r.class)
				if budget := perfBudgetOf(r.class); r.ttfb > budget {
					fail("first view after a cache reset (%s) first byte %sms, over %v", r.class, ms(r.ttfb), budget)
				}
			}
		}

		// Two views with latency off fill whatever the screen caches, and are
		// not counted. Then the counted views, with latency on: eight when
		// the first is warm, for the warm median; one when it is cold, since
		// a view that reads remotely every time has no warm median, and the
		// cold view above, which made the most remote calls, is its second
		// timed sample. That keeps the walk inside perfTotalBudget now that
		// the screens that read on every view are timed.
		var all, warm []time.Duration
		var maxCalls, maxS3, maxHost int64
		good := true
		for i, n := 0, 10; i < n; i++ {
			lat.Enable(i >= 2)
			r := perfOnce(fx, lat, c, tg, nil)
			if !check(label, tg, r) {
				good = false
				break
			}
			if i < 2 {
				continue
			}
			if i == 2 && r.class == perf.ClassCold {
				n = 3
			}
			all = append(all, r.ttfb)
			if r.class == perf.ClassWarm {
				warm = append(warm, r.ttfb)
			}
			if r.s3+r.host > maxCalls {
				maxCalls, maxS3, maxHost = r.s3+r.host, r.s3, r.host
			}
		}
		lat.Enable(false)
		if !good {
			continue
		}
		worst := slices.Max(all)
		median := perfMedian(all)
		warmMedian := "-"
		if len(warm) > 0 {
			m := perfMedian(warm)
			warmMedian = ms(m)
			if kind != "deferred" && m > perfBudget {
				fail("warm median first byte %sms, over %v", ms(m), perfBudget)
			}
		}
		if worst > perfWorstBudget {
			fail("worst first byte %sms, over %v", ms(worst), perfWorstBudget)
		}
		table = append(table, fmt.Sprintf("%s\t%s%s\t%d/%d\t%s\t%s\t%d+%d\t%s", label, cold, coldCalls, len(warm), len(all), warmMedian, ms(worst), maxS3, maxHost, kind))
		t.Logf("%s: cold %sms%s, warm %d of %d (median %sms), median %sms, worst %sms, calls %d S3 + %d host",
			label, cold, coldCalls, len(warm), len(all), warmMedian, ms(median), ms(worst), maxS3, maxHost)
		if kind == "over" {
			if _, seen := verdicts[w.Screen]; !seen {
				verdictOrder = append(verdictOrder, w.Screen)
				verdicts[w.Screen] = []string{}
			}
			for _, f := range fails {
				verdicts[w.Screen] = append(verdicts[w.Screen], tg.Path+": "+f)
			}
			if maxCalls > 0 {
				verdicts[w.Screen+"\x00calls"] = append(verdicts[w.Screen+"\x00calls"], fmt.Sprintf("%s %d", tg.Path, maxCalls))
			}
			continue
		}
		for _, f := range fails {
			timing("%s: %s", label, f)
		}
		if kind == "deferred" {
			continue
		}
		allow := int64(0)
		if kind == "calls" {
			allow = int64(w.Record.Calls)
		}
		if maxCalls > allow {
			t.Errorf("%s: %d remote calls on a repeat view (%d S3, %d host), allowance %d: remove them, or record calls/over in testdata/perf-budgets.txt",
				label, maxCalls, maxS3, maxHost, allow)
		}
	}
	putBack()
	for _, screen := range verdictOrder {
		calls := verdicts[screen+"\x00calls"]
		callNote := "no remote calls on a repeat view"
		if len(calls) > 0 {
			callNote = "remote calls on a repeat view: " + strings.Join(calls, ", ")
		}
		if fs := verdicts[screen]; len(fs) > 0 {
			t.Logf("REMEASURE %s: still over: %s (%s)", screen, strings.Join(fs, "; "), callNote)
		} else {
			t.Logf("REMEASURE %s: passes the rule (%s)", screen, callNote)
		}
	}

	table = append(table, perfWalkWrites(t, fx, lat, clients.paul, recs, timing)...)
	t.Logf("screen\tcold ms (calls, class)\twarm views\twarm median ms\tworst ms\tcalls (S3+host)\trecord\n%s", strings.Join(table, "\n"))
	total := time.Since(began)
	t.Logf("walk took %v", total.Round(time.Millisecond))
	if enforce && !remeasure && total > perfTotalBudget {
		t.Errorf("the walk took %v, over %v", total.Round(time.Millisecond), perfTotalBudget)
	}
}

// perfWriteScreens are the writes the walk makes, by registered pattern.
var perfWriteScreens = []string{"POST /a/{sqid}/apps/{app}/promote"}

// perfWalkWrites makes the walk's writes, once each with latency on, after
// every screen's views (a write changes what they show), and judges each on
// the console's own sample: from when its handler had read the request body
// to its first byte, within perfWriteBudget, unless the write has an over
// record, which is printed and never failed. It returns the walk table's
// lines.
func perfWalkWrites(t *testing.T, fx *consoleFixture, lat *perfLatency, c *http.Client, recs map[string]perfRecord,
	timing func(string, ...any)) []string {
	t.Helper()
	seeds := perfSeedsOf(fx)
	app := fx.path("/apps/kass")
	csrf := sessionToken(t, fx, c)
	writes := []struct {
		screen, what string
		do           func() (int, string)
	}{
		{"POST /a/{sqid}/apps/{app}/promote", "promote v2 to stable", func() (int, string) {
			status, _, body := postForm(t, c, fx.ts.URL+app+"/promote",
				url.Values{"csrf": {csrf}, "channel": {"stable"}, "version": {"v2"}, "confirmed": {"1"}})
			return status, body
		}},
	}
	if len(writes) != len(perfWriteScreens) {
		t.Fatalf("perfWalkWrites makes %d writes, perfWriteScreens names %d", len(writes), len(perfWriteScreens))
	}
	var table []string
	for i, w := range writes {
		if w.screen != perfWriteScreens[i] {
			t.Fatalf("perfWalkWrites write %d is %s, perfWriteScreens names %s", i, w.screen, perfWriteScreens[i])
		}
		s0, h0 := lat.Calls()
		lat.Enable(true)
		start := time.Now()
		status, body := w.do()
		took := time.Since(start)
		lat.Enable(false)
		if !perfIdle(seeds.inflight, 2*time.Second) {
			t.Errorf("%s: a handler was still running 2s after its response", w.screen)
			continue
		}
		var r perfResult
		perfSampled(fx, &r)
		s1, h1 := lat.Calls()
		label := w.screen + " (" + w.what + ")"
		if status != http.StatusSeeOther {
			t.Errorf("%s answered %d, want 303:\n%s", label, status, body)
			continue
		}
		if r.class != perf.ClassWrite {
			t.Errorf("%s: the console's sample is class %q, want %q", label, r.class, perf.ClassWrite)
			continue
		}
		rec, over := recs[w.screen]
		kind := ""
		if over {
			kind = rec.Kind
		}
		table = append(table, fmt.Sprintf("%s\t-\t-\t%s after the body (%s whole request)\t-\t%d+%d\twrite %s", label, ms(r.latency), ms(took), s1-s0, h1-h0, kind))
		t.Logf("%s: %sms from the body read to the first byte (%sms for the whole request), %d S3 + %d host calls", label, ms(r.latency), ms(took), s1-s0, h1-h0)
		if r.latency > perfWriteBudget {
			if over {
				t.Logf("%s: over (%s): %sms after the body, over %v", label, rec.Reason, ms(r.latency), perfWriteBudget)
			} else {
				timing("%s: %sms from the body read to the first byte, over %v", label, ms(r.latency), perfWriteBudget)
			}
		} else if over {
			t.Logf("REMEASURE %s: passes the rule (%sms after the body)", w.screen, ms(r.latency))
		}
	}
	return table
}

// perfSessionCeiling reads testdata/perf-session-s3.txt: one line,
// "<n> <reason>".
func perfSessionCeiling(t *testing.T) (int64, string, bool) {
	t.Helper()
	f, err := os.Open("testdata/perf-session-s3.txt")
	if os.IsNotExist(err) {
		return 0, "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		num, reason, _ := strings.Cut(line, " ")
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil || n < 0 || strings.TrimSpace(reason) == "" {
			t.Fatalf("testdata/perf-session-s3.txt: want \"<n> <reason>\", got %q", line)
		}
		return n, strings.TrimSpace(reason), true
	}
	t.Fatal("testdata/perf-session-s3.txt: no ceiling line")
	return 0, "", false
}

// TestPerfSessionS3Requests is the whole-session count the warm walk
// cannot give: first views, deferred loads (the Logs tab's /logs/data
// poll, which the walk exempts from its count) and a write's own reads. On
// newPerfFixture with latency off, signed in as Paul, it runs a fixed
// script and sums every S3 request the fake answers, with perfQuiesce
// after each step so background loads are included, and holds the total
// to the ceiling in testdata/perf-session-s3.txt. Counts are
// deterministic, so this fails everywhere, not only in CI.
func TestPerfSessionS3Requests(t *testing.T) {
	perfCaptureLogs(t)

	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	seeds := perfSeedsOf(fx)
	var total int64
	step := func(what string, do func() (int, string)) {
		t.Helper()
		s0, _ := lat.Calls()
		status, body := do()
		if !perfIdle(seeds.inflight, 2*time.Second) {
			t.Fatalf("%s: a handler was still running 2s after its response", what)
		}
		perfQuiesce(fx)
		s1, _ := lat.Calls()
		total += s1 - s0
		t.Logf("%s: %d S3 requests", what, s1-s0)
		want := http.StatusOK
		if strings.HasPrefix(what, "POST ") {
			want = http.StatusSeeOther
		}
		if status != want {
			t.Fatalf("%s answered %d, want %d:\n%s", what, status, want, body)
		}
	}
	view := func(p string) (body string) {
		t.Helper()
		step("GET "+p, func() (int, string) {
			var status int
			status, _, body = get(t, c, fx.ts.URL+p)
			return status, body
		})
		return body
	}
	app := fx.path("/apps/kass")
	// After each Logs view, one poll of its deferred part, /logs/data, made
	// as the page's script makes it: the filter form's values, limit=200,
	// and the page's cursor in place of since.
	logsPoll := func(page string) {
		t.Helper()
		u := app + "/logs/data?" + perfLogsPollQuery(t, page).Encode()
		step("GET "+u, func() (int, string) {
			req, err := http.NewRequest(http.MethodGet, fx.ts.URL+u, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", "application/json")
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode == http.StatusOK && !strings.Contains(string(body), `"lines"`) {
				t.Fatalf("GET %s answered no lines:\n%s", u, body)
			}
			return resp.StatusCode, string(body)
		})
	}
	for _, tab := range []string{"", "/instances", "/releases", "/logs", "/errors", "/availability", "/analytics", "/activity"} {
		for range 2 {
			page := view(app + tab)
			if tab == "/logs" {
				logsPoll(page)
			}
		}
	}
	for _, s := range slices.Sorted(mapKeys(appSettingsSections)) {
		view(app + "/settings/" + s)
		view(app + "/settings/" + s)
	}
	for _, p := range []string{"/", "/team", "/settings", "/trash"} {
		view(fx.path(p))
		view(fx.path(p))
	}
	csrf := sessionToken(t, fx, c)
	step("POST "+app+"/promote (v2 to stable)", func() (int, string) {
		status, _, body := postForm(t, c, fx.ts.URL+app+"/promote",
			url.Values{"csrf": {csrf}, "channel": {"stable"}, "version": {"v2"}, "confirmed": {"1"}})
		return status, body
	})
	if p := fx.channelVersion(t, "kass", "stable"); p.Version != "v2" {
		t.Fatalf("stable = %s after the promote, want v2", p.Version)
	}
	view(app)
	view(app + "/releases")

	ceiling, reason, ok := perfSessionCeiling(t)
	if !ok {
		t.Fatalf("the scripted session made %d S3 requests; testdata/perf-session-s3.txt is missing (want one line, \"<n> <reason>\")", total)
	}
	t.Logf("the scripted session made %d S3 requests (ceiling %d: %s)", total, ceiling, reason)
	if total > ceiling {
		t.Errorf("the scripted session made %d S3 requests, over the ceiling of %d in testdata/perf-session-s3.txt (%s)", total, ceiling, reason)
	}
}

var (
	perfLogsCursor = regexp.MustCompile(`id="logs-filter"[^>]*data-cursor="([^"]*)"`)
	perfLogsSelect = regexp.MustCompile(`(?s)<select name="([a-z]+)">(.*?)</select>`)
	perfLogsOption = regexp.MustCompile(`<option value="([^"]*)"( selected)?>`)
)

// perfLogsPollQuery is the query the Logs page's script sends on its first
// poll (app_logs.html): every filter select's value (the selected option,
// or the first, as a browser submits it), limit=200, and, when the page
// carries a cursor, that cursor with since and until dropped.
func perfLogsPollQuery(t *testing.T, page string) url.Values {
	t.Helper()
	m := perfLogsCursor.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the Logs page has no logs-filter form with a data-cursor:\n%s", page)
	}
	q := url.Values{}
	for _, sel := range perfLogsSelect.FindAllStringSubmatch(page, -1) {
		opts := perfLogsOption.FindAllStringSubmatch(sel[2], -1)
		if len(opts) == 0 {
			continue
		}
		v := opts[0][1]
		for _, o := range opts {
			if o[2] != "" {
				v = o[1]
			}
		}
		q.Set(sel[1], html.UnescapeString(v))
	}
	q.Set("limit", "200")
	if cursor := html.UnescapeString(m[1]); cursor != "" {
		q.Set("cursor", cursor)
		q.Del("since")
		q.Del("until")
	}
	return q
}
