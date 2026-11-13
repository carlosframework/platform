package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// A failed periodic upload is not acknowledged: the next tick publishes
// again even though no host has finished since, and only a publish that
// succeeded quiets the ticks that follow (Astra P2-2).
func TestVerifyHibernatingRetriesAFailedPublish(t *testing.T) {
	fx := newDrillFx(t, "a.example.com", "b.example.com")
	ticker := swapTicker(t)
	handled := make(chan struct{})
	swap(t, &publishTickDone, func() { handled <- struct{}{} })
	blocked, release := make(chan struct{}), make(chan struct{})
	fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
		if strings.HasSuffix(prefix, "b.example.com") {
			close(blocked)
			<-release
		}
		return 1, nil
	})
	d := fx.drill()
	d.PublishEvery = 10 * time.Minute
	var mu sync.Mutex
	var calls []int
	up := false
	publish := func(r RunResults) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, len(r.Verdicts))
		return up
	}
	seen := func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
	done := make(chan struct{})
	go func() {
		fx.run(context.Background(), d, fx.routes("a.example.com", "b.example.com"), publish)
		close(done)
	}()
	<-blocked // a has its verdict; b is in its download
	tick := func() {
		ticker.c <- fx.clock.Now()
		<-handled
	}
	tick() // the upload fails
	if got := seen(); !slices.Equal(got, []int{1}) {
		t.Fatalf("publishes %v, want one, of a", got)
	}
	mu.Lock()
	up = true
	mu.Unlock()
	tick() // nothing new finished, but the last upload failed: again
	if got := seen(); !slices.Equal(got, []int{1, 1}) {
		t.Fatalf("publishes %v, want the failed one retried", got)
	}
	tick() // published since: quiet
	if got := seen(); !slices.Equal(got, []int{1, 1}) {
		t.Fatalf("publishes %v, want nothing after a success with nothing new", got)
	}
	close(release)
	<-done
	if got := seen(); !slices.Equal(got, []int{1, 1, 2}) {
		t.Fatalf("publishes %v, want the final one too", got)
	}
}

// The publisher reports what the bucket said: false when the upload
// failed, true when it landed.
func TestVerifyPublisherReportsSuccess(t *testing.T) {
	fx := newDrillFx(t)
	store := &failingStore{ctxStore: ctxStore{Store: fx.store}, fail: true}
	pub := newVerifyPublisher(context.Background(), store, fxSelf, nil, []string{"a.example.com"}, nil, t.TempDir(), fx.clock.Now, t.Logf)
	if pub.publish(RunResults{}) {
		t.Fatal("a failed upload reported success")
	}
	store.fail = false
	if !pub.publish(RunResults{}) {
		t.Fatal("an upload that landed reported failure")
	}
}

// failingStore fails every put while fail is set.
type failingStore struct {
	ctxStore
	fail bool
}

func (s *failingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if s.fail {
		return "", errors.New("s3: put: connection reset")
	}
	return s.ctxStore.Put(ctx, key, body, ifMatch)
}

