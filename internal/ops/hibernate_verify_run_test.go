package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbverify"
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
	publish := func(r map[string]dbverify.Verdict) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, len(r))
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
	if pub.publish(nil) {
		t.Fatal("a failed upload reported success")
	}
	store.fail = false
	if !pub.publish(nil) {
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
