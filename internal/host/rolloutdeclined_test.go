package host

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
)

// writeFailureBook writes recs to dd's failure book through the book itself,
// then retries each host in retried, as an armed run would have left them.
func writeFailureBook(t *testing.T, dd string, recs []rollout.FailureRecord, retried map[string][]string) {
	t.Helper()
	b, err := rollout.OpenFailureBook(dd)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if _, err := b.Record(r); err != nil {
			t.Fatal(err)
		}
		for _, h := range retried[r.Build] {
			if _, err := b.RetryHost(r.Account, r.App, r.Build, h); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// bookSnapshot is the book file's bytes and modification time, so a test can
// show a declined box never wrote it.
type bookSnapshot struct {
	raw []byte
	mod time.Time
}

func snapshotBook(t *testing.T, dd string) bookSnapshot {
	t.Helper()
	p := filepath.Join(dd, rollout.FailureFile)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return bookSnapshot{raw, fi.ModTime()}
}

func (s bookSnapshot) unchanged(t *testing.T, dd string) {
	t.Helper()
	now := snapshotBook(t, dd)
	if !bytes.Equal(now.raw, s.raw) || !now.mod.Equal(s.mod) {
		t.Fatalf("a declined box wrote the failure book:\nbefore %s\nafter  %s", s.raw, now.raw)
	}
}

// declineWithBook arms svc as runAgent does on a box with no delegated cgroup
// subtree: swapArming declined the flag, the Service was built without
// generations, and armRollout runs with CARLOS_SWAP=overlap set. The store
// must never be opened.
func declineWithBook(t *testing.T, svc *activator.Service, reg *registry.Registry, dd string) {
	t.Helper()
	_, pub, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	declineRollout(rolloutNoDelegation)
	opened := false
	m := armRollout(context.Background(), overlapEnv(pub), svc, reg, dd, nil,
		func(context.Context) (release.Store, error) { opened = true; return nil, errors.New("unused") })
	if m != nil || armedRollout() != nil || opened {
		t.Fatal("a declined box armed the scheduler or opened the store")
	}
	if activator.GenerationsEnabled() || svc.GenerationsOn() {
		t.Fatal("a declined box turned generations on")
	}
}

// managedRoute is a managed, hibernating exec instance of bab/blog installed
// on ver.
func managedRoute(host, ver string) registry.Route {
	rt := execRoute(host, "bab", "blog")
	rt.Hibernate, rt.Version = true, ver
	return rt
}

func isTodaysWake(p activator.WakePlan) bool {
	return p.Refuse == "" && p.Boot.StagedPath == "" && p.Check == nil && !p.FirstWake && p.Fallback == nil
}

// Final review F6 (c): a declined box with no failure records, the book
// absent or empty, is exactly today's box: no activator hook, every leg
// today's, and the status says only why the flag was declined.
func TestDeclinedWithNoRecordsIsToday(t *testing.T) {
	for name, body := range map[string]string{
		"absent book": "",
		"empty book":  `{"schema": 1, "records": []}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CARLOS_OPT_DIR", t.TempDir())
			svc, reg, dd := rolloutFixture(t, false)
			if body != "" {
				if err := os.WriteFile(filepath.Join(dd, rollout.FailureFile), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			armAlways(svc, reg, dd)
			declineWithBook(t, svc, reg, dd)
			if svc.Planner != nil || svc.OnGen != nil || svc.OnDrift != nil || svc.CoalesceRecycle != nil {
				t.Fatal("a declined box with no records set an activator hook")
			}
			if heldHolds() != nil || rolloutUnavailable() != "" {
				t.Fatal("a declined box with no records holds or refuses something")
			}
			if r := rolloutStatusProbe(); r == nil || r.Unavailable != rolloutNoDelegation || r.FailureBook != "" {
				t.Fatalf("status = %+v, want only the decline code %q", r, rolloutNoDelegation)
			}
			legsAreTodays(t, svc, reg)
			if body == "" {
				if _, err := os.Stat(filepath.Join(dd, rollout.FailureFile)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a declined box created the failure book: %v", err)
				}
			}
		})
	}
}

// Final review F6 (a): a declined box with records refuses a managed wake
// onto a build they hold for that instance, with fixed text, and wakes
// everything else as today. The book is never written.
func TestDeclinedBoxRefusesAWakeOntoAHeldBuild(t *testing.T) {
	optDir := t.TempDir()
	t.Setenv("CARLOS_OPT_DIR", optDir)
	svc, reg, dd := rolloutFixture(t, false)
	acct := release.RouteAccount(managedRoute("x", ""))
	writeFailureBook(t, dd, []rollout.FailureRecord{{
		Account: acct, App: "blog", Build: "v2", Host: "sib.example.com", Cause: "adopt", Mode: "hold", Reason: "health",
		HeldDown: []string{"down.example.com", "downgood.example.com"},
	}}, map[string][]string{"v2": {"retried.example.com"}})
	before := snapshotBook(t, dd)
	declineWithBook(t, svc, reg, dd)
	if svc.Planner == nil {
		t.Fatal("no Planner: a wake onto a held build runs from the live link")
	}
	if svc.OnGen != nil || svc.OnDrift != nil || svc.CoalesceRecycle != nil || rolloutUnavailable() != "" {
		t.Fatal("honouring records changed more than the wake: the box must otherwise stay on today's paths")
	}

	good := managedRoute("good.example.com", "v2")
	good.GoodVersion, good.GoodDigest = "v2", "sha256:good"
	// A held instance has a good build (v1) to have fallen back to: spec
	// §8.5's bootstrap rule refuses on a record only then.
	blocked := managedRoute("a.example.com", "v2")
	blocked.GoodVersion, blocked.GoodDigest = "v1", "sha256:v1"
	// No good build, installed build blocked, not held down: boots as today.
	noGood := managedRoute("nogood.example.com", "v2")
	// Held down with no good build: still refused.
	downNoGood := managedRoute("down.example.com", "v2")
	downGood := managedRoute("downgood.example.com", "v2")
	downGood.GoodVersion, downGood.GoodDigest = "v2", "sha256:good"
	unit := managedRoute("unit.example.com", "v2")
	unit.Unit = "blog.service"
	// Installed v1, but root has already repointed live/<host> at v2 and
	// not yet stamped the row: the wake would exec v2.
	repointed := managedRoute("repointed.example.com", "v1")
	repointed.GoodVersion, repointed.GoodDigest = "v1", "sha256:v1"
	// The same repoint on an instance with no good build boots as today.
	repointedNoGood := managedRoute("repointednogood.example.com", "v1")
	if err := release.StageArtifact(optDir, acct, "v2", "blog", []byte("v2")); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{repointed.Host, repointedNoGood.Host} {
		if err := release.PointLive(optDir, h, acct, "v2", "blog"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		rt     registry.Route
		refuse string
	}{
		{blocked, refuseNoSwaps},
		{noGood, ""},
		{repointedNoGood, ""},
		{downNoGood, "build v2 failed in hold mode on this instance, so it stays down until you roll back or retry the build"},
		{downGood, "build v2 failed in hold mode on this instance, so it stays down until you roll back or retry the build"},
		{repointed, refuseNoSwaps},
		{good, ""},
		{managedRoute("retried.example.com", "v2"), ""},
		{managedRoute("old.example.com", "v1"), ""},
		{managedRoute("new.example.com", ""), ""},
		{unit, ""},
	} {
		p := svc.Planner(context.Background(), tc.rt)
		if tc.refuse == "" {
			if !isTodaysWake(p) {
				t.Errorf("%s: planned %+v, want today's wake", tc.rt.Host, p)
			}
			continue
		}
		if p.Refuse != tc.refuse {
			t.Errorf("%s: refusal %q, want %q", tc.rt.Host, p.Refuse, tc.refuse)
		}
	}
	if r := rolloutStatusProbe(); r == nil || r.Unavailable != rolloutNoDelegation || r.FailureBook != rolloutBookHonoured {
		t.Fatalf("status = %+v, want the decline code %q and the book %q", r, rolloutNoDelegation, rolloutBookHonoured)
	}
	before.unchanged(t, dd)
}

// Final review F6 (b), the legs handed fakes: the restart leg and config
// sync's restart leave a held instance running, and every other host gets
// today's bounce. A held instance's config ack never claims a restart.
func TestDeclinedLegsLeaveAHeldInstanceRunning(t *testing.T) {
	t.Setenv("CARLOS_OPT_DIR", t.TempDir())
	svc, reg, dd := rolloutFixture(t, false)
	acct := release.RouteAccount(managedRoute("x", ""))
	writeFailureBook(t, dd, []rollout.FailureRecord{{Account: acct, App: "blog", Build: "v2", Host: "sib.example.com"}}, nil)
	before := snapshotBook(t, dd)
	held, sleeper, free := managedRoute("held.example.com", "v2"), managedRoute("sleeper.example.com", "v2"), managedRoute("free.example.com", "v1")
	// Held and asleep only because they have a good build to have kept; an
	// instance with none boots its blocked build as today, so it is free.
	held.GoodVersion, held.GoodDigest = "v1", "sha256:v1"
	sleeper.GoodVersion, sleeper.GoodDigest = "v1", "sha256:v1"
	noGood := managedRoute("nogood.example.com", "v2")
	for _, rt := range []registry.Route{held, sleeper, free, noGood} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	declineWithBook(t, svc, reg, dd)

	// The restart leg.
	ctx, s := genKit(t)
	var bounced []string
	bounce := func(h string) bool { bounced = append(bounced, h); return true }
	mem := newRestartMemory()
	routes := []registry.Route{held, free, noGood}
	askRestart(t, ctx, s, "bab", "blog")
	restartRequestLeg(ctx, routes, s, t.TempDir(), bounce, nil, mem)
	askRestart(t, ctx, s, "bab", "blog")
	if !restartRequestLeg(ctx, routes, s, t.TempDir(), bounce, nil, mem) {
		t.Fatal("the restart leg did not ask for the root pass")
	}
	slices.Sort(bounced)
	if !slices.Equal(bounced, []string{"free.example.com", "nogood.example.com"}) {
		t.Fatalf("restart bounced %v, want only the instances no record holds", bounced)
	}

	// Config sync, end to end over the real pass.
	store := release.NewDirStore(t.TempDir())
	privText, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(privText, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetEnv(ctx, store, "bab", "blog", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatal(err)
	}
	var restarted []string
	cb, ok := rolloutConfigCallbacks(ctx, store, configLegs{
		awake:   func(h string) bool { return h != sleeper.Host },
		restart: func(h string) error { restarted = append(restarted, h); return nil },
	})
	if !ok {
		t.Fatal("config sync took today's SyncExec, which would bounce the held instance")
	}
	acks := map[string]appconfig.ConfigAck{}
	cb.Ack = func(a appconfig.ConfigAck) { acks[a.Host] = a }
	if err := appconfig.SyncExecWithCallbacks(ctx, reg, store, priv, t.TempDir(), "", cb); err != nil {
		t.Fatal(err)
	}
	slices.Sort(restarted)
	if !slices.Equal(restarted, []string{free.Host, noGood.Host}) {
		t.Fatalf("config sync restarted %v, want only the instances no record holds", restarted)
	}
	if a := acks[held.Host]; a.Restarted || a.Hibernating || a.RestartError != rolloutRestartRefused {
		t.Fatalf("held awake ack = %+v, want RestartError %q", a, rolloutRestartRefused)
	}
	if a := acks[sleeper.Host]; a.Restarted || !a.Hibernating || a.RestartError != "" {
		t.Fatalf("held sleeper ack = %+v, want delivered on wake", a)
	}
	if a := acks[noGood.Host]; !a.Restarted || a.Hibernating || a.RestartError != "" {
		t.Fatalf("no-good ack = %+v, want today's restarted", a)
	}
	if a := acks[free.Host]; !a.Restarted || a.Hibernating || a.RestartError != "" {
		t.Fatalf("free ack = %+v, want today's restarted", a)
	}
	before.unchanged(t, dd)
}

// Final review F6 (a) and (b) on a real activator, the converge leg and the
// adopt bounce as fastConvergeLoop and the adopt pass build them. Root
// installs a build a failure record holds: neither leg stops the instance
// still serving the old build, and when something else does stop it, the
// next wake is refused rather than exec the held build from the live link.
func TestDeclinedBoxKeepsAHeldBuildOffARealActivator(t *testing.T) {
	prev := activator.GenerationsEnabled()
	activator.SetGenerations(false)
	t.Cleanup(func() { activator.SetGenerations(prev) })
	resetRollout(t)
	env := newFastFixture(t)
	t.Setenv("CARLOS_OPT_DIR", env.optDir)
	host := "warm.test"
	// GoodVersion v1: a record holds a build only for an instance that has a
	// good build (the bootstrap rule), and this one has served v1.
	rt := registry.Route{Host: host, Kind: "instance", App: "fastapp", Account: "bab", Channel: "edge",
		Status: "ready", Hibernate: true, Version: "v1", GoodVersion: "v1", GoodDigest: "sha256:v1"}
	if err := env.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	env.stageLive(t, host, "v1")
	writeFailureBook(t, env.dataDir, []rollout.FailureRecord{{Account: release.RouteAccount(rt), App: "fastapp", Build: "v2", Host: "sibling.test"}}, nil)
	backend := &versionedBackend{optDir: env.optDir}
	svc := activator.New(activator.Config{Bucket: "test-bucket", Idle: time.Hour}, backend, env.reg)
	svc.Routes = env.reg
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		svc.Shutdown(sctx)
	})
	declineWithBook(t, svc, env.reg, env.dataDir)
	request := func() int {
		rec := httptest.NewRecorder()
		proxy := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		if !svc.ServeHTTP(rec, httptest.NewRequest("GET", "http://"+host+"/", nil), rt, proxy) {
			t.Fatal("the activator did not take the request")
		}
		return rec.Code
	}
	if code := request(); code != http.StatusNoContent {
		t.Fatalf("wake onto v1 = %d", code)
	}

	// Root installs v2: the link first, then the stamp.
	env.stageLive(t, host, "v2")
	rt.Version = "v2"
	if err := env.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	leg := convergeLegFor(svc, env.reg)
	leg()
	restart := makeRestartRoute(env.reg, func(string) {}, unitOnly(func(u string) error {
		t.Fatalf("named-unit arm fired for %q", u)
		return nil
	}), adoptBounceFn(svc))
	if err := restart(host); err != nil {
		t.Fatal(err)
	}
	if !svc.Owns(host) {
		t.Fatal("a leg stopped the instance serving v1 into a wake onto held v2")
	}
	if code := request(); code != http.StatusNoContent {
		t.Fatalf("request to the running instance = %d", code)
	}
	if got := backend.started(); !reflect.DeepEqual(got, []string{"v1"}) {
		t.Fatalf("spawned builds = %v, want only v1", got)
	}

	// The sweep's own convergence is the activator's, unchanged on a
	// declined box; whatever stops the instance, its next wake is refused.
	svc.Bounce(host)
	deadline := time.Now().Add(10 * time.Second)
	for svc.Owns(host) {
		if time.Now().After(deadline) {
			t.Fatal("the bounce never stopped the instance")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if code := request(); code == http.StatusNoContent {
		t.Fatal("the wake onto held v2 was served")
	}
	if got := backend.started(); !reflect.DeepEqual(got, []string{"v1"}) {
		t.Fatalf("spawned builds = %v: held v2 was exec'd from the live link", got)
	}
}

// Final review F6 (d): a declined box whose failure book cannot be read
// fails closed, as refuseManaged does on an armed box: every managed wake is
// refused with the fixed text, and the bounce legs stand down. The status
// keeps the decline code and says why starts are refused. The book is not
// rewritten.
func TestDeclinedBoxWithAnUnreadableBookFailsClosed(t *testing.T) {
	for name, body := range map[string]string{
		"not json":   "{not json",
		"bad schema": `{"schema": 9}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CARLOS_OPT_DIR", t.TempDir())
			svc, reg, dd := rolloutFixture(t, false)
			if err := os.WriteFile(filepath.Join(dd, rollout.FailureFile), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			before := snapshotBook(t, dd)
			declineWithBook(t, svc, reg, dd)
			if svc.Planner == nil {
				t.Fatal("no Planner: an unreadable book let managed wakes run from the live link")
			}
			if p := svc.Planner(context.Background(), managedRoute("a.example.com", "v1")); p.Refuse != refuseTexts[rolloutBookUnreadable] {
				t.Fatalf("managed wake planned %+v, want the fixed refusal %q", p, refuseTexts[rolloutBookUnreadable])
			}
			unit := managedRoute("u.example.com", "v1")
			unit.Unit = "blog.service"
			if p := svc.Planner(context.Background(), unit); !isTodaysWake(p) {
				t.Fatalf("an unmanaged wake was changed: %+v", p)
			}
			if adoptBounceFn(svc) != nil || fastConvergeLeg(svc, reg) != nil {
				t.Fatal("a bounce leg still stops instances whose next wake is refused")
			}
			if svc.OnDrift == nil || svc.CoalesceRecycle == nil || svc.CoalesceRecycle("bot.internal") {
				t.Fatal("the activator's own moves onto the live link are still armed")
			}
			if svc.OnGen != nil || heldHolds() != nil {
				t.Fatal("an unreadable book was honoured as records")
			}
			if r := rolloutStatusProbe(); r == nil || r.Unavailable != rolloutNoDelegation || r.FailureBook != rolloutBookUnreadable {
				t.Fatalf("status = %+v, want the decline code %q and the book %q", r, rolloutNoDelegation, rolloutBookUnreadable)
			}
			before.unchanged(t, dd)
		})
	}
}