// A landing move that removes a host from this box's record while a drill
// runs is not undone by the run's later publishes, to the bucket or to the
// local alert copy (Astra P2-4). Every write the run makes is recorded.
func TestRunHibernateVerifyLandingSurvivesAnOverlappingRun(t *testing.T) {
	const moved = "moved.example.com"
	hosts := []string{"a.example.com", "b.example.com", moved}
	fx := newRunFx(t, hosts...)
	store := &ctxStore{Store: fx.store}
	under := fx.store
	fx.store = store
	fx.writeSelf(fxSelf, false)
	// moved was verified last, so the run drills it last.
	prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: at("2026-11-11T03:00:00Z"), Hosts: map[string]dbverify.Verdict{
		"a.example.com": {Result: dbverify.ResultPassed, VerifiedAt: at("2026-11-09T03:00:00Z"), Identity: fx.identity("a.example.com")},
		"b.example.com": {Result: dbverify.ResultPassed, VerifiedAt: at("2026-11-10T03:00:00Z"), Identity: fx.identity("b.example.com")},
		moved:           {Result: dbverify.ResultPassed, VerifiedAt: at("2026-11-11T03:00:00Z"), Identity: fx.identity(moved)},
	}}
	if err := dbverify.Publish(context.Background(), under, prior); err != nil {
		t.Fatal(err)
	}
	ticker := swapTicker(t)
	handled := make(chan struct{})
	swap(t, &publishTickDone, func() { handled <- struct{}{} })
	landed := false
	fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
		switch filepath.Base(prefix) {
		case "b.example.com":
			ticker.c <- fx.clock.Now() // publishes a's verdict, moved still in it
			<-handled
			// The landing, between two of this run's publishes.
			if err := dbverify.RemoveHost(context.Background(), under, fxSelf, moved); err != nil {
				t.Error(err)
			}
			landed = true
		case moved:
			ticker.c <- fx.clock.Now()
			<-handled
		}
		return 1, nil
	})
	if code := fx.runner().run(context.Background()); code != 0 {
		t.Fatalf("exited %d: %s", code, fx.logs)
	}
	if !landed {
		t.Fatal("the landing never ran")
	}
	puts := store.published()
	if len(puts) != 3 {
		t.Fatalf("%d publishes, want a tick before the landing, one after and the final one", len(puts))
	}
	if _, ok := puts[0].Hosts[moved]; !ok {
		t.Fatalf("the publish before the landing lost %s: %v", moved, sortedHosts(puts[0]))
	}
	for i, rec := range puts[1:] {
		if _, ok := rec.Hosts[moved]; ok {
			t.Fatalf("publish %d after the landing put %s back: %v", i+2, moved, sortedHosts(rec))
		}
	}
	if got := sortedHosts(fx.published(fxSelf)); !slices.Equal(got, hosts[:2]) {
		t.Fatalf("the bucket holds %v, want %v", got, hosts[:2])
	}
	local, err := fx.localCopy()
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedHosts(local); !slices.Equal(got, hosts[:2]) {
		t.Fatalf("the local alert copy holds %v, want %v", got, hosts[:2])
	}
}

// A host the deadline cuts keeps its verdict but carries the attempt, so
// the next run starts with the hosts that never got a turn and leaves it
// for last, instead of handing it the whole budget again (Fable P2-3).
func TestVerifyHibernatingAbandonedHostGoesToTheBack(t *testing.T) {
	hosts := []string{"a.example.com", "b.example.com", "c.example.com"}
	fx := newDrillFx(t, hosts...)
	fx.stubVerify(func(ctx context.Context, prefix, _ string, _ uint64) (uint32, error) {
		if strings.HasSuffix(prefix, "a.example.com") {
			<-ctx.Done()
			return 0, fmt.Errorf("restore stopped: %w", ctx.Err())
		}
		return 1, nil
	})
	d := fx.drill()
	d.Budget = 300 * time.Millisecond
	got := fx.run(context.Background(), d, OldestFirst(fx.routes(hosts...), nil), nil)
	a, ok := got["a.example.com"]
	if !ok || !a.Unverified() || a.Reason != dbverify.ReasonNotReached || !a.AttemptedAt.Equal(fx.clock.Now()) {
		t.Fatalf("the abandoned host: %+v (present %v), want not_reached with its attempt", a, ok)
	}
	rec := dbverify.Merge(nil, fxSelf, fx.clock.Now(), hosts, got)
	if v := rec.Hosts["a.example.com"]; v.AttemptedAt.IsZero() {
		t.Fatalf("the record lost the attempt: %+v", v)
	}
	if v := rec.Hosts["b.example.com"]; !v.AttemptedAt.IsZero() {
		t.Fatalf("a host never started carries an attempt: %+v", v)
	}
	if order := hostsOf(OldestFirst(fx.routes(hosts...), rec)); !slices.Equal(order, []string{"b.example.com", "c.example.com", "a.example.com"}) {
		t.Fatalf("next night's order %v, want the abandoned host last", order)
	}
	// Against hosts verified before the attempt, the attempt still counts
	// as the newer time.
	fx.clock.Advance(24 * time.Hour)
	rec.Hosts["b.example.com"] = dbverify.Verdict{Result: dbverify.ResultPassed, VerifiedAt: fx.clock.Now().Add(-time.Hour)}
	rec.Hosts["c.example.com"] = dbverify.Verdict{Result: dbverify.ResultPassed, VerifiedAt: fx.clock.Now().Add(-48 * time.Hour)}
	if order := hostsOf(OldestFirst(fx.routes(hosts...), rec)); !slices.Equal(order, []string{"c.example.com", "a.example.com", "b.example.com"}) {
		t.Fatalf("order %v, want by the later of verified and attempted", order)
	}
}

// A run first removes the restored databases a killed run left in the
// drill's own scratch root: carlos-hibernate-verify* directories older than
// any run lasts. Nothing else there, nothing younger, nothing that is not
// a directory, and nothing a symlink points at is touched (Fable P2-4).
func TestRunHibernateVerifyClearsCrashedScratch(t *testing.T) {
	fx := newRunFx(t, "a.example.com")
	fx.writeSelf(fxSelf, false)
	now := fx.clock.Now()
	mk := func(name string, age time.Duration) string {
		p := filepath.Join(fx.tmp, name)
		if err := os.MkdirAll(filepath.Join(p, "drill-1"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "drill-1", "verify-a.example.com.db"), []byte("tenant data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	stale := mk("carlos-hibernate-verify123456", 25*time.Hour)
	young := mk("carlos-hibernate-verify654321", 10*time.Minute)
	unrelated := mk("other-scratch", 48*time.Hour)
	file := filepath.Join(fx.tmp, "carlos-hibernate-verify-note")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	link := filepath.Join(fx.tmp, "carlos-hibernate-verify777")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if code := fx.runner().run(context.Background()); code != 0 {
		t.Fatalf("exited %d: %s", code, fx.logs)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the crashed run's scratch is still there: %v", err)
	}
	for _, p := range []string{young, unrelated, file, link, outside} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("%s was touched: %v", p, err)
		}
	}
	if !fx.published(fxSelf).Hosts["a.example.com"].OK() {
		t.Fatal("the run did not drill after clearing")
	}
}

// A boot catch-up run can start before the agent has written self.json:
// the run waits briefly for a fresh one, and gives up (publishing nothing)
// only when none comes (Fable P3-6).
func TestRunHibernateVerifyWaitsBrieflyForSelf(t *testing.T) {
	t.Run("written while waiting", func(t *testing.T) {
		fx := newRunFx(t, "a.example.com")
		r := fx.runner()
		r.SelfWait = 5 * time.Minute
		waits := 0
		r.Sleep = func(_ context.Context, d time.Duration) bool {
			waits++
			fx.clock.Advance(d)
			if waits == 2 {
				fx.writeSelf(fxSelf, false)
			}
			return true
		}
		if code := r.run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		if waits != 2 || !fx.published(fxSelf).Hosts["a.example.com"].OK() {
			t.Fatalf("waited %d times; published %+v", waits, fx.published(fxSelf))
		}
	})
	t.Run("never written", func(t *testing.T) {
		fx := newRunFx(t, "a.example.com")
		r := fx.runner()
		r.SelfWait = 5 * time.Minute
		var waited time.Duration
		r.Sleep = func(_ context.Context, d time.Duration) bool {
			waited += d
			fx.clock.Advance(d)
			return true
		}
		if code := r.run(context.Background()); code == 0 {
			t.Fatal("exited 0 with no self record")
		}
		if waited < r.SelfWait || waited > r.SelfWait+selfPoll {
			t.Fatalf("waited %s, want about %s", waited, r.SelfWait)
		}
		if rec := fx.published(fxSelf); rec != nil {
			t.Fatalf("published %+v", rec)
		}
	})
	t.Run("stopped while waiting", func(t *testing.T) {
		fx := newRunFx(t, "a.example.com")
		r := fx.runner()
		r.SelfWait = 5 * time.Minute
		waits := 0
		r.Sleep = func(context.Context, time.Duration) bool { waits++; return false }
		if code := r.run(context.Background()); code == 0 || waits != 1 {
			t.Fatalf("exited %d after %d waits, want non-zero after one", code, waits)
		}
	})
}

// A box whose last host has left still reclaims a killed run's restored
// databases: the cleanup runs before either empty-fleet return (re-review
// item 9), with no prior record and with one to clear.
func TestRunHibernateVerifyEmptyFleetClearsCrashedScratch(t *testing.T) {
	for name, withPrior := range map[string]bool{"no prior record": false, "prior record to clear": true} {
		t.Run(name, func(t *testing.T) {
			fx := newRunFx(t)
			fx.writeSelf(fxSelf, false)
			if withPrior {
				prior := &dbverify.Record{V: 2, Box: fxSelf, Hosts: map[string]dbverify.Verdict{
					"gone.example.com": {Result: dbverify.ResultPassed},
				}}
				if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
					t.Fatal(err)
				}
			}
			stale := filepath.Join(fx.tmp, "carlos-hibernate-verify424242")
			if err := os.MkdirAll(filepath.Join(stale, "drill-1"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stale, "drill-1", "verify-gone.example.com.db"), []byte("tenant data"), 0o600); err != nil {
				t.Fatal(err)
			}
			old := fx.clock.Now().Add(-25 * time.Hour)
			if err := os.Chtimes(stale, old, old); err != nil {
				t.Fatal(err)
			}
			if code := fx.runner().run(context.Background()); code != 0 {
				t.Fatalf("exited %d: %s", code, fx.logs)
			}
			if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("an empty-fleet run left the crashed run's scratch: %v", err)
			}
		})
	}
}

// captureStdout runs f and returns what it printed: the run's own lines go
// to stdout, its refusals through Logf.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	restored := false
	restore := func() {
		if !restored {
			os.Stdout = old
			w.Close()
			restored = true
		}
	}
	t.Cleanup(restore)
	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		r.Close()
		out <- string(b)
	}()
	f()
	restore()
	return <-out
}

// TestRunHibernateVerifyLeavesOutHostsWithNoDatabase: a host with nothing
// replicated and no database file on this box (a static site, an
// instance that never opened a database) has nothing to back up. It is
// left out of the record, in the bucket and in the local copy the alerts
// read, so it carries no streak and counts for no coverage; one that was
// unverified on earlier nights drops out rather than being carried over.
// A host with nothing replicated whose database file is there is a real
// gap and stays unverified, nothing_replicated.
func TestRunHibernateVerifyLeavesOutHostsWithNoDatabase(t *testing.T) {
	const app, site, gap = "app.example.com", "site.example.com", "gap.example.com"
	fx := newRunFx(t, app, site, gap)
	fx.writeSelf(fxSelf, false)
	fx.replicaFor[fx.prefix(site)] = fx.empty
	fx.replicaFor[fx.prefix(gap)] = fx.empty
	fx.holdLease(site) // the rows are HA: absence proves nothing elsewhere
	if err := os.WriteFile(filepath.Join(fx.dataDir, gap+".db"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: at("2026-11-11T03:00:00Z"), Hosts: map[string]dbverify.Verdict{
		site: {Result: dbverify.ResultUnverified, Reason: ReasonNothingReplicated, Detail: "no replica yet",
			Identity: fx.identity(site), UnverifiedRuns: 2, FirstSeen: at("2026-11-02T03:00:00Z"), VerifiedAt: at("2026-11-11T03:00:00Z")},
		app: {Result: dbverify.ResultPassed, Identity: fx.identity(app), FirstSeen: at("2026-11-02T03:00:00Z"),
			VerifiedAt: at("2026-11-11T03:00:00Z"), LastDecidedAt: at("2026-11-11T03:00:00Z")},
	}}
	if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
		t.Fatal(err)
	}

	var code int
	out := captureStdout(t, func() { code = fx.runner().run(context.Background()) })
	if code != 0 {
		t.Fatalf("exited %d: %s\n%s", code, fx.logs, out)
	}
	rec := fx.published(fxSelf)
	if got, want := sortedHosts(rec), []string{app, gap}; !slices.Equal(got, want) {
		t.Fatalf("record names %v, want %v (%s has no database)", got, want, site)
	}
	if v := rec.Hosts[gap]; !v.Unverified() || v.Reason != ReasonNothingReplicated || v.UnverifiedRuns != 1 {
		t.Fatalf("%s, a database with nothing replicated: %+v, want unverified/nothing_replicated, streak 1", gap, v)
	}
	if !rec.Hosts[app].OK() {
		t.Fatalf("%s: %+v", app, rec.Hosts[app])
	}
	if lo, ok := rec.LeftOut[site]; !ok || lo.Incarnation != fx.identity(site).Incarnation || !lo.At.Equal(fx.clock.Now()) {
		t.Fatalf("left_out %+v, want %s at %s", rec.LeftOut, site, fx.clock.Now())
	}
	if len(rec.LeftOut) != 1 {
		t.Fatalf("left_out %+v, want %s alone", rec.LeftOut, site)
	}
	local, err := fx.localCopy()
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedHosts(local); !slices.Equal(got, sortedHosts(rec)) || len(local.LeftOut) != 1 {
		t.Fatalf("local copy names %v and left out %v, the bucket's %v", got, local.LeftOut, sortedHosts(rec))
	}
	// The alert rules read the local copy: nothing there for the host, a
	// week on or not.
	reading, err := metrics.ReadVerify(dbverify.LocalPath(fx.dataDir), fx.clock.Now().Add(8*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, streak := reading.UnverifiedStreak[site]; streak || slices.Contains(reading.Hosts, site) || slices.Contains(reading.Behind, site) {
		t.Fatalf("the alerts still see %s: %+v", site, reading)
	}
	if !strings.Contains(out, "left out   "+site+": no database here") {
		t.Fatalf("the run log does not say %s was left out:\n%s", site, out)
	}
	if !strings.Contains(out, "1 left out (no database)") {
		t.Fatalf("the run's summary does not count the host left out:\n%s", out)
	}
}

// TestRunHibernateVerifyLastHostLeftOutClearsTheRecord: when every host is
// left out, the record published has no verdicts, not the prior one's.
func TestRunHibernateVerifyLastHostLeftOutClearsTheRecord(t *testing.T) {
	const site = "site.example.com"
	fx := newRunFx(t, site)
	fx.writeSelf(fxSelf, false)
	fx.replicaFor[fx.prefix(site)] = fx.empty
	fx.holdLease(site)
	prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: at("2026-11-11T03:00:00Z"), Hosts: map[string]dbverify.Verdict{
		site: {Result: dbverify.ResultUnverified, Reason: ReasonNothingReplicated, Identity: fx.identity(site),
			UnverifiedRuns: 2, FirstSeen: at("2026-11-02T03:00:00Z"), VerifiedAt: at("2026-11-11T03:00:00Z")},
	}}
	if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
		t.Fatal(err)
	}
	var code int
	captureStdout(t, func() { code = fx.runner().run(context.Background()) })
	if code != 0 {
		t.Fatalf("exited %d: %s", code, fx.logs)
	}
	if rec := fx.published(fxSelf); rec == nil || len(rec.Hosts) != 0 || len(rec.LeftOut) != 1 {
		t.Fatalf("published %+v, want no verdicts and %s left out", rec, site)
	}
	if local, err := fx.localCopy(); err != nil || len(local.Hosts) != 0 {
		t.Fatalf("local copy %+v, %v; want no verdicts", local, err)
	}
}

// TestRunHibernateVerifyFleetBoxWithoutDeploymentStore: a fleet box reaches
// its deployment through the console, not a bucket of its own, so the
// instances' records are out of its reach. It says so once and exits 0,
// publishing nothing, instead of failing its unit every night. A platform
// box missing its deployment bucket still fails loudly.
func TestRunHibernateVerifyFleetBoxWithoutDeploymentStore(t *testing.T) {
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	for name, c := range map[string]struct {
		fleet string
		code  int
	}{
		"fleet box":    {fleet: "acme", code: 0},
		"platform box": {fleet: "", code: 1},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newRunFx(t, "a.example.com")
			fx.writeSelf(fxSelf, false)
			restored := false
			fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
				restored = true
				return 1, nil
			})
			r := fx.runner()
			r.OpenStore = openDeployStore
			r.Fleet = c.fleet
			var code int
			out := captureStdout(t, func() { code = r.run(context.Background()) })
			if code != c.code {
				t.Fatalf("exited %d, want %d: %s\n%s", code, c.code, fx.logs, out)
			}
			if restored {
				t.Fatal("drilled with no deployment store")
			}
			keys, err := fx.store.List(context.Background(), "control/")
			if err != nil {
				t.Fatal(err)
			}
			if len(keys) != 0 {
				t.Fatalf("published %v", keys)
			}
			if _, err := fx.localCopy(); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a local copy was written: %v", err)
			}
			fleetLine := "hibernate-verify: fleet box: instance records are not reachable from here, so the drill does not run on fleet boxes yet"
			if c.fleet != "" {
				if !strings.Contains(out, fleetLine) || fx.logs.Len() != 0 {
					t.Fatalf("stdout %q, log %q; want the one fleet line", out, fx.logs)
				}
				return
			}
			if strings.Contains(out, fleetLine) || !strings.Contains(fx.logs.String(), "NOT RUN: the deployment bucket") {
				t.Fatalf("stdout %q, log %q; want the NOT RUN refusal", out, fx.logs)
			}
		})
	}
}

// holdLease makes this box the lease holder of host's replica, as
// freshness reads it, and nobody the holder of any other.
func (fx *runFx) holdLease(host string) {
	fx.t.Helper()
	swap(fx.t, &lockState, func(_ context.Context, _, location, _ string) (bool, string, time.Time, error) {
		if location == fx.prefix(host) {
			return true, selfOwner(fxSelf), time.Now().Add(time.Minute), nil
		}
		return false, "", time.Time{}, nil
	})
}

// addPlain puts non-HA sleeping rows and their records in the run fixture:
// a host on this box alone, whose absence here is proof.
func (fx *runFx) addPlain(hosts ...string) {
	fx.t.Helper()
	for _, h := range hosts {
		fx.addRoute(registry.Route{Host: h, Hibernate: true})
		fx.putRecord(fxAccount, h, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), nil)
	}
}

// night runs the drill once, a day after the last, and returns what it
// printed and the hosts it restored.
func (fx *runFx) night(r hibernateRun) (out string, restored []string) {
	fx.t.Helper()
	fx.clock.Advance(24 * time.Hour)
	fx.writeSelf(fxSelf, false)
	fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
		restored = append(restored, filepath.Base(prefix))
		return 1, nil
	})
	var code int
	out = captureStdout(fx.t, func() { code = r.run(context.Background()) })
	if code != 0 {
		fx.t.Fatalf("exited %d: %s\n%s", code, fx.logs, out)
	}
	return out, restored
}

// TestRunHibernateVerifyLeftOutHostsRotate: a host left out is recorded
// with when, and the next run orders it as if decided then, so under a
// cap of one the host with a database is drilled on the second night
// rather than never (Astra P1: a host with no prior verdict sorted first
// every night and took the only visit).
func TestRunHibernateVerifyLeftOutHostsRotate(t *testing.T) {
	const site, db = "a-site.example.com", "b-db.example.com"
	fx := newRunFx(t)
	fx.addPlain(site, db)
	fx.replicaFor[fx.prefix(site)] = fx.empty
	r := fx.runner()
	r.Max = 1

	if _, restored := fx.night(r); len(restored) != 0 {
		t.Fatalf("night 1 restored %v, want the site (alphabetically first) alone, which restores nothing", restored)
	}
	rec := fx.published(fxSelf)
	if _, ok := rec.LeftOut[site]; !ok || rec.Hosts[db].Reason != dbverify.ReasonNotReached {
		t.Fatalf("after night 1: %+v", rec)
	}
	if _, restored := fx.night(r); !slices.Equal(restored, []string{db}) {
		t.Fatalf("night 2 restored %v, want %s", restored, db)
	}
	rec = fx.published(fxSelf)
	if !rec.Hosts[db].OK() {
		t.Fatalf("%s after night 2: %+v", db, rec.Hosts[db])
	}
	if _, ok := rec.LeftOut[site]; !ok {
		t.Fatalf("the unvisited site lost its entry: %+v", rec.LeftOut)
	}
	if _, ok := rec.Hosts[site]; ok {
		t.Fatalf("the unvisited site gained a verdict: %+v", rec.Hosts[site])
	}
}

// TestRunHibernateVerifyManyLeftOutHostsDoNotStarve: hosts with no
// database that eat the run's time budget every night still leave room,
// within two nights, for the one host with a database, and the run goes
// on rotating through all of them.
func TestRunHibernateVerifyManyLeftOutHostsDoNotStarve(t *testing.T) {
	sites := []string{"s1.example.com", "s2.example.com", "s3.example.com", "s4.example.com", "s5.example.com"}
	const db = "z-db.example.com"
	fx := newRunFx(t)
	fx.addPlain(append(slices.Clone(sites), db)...)
	for _, h := range sites {
		fx.replicaFor[fx.prefix(h)] = fx.empty
		// Each listing of an empty replica takes 20 minutes of the run's
		// 45-minute budget: three hosts a night.
		fx.onList[fx.prefix(h)] = func() { fx.clock.Advance(20 * time.Minute) }
	}
	r := fx.runner()
	drilled := 0
	first := 0
	for n := 1; n <= 6; n++ {
		if _, restored := fx.night(r); slices.Contains(restored, db) {
			drilled++
			if first == 0 {
				first = n
			}
		}
	}
	if first == 0 || first > 2 {
		t.Fatalf("%s first drilled on night %d, want by night 2", db, first)
	}
	if drilled < 2 {
		t.Fatalf("%s drilled %d times in six nights, want the rotation to come back to it", db, drilled)
	}
	rec := fx.published(fxSelf)
	if want := slices.Clone(sites); !slices.Equal(sortedLeftOutHosts(rec), want) {
		t.Fatalf("left out %v, want %v", sortedLeftOutHosts(rec), want)
	}
	if got := sortedHosts(rec); !slices.Equal(got, []string{db}) {
		t.Fatalf("record names %v, want %s alone", got, db)
	}
}

func sortedLeftOutHosts(rec *dbverify.Record) []string {
	var out []string
	for h := range rec.LeftOut {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// TestRunHibernateVerifyDatabaseReappears: a host left out on one night
// whose replica holds a database on the next is drilled as any other: it
// leaves left_out and gets its verdict.
func TestRunHibernateVerifyDatabaseReappears(t *testing.T) {
	const site = "site.example.com"
	fx := newRunFx(t)
	fx.addPlain(site)
	fx.replicaFor[fx.prefix(site)] = fx.empty
	r := fx.runner()
	fx.night(r)
	if rec := fx.published(fxSelf); len(rec.LeftOut) != 1 || len(rec.Hosts) != 0 {
		t.Fatalf("after night 1: %+v", rec)
	}
	delete(fx.replicaFor, fx.prefix(site)) // the instance opened a database, and it replicated
	if _, restored := fx.night(r); !slices.Equal(restored, []string{site}) {
		t.Fatalf("night 2 restored %v", restored)
	}
	rec := fx.published(fxSelf)
	if len(rec.LeftOut) != 0 || !rec.Hosts[site].OK() {
		t.Fatalf("after night 2: hosts %+v, left out %+v; want a pass and nothing left out", rec.Hosts, rec.LeftOut)
	}
}

// TestRunHibernateVerifyPriorDataIsNeverLeftOut: a host whose record, for
// this incarnation, shows it once restored, and which now has neither a
// replica nor a file, is a loss, not a host without a database: it stays
// unverified, nothing_replicated, and its streak moves. The run hands the
// record it loaded to the drill.
func TestRunHibernateVerifyPriorDataIsNeverLeftOut(t *testing.T) {
	const site = "site.example.com"
	fx := newRunFx(t)
	fx.addPlain(site)
	fx.replicaFor[fx.prefix(site)] = fx.empty
	prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: fx.clock.Now(), Hosts: map[string]dbverify.Verdict{
		site: {Result: dbverify.ResultPassed, Identity: fx.identity(site), TXID: 9, FirstSeen: at("2026-11-02T03:00:00Z"),
			VerifiedAt: fx.clock.Now(), LastDecidedAt: fx.clock.Now()},
	}}
	if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
		t.Fatal(err)
	}
	fx.night(fx.runner())
	rec := fx.published(fxSelf)
	if v := rec.Hosts[site]; !v.Unverified() || v.Reason != ReasonNothingReplicated || v.UnverifiedRuns != 1 {
		t.Fatalf("%s: %+v, want unverified/nothing_replicated, streak 1", site, v)
	}
	if len(rec.LeftOut) != 0 {
		t.Fatalf("left out %+v", rec.LeftOut)
	}
}

// TestRunHibernateVerifyUnreadablePriorPublishesNothing: an unreadable
// history is not an absent one (Astra rounds 2 and 3). When the run's read
// of its record fails, it publishes nothing and fails, so the record keeps
// the evidence that a host once had data; the next run that can read it
// still refuses to leave that host out.
func TestRunHibernateVerifyUnreadablePriorPublishesNothing(t *testing.T) {
	const site = "site.example.com"
	fx := newRunFx(t, site)
	fx.writeSelf(fxSelf, false)
	fx.replicaFor[fx.prefix(site)] = fx.empty
	fx.holdLease(site)
	prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: at("2026-11-11T03:00:00Z"), Hosts: map[string]dbverify.Verdict{
		site: {Result: dbverify.ResultPassed, Identity: fx.identity(site), FirstSeen: at("2026-11-02T03:00:00Z"),
			VerifiedAt: at("2026-11-11T03:00:00Z"), LastDecidedAt: at("2026-11-11T03:00:00Z"), TXID: 9},
	}}
	if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
		t.Fatal(err)
	}
	under := fx.store
	fx.store = &firstGetFails{Store: under, key: dbverify.KeyFor(fxSelf)}

	// Night A: the read fails. Nothing is published, bucket or local.
	var code int
	out := captureStdout(t, func() { code = fx.runner().run(context.Background()) })
	if code == 0 {
		t.Fatalf("exited 0 over an unreadable record: %s\n%s", fx.logs, out)
	}
	fx.store = under
	if rec := fx.published(fxSelf); !rec.Hosts[site].OK() || rec.Hosts[site].TXID != 9 || len(rec.LeftOut) != 0 {
		t.Fatalf("the record was rewritten on a failed read: %+v", rec)
	}
	if _, err := fx.localCopy(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a local copy was written on a failed read (err %v)", err)
	}

	// Night B: the read succeeds. The history still shows data, so the
	// host is not left out.
	fx.clock.Advance(24 * time.Hour)
	fx.writeSelf(fxSelf, false)
	out = captureStdout(t, func() { code = fx.runner().run(context.Background()) })
	if code != 0 {
		t.Fatalf("night B exited %d: %s\n%s", code, fx.logs, out)
	}
	rec := fx.published(fxSelf)
	if len(rec.LeftOut) != 0 {
		t.Fatalf("left out %+v: the host once had data", rec.LeftOut)
	}
	if v, ok := rec.Hosts[site]; !ok || !v.Unverified() || v.Reason != ReasonNothingReplicated {
		t.Fatalf("%s: %+v (in record %v), want unverified/nothing_replicated", site, v, ok)
	}
}

// firstGetFails fails the first read of key, then reads through.
type firstGetFails struct {
	release.Store
	key    string
	mu     sync.Mutex
	failed bool
}

func (s *firstGetFails) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	fail := key == s.key && !s.failed
	if fail {
		s.failed = true
	}
	s.mu.Unlock()
	if fail {
		return nil, "", errors.New("s3: get: SlowDown")
	}
	return s.Store.Get(ctx, key)
}
