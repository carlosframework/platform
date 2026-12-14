package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// trafficStore counts the analytics reads under it, can fail one app's
// LIST, and can hold every read until released.
type trafficStore struct {
	release.Store
	mu      sync.Mutex
	lists   map[string]int // LIST count by app
	failApp map[string]bool
	hold    chan struct{} // non-nil: analytics reads wait for it to close
	entered chan struct{} // gets a token when a read starts waiting
}

func (s *trafficStore) gate(ctx context.Context, key string) error {
	if !strings.Contains(key, "/analytics/") {
		return nil
	}
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if hold == nil {
		return nil
	}
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-hold:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *trafficStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if strings.Contains(prefix, "/analytics/") {
		parts := strings.Split(prefix, "/")
		app := parts[2]
		s.mu.Lock()
		s.lists[app]++
		fail := s.failApp[app]
		s.mu.Unlock()
		if err := s.gate(ctx, prefix); err != nil {
			return nil, err
		}
		if fail {
			return nil, errors.New("test: list refused")
		}
	}
	return s.Store.ListDirs(ctx, prefix)
}

func (s *trafficStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.gate(ctx, key); err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

func (s *trafficStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if err := s.gate(ctx, key); err != nil {
		return nil, "", err
	}
	return release.OpenObject(ctx, s.Store, key)
}

func (s *trafficStore) listed(app string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lists[app]
}

func (s *trafficStore) setHold(c chan struct{}) {
	s.mu.Lock()
	s.hold = c
	s.mu.Unlock()
}

func (s *trafficStore) setFail(app string, on bool) {
	s.mu.Lock()
	s.failApp[app] = on
	s.mu.Unlock()
}

type trafficFixture struct {
	fx    *consoleFixture
	store *trafficStore
	acct  *Account
	clock *time.Time
	mu    sync.Mutex
}

func (f *trafficFixture) setNow(t time.Time) {
	f.mu.Lock()
	*f.clock = t
	f.mu.Unlock()
}

func newTrafficFixture(t *testing.T) *trafficFixture {
	t.Helper()
	ts := &trafficStore{lists: map[string]int{}, failApp: map[string]bool{}, entered: make(chan struct{}, 64)}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		ts.Store = s
		return ts
	}})
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"kass", "blog"} {
		fx.addRoute(t, registry.Route{Host: fmt.Sprintf("%s.example.com", app), App: app, Account: fx.sqid, Kind: "instance", Status: "ready"})
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(err)
	}
	f := &trafficFixture{fx: fx, store: ts, acct: acct}
	clock := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	f.clock = &clock
	fx.srv.opNow = func() time.Time {
		f.mu.Lock()
		defer f.mu.Unlock()
		return *f.clock
	}
	return f
}

// startWorker runs the worker until the test ends.
func (f *trafficFixture) startWorker(t *testing.T) (cancel context.CancelFunc, done chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan struct{})
	go func() { defer close(done); f.fx.srv.RunAppTraffic(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return cancel, done
}

// page is the Apps list's fill for both deployed apps, as the page does it.
func (f *trafficFixture) page(t *testing.T, apps ...string) map[string]*appRow {
	t.Helper()
	if len(apps) == 0 {
		apps = []string{"kass", "blog"}
	}
	var p page
	for _, a := range apps {
		p.Apps = append(p.Apps, appRow{App: a, URL: a + ".example.com", Verdict: "ok"})
	}
	due, err := f.fx.srv.fillAppLists(context.Background(), &p, f.acct, "paul@keymail.dev", "")
	if err != nil {
		t.Fatal(err)
	}
	f.fx.srv.queueTraffic(f.acct, due)
	out := map[string]*appRow{}
	for i := range p.Apps {
		out[p.Apps[i].App] = &p.Apps[i]
	}
	return out
}

func (f *trafficFixture) seedDays(t *testing.T, app string, box string, from time.Time, pv func(i int) int64) {
	t.Helper()
	for i := 0; i < 7; i++ {
		d := from.AddDate(0, 0, i).Format("2006-01-02")
		key, err := analytics.DayKey(f.fx.sqid, app, box, d)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.fx.rel.Get(context.Background(), key); err == nil {
			continue
		}
		body := fmt.Sprintf(`{"v":1,"date":%q,"hours":{"3":{"pv":%d}}}`, d, pv(i))
		if _, err := f.fx.rel.Put(context.Background(), key, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *trafficFixture) idle() bool {
	c := &f.fx.srv.appTraffic
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queued) == 0
}

func (f *trafficFixture) traffic(t *testing.T, app string) *appTraffic {
	return f.page(t, app)[app].Traffic
}

var w1 = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) // first day of the window at 2026-12-14

func TestAppTrafficWindow(t *testing.T) {
	cases := []struct{ now, from, to string }{
		{"2026-12-14T00:00:00Z", "2026-12-06", "2026-12-12"},
		{"2026-12-14T00:14:59Z", "2026-12-06", "2026-12-12"},
		{"2026-12-14T00:15:00Z", "2026-12-07", "2026-12-13"},
		{"2026-12-14T23:59:00Z", "2026-12-07", "2026-12-13"},
		{"2026-03-01T00:15:00Z", "2026-02-22", "2026-02-28"},
		{"2026-03-01T00:14:00Z", "2026-02-21", "2026-02-27"},
	}
	for _, c := range cases {
		now, _ := time.Parse(time.RFC3339, c.now)
		from, to := appTrafficWindow(now)
		if from.Format("2006-01-02") != c.from || to.Format("2006-01-02") != c.to || to.Sub(from) != 6*24*time.Hour {
			t.Errorf("%s: window %s..%s", c.now, from.Format("2006-01-02"), to.Format("2006-01-02"))
		}
	}
}

func TestAppTrafficSumsBoxes(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return int64(i + 1) })
	f.seedDays(t, "kass", "box2", w1, func(i int) int64 { return int64(10 * (i + 1)) })
	f.startWorker(t)
	f.page(t)
	waitFor(t, "kass line", func() bool { return f.traffic(t, "kass") != nil })
	got := f.traffic(t, "kass")
	if got.Last != "2026-12-13" || got.Views != [7]int64{11, 22, 33, 44, 55, 66, 77} {
		t.Fatalf("traffic = %+v", got)
	}
	// blog has no views: a successful read of zeros is a flat line, not a
	// missing one, and there is no second read.
	waitFor(t, "idle", f.idle)
	if b := f.traffic(t, "blog"); b == nil || b.Views != [7]int64{} {
		t.Fatalf("an app with no views = %+v, want seven zeros", b)
	}
}

func TestAppTrafficReadsOncePerWindow(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return 3 })
	f.seedDays(t, "blog", "box1", w1, func(i int) int64 { return 4 })
	f.startWorker(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); f.page(t) }()
	}
	wg.Wait()
	waitFor(t, "both lines", func() bool { return f.traffic(t, "kass") != nil && f.traffic(t, "blog") != nil })
	for i := 0; i < 10; i++ {
		f.page(t)
	}
	waitFor(t, "idle", f.idle)
	if k, b := f.store.listed("kass"), f.store.listed("blog"); k != 1 || b != 1 {
		t.Fatalf("reads = kass %d, blog %d; want 1 each", k, b)
	}
	// Still the same window a minute before 00:15 UTC.
	f.setNow(time.Date(2026, 12, 14, 23, 59, 0, 0, time.UTC))
	f.page(t)
	waitFor(t, "idle", f.idle)
	if k := f.store.listed("kass"); k != 1 {
		t.Fatalf("read again inside the window: %d", k)
	}
	f.seedDays(t, "kass", "box1", w1.AddDate(0, 0, 1), func(i int) int64 { return 9 })
	f.setNow(time.Date(2026, 12, 15, 0, 15, 0, 0, time.UTC))
	f.page(t)
	waitFor(t, "new window", func() bool { t := f.traffic(t, "kass"); return t != nil && t.Last == "2026-12-14" })
	// The old counts were drawn at their own dates until then.
	waitFor(t, "idle", f.idle)
	if k, b := f.store.listed("kass"), f.store.listed("blog"); k != 2 || b != 2 {
		t.Fatalf("reads = kass %d, blog %d; want 2 each", k, b)
	}
}

func TestAppTrafficFailureWaits(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return 3 })
	f.seedDays(t, "blog", "box1", w1, func(i int) int64 { return 4 })
	f.seedDays(t, "kass", "box1", w1.AddDate(0, 0, 1), func(i int) int64 { return 8 })
	f.seedDays(t, "blog", "box1", w1.AddDate(0, 0, 1), func(i int) int64 { return 9 })
	f.startWorker(t)
	f.page(t)
	waitFor(t, "both lines", func() bool { return f.traffic(t, "kass") != nil && f.traffic(t, "blog") != nil })
	waitFor(t, "idle", f.idle)

	f.setNow(time.Date(2026, 12, 15, 0, 30, 0, 0, time.UTC))
	f.store.setFail("kass", true)
	f.page(t)
	waitFor(t, "blog refreshed", func() bool { b := f.traffic(t, "blog"); return b != nil && b.Last == "2026-12-14" })
	waitFor(t, "idle", f.idle)
	if k := f.store.listed("kass"); k != 2 {
		t.Fatalf("kass reads = %d, want 2 (one per window)", k)
	}
	if k := f.traffic(t, "kass"); k == nil || k.Last != "2026-12-13" || k.Views[0] != 3 {
		t.Fatalf("kass lost its last counts: %+v", k)
	}
	f.setNow(time.Date(2026, 12, 15, 0, 35, 0, 0, time.UTC))
	f.page(t)
	waitFor(t, "idle", f.idle)
	if k := f.store.listed("kass"); k != 2 {
		t.Fatalf("kass read again inside 10 minutes: %d", k)
	}
	f.setNow(time.Date(2026, 12, 15, 0, 41, 0, 0, time.UTC))
	f.page(t)
	waitFor(t, "retry", func() bool { return f.store.listed("kass") == 3 })
}

func TestAppTrafficKey(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return 6 })
	f.startWorker(t)
	f.page(t, "kass")
	waitFor(t, "kass line", func() bool { return f.traffic(t, "kass") != nil })
	waitFor(t, "idle", f.idle)

	if _, err := f.fx.st.db.Exec(`UPDATE apps SET app = 'kass2' WHERE account_id = ? AND app = 'kass'`, OpsAccountID); err != nil {
		t.Fatal(err)
	}
	if got := f.page(t, "kass2")["kass2"].Traffic; got == nil || got.Views[0] != 6 {
		t.Fatalf("a rename lost the counts: %+v", got)
	}
	if _, err := f.fx.st.db.Exec(`UPDATE apps SET deleted_at = 1 WHERE account_id = ? AND app = 'kass2'`, OpsAccountID); err != nil {
		t.Fatal(err)
	}
	if err := f.fx.st.PurgeAppRow(OpsAccountID, "kass2"); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.fx.st.CreateAppIn(OpsAccountID, "kass2", "paul@keymail.dev", time.Now()); err != nil || !ok {
		t.Fatalf("create = %v %v", ok, err)
	}
	if got := f.page(t, "kass2")["kass2"].Traffic; got != nil {
		t.Fatalf("a new app of the same name showed %+v", got)
	}
}

func TestAppTrafficWithoutABucket(t *testing.T) {
	f := newTrafficFixture(t)
	f.fx.srv.cfg.Releases = nil
	rows := f.page(t)
	if rows["kass"].Traffic != nil {
		t.Fatal("a line with no bucket")
	}
	c := &f.fx.srv.appTraffic
	c.mu.Lock()
	n := len(c.queued)
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("queued %d accounts with no bucket", n)
	}
}

func TestAppTrafficStops(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return 5 })
	f.store.setHold(make(chan struct{}))
	cancel, done := f.startWorker(t)
	f.page(t)
	select {
	case <-f.store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never reached a read")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunAppTraffic did not return")
	}
}

func TestAppSpark(t *testing.T) {
	cases := []struct {
		name  string
		views [7]int64
		want  string
	}{
		{"rising", [7]int64{1, 2, 3, 4, 5, 6, 7}, "2.0,15.7 11.3,13.4 20.7,11.1 30.0,8.9 39.3,6.6 48.7,4.3 58.0,2.0"},
		{"one busy day", [7]int64{0, 0, 9, 0, 0, 0, 0}, "2.0,18.0 11.3,18.0 20.7,2.0 30.0,18.0 39.3,18.0 48.7,18.0 58.0,18.0"},
		{"all zero", [7]int64{}, "2.0,18.0 11.3,18.0 20.7,18.0 30.0,18.0 39.3,18.0 48.7,18.0 58.0,18.0"},
		{"huge", [7]int64{1 << 40, 1, 0, 1 << 39, 0, 0, 1 << 40}, ""},
	}
	for _, c := range cases {
		got := appTraffic{Last: "2026-12-13", Views: c.views}.Spark()
		if c.want != "" && got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		pts := strings.Fields(got)
		if len(pts) != 7 {
			t.Fatalf("%s: %d points", c.name, len(pts))
		}
		for _, p := range pts {
			var x, y float64
			if _, err := fmt.Sscanf(p, "%f,%f", &x, &y); err != nil || x < 2 || x > 58 || y < 2 || y > 18 {
				t.Errorf("%s: point %q outside the box", c.name, p)
			}
		}
	}
}

func TestAppTrafficDrawableAge(t *testing.T) {
	tr := appTraffic{Last: "2026-12-06", Views: [7]int64{1}}
	if !tr.drawable("2026-12-13") {
		t.Error("counts seven days older than the window's end are not drawn")
	}
	tr.Last = "2026-12-05"
	if tr.drawable("2026-12-13") {
		t.Error("counts eight days older than the window's end are drawn")
	}
	if !(appTraffic{Last: "2026-12-13"}).drawable("2026-12-13") {
		t.Error("seven zeros are not drawn")
	}
}

func TestAppTrafficZeroIsACount(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return 0 })
	f.startWorker(t)
	f.page(t, "kass")
	waitFor(t, "kass counted", func() bool { return f.traffic(t, "kass") != nil })
	waitFor(t, "idle", f.idle)
	c := signInPaul(t, f.fx)
	_, _, body := get(t, c, f.fx.u("/"))
	flat := `<polyline points="2.0,18.0 11.3,18.0 20.7,18.0 30.0,18.0 39.3,18.0 48.7,18.0 58.0,18.0"/>`
	i := strings.Index(body, `data-app-name="kass"`)
	row := body[i : i+strings.Index(body[i:], "</li>")]
	if !strings.Contains(row, flat) || strings.Contains(row, `<path d="M2 10H58"/>`) {
		t.Fatalf("kass with seven zero days does not draw the flat line:\n%s", row)
	}
}

// countLives counts the worker's account queries.
func (f *trafficFixture) countLives() *atomic.Int32 {
	var n atomic.Int32
	f.fx.srv.appTraffic.lives = func(ctx context.Context, id int64) ([]AppLife, error) {
		n.Add(1)
		return f.fx.st.AppLivesIn(ctx, id)
	}
	return &n
}

func TestAppTrafficReadsAccountLivesOnce(t *testing.T) {
	f := newTrafficFixture(t)
	if _, err := f.fx.st.CreateAppIn(OpsAccountID, "third", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	f.fx.addRoute(t, registry.Route{Host: "third.example.com", App: "third", Account: f.fx.sqid, Kind: "instance", Status: "ready"})
	for _, a := range []string{"kass", "blog", "third"} {
		f.seedDays(t, a, "box1", w1, func(i int) int64 { return 5 })
	}
	n := f.countLives()
	f.startWorker(t)
	f.page(t, "kass", "blog", "third")
	waitFor(t, "three lines", func() bool {
		return f.traffic(t, "kass") != nil && f.traffic(t, "blog") != nil && f.traffic(t, "third") != nil
	})
	waitFor(t, "idle", f.idle)
	if got := n.Load(); got != 1 {
		t.Fatalf("the worker queried the account %d times for three apps, want 1", got)
	}
}

// An app deleted and recreated during the pass has another lifetime, so
// counts read for the old one are never shown for the new one.
func TestAppTrafficRecreatedDuringPassShowsNoLine(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return 5 })
	f.seedDays(t, "blog", "box1", w1, func(i int) int64 { return 5 })
	hold := make(chan struct{})
	f.store.setHold(hold)
	f.startWorker(t)
	f.page(t)
	select {
	case <-f.store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never reached a read")
	}
	again := "blog"
	if f.store.listed("blog") > 0 {
		again = "kass"
	}
	if _, err := f.fx.st.db.Exec(`UPDATE apps SET deleted_at = 1 WHERE account_id = ? AND app = ?`, OpsAccountID, again); err != nil {
		t.Fatal(err)
	}
	if err := f.fx.st.PurgeAppRow(OpsAccountID, again); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.fx.st.CreateAppIn(OpsAccountID, again, "paul@keymail.dev", time.Now()); err != nil || !ok {
		t.Fatalf("create = %v %v", ok, err)
	}
	close(hold)
	waitFor(t, "idle", f.idle)
	if got := f.traffic(t, again); got != nil {
		t.Fatalf("the recreated %s shows %+v", again, got)
	}
}

func TestAppsPageNeverWaitsForTraffic(t *testing.T) {
	f := newTrafficFixture(t)
	f.seedDays(t, "kass", "box1", w1, func(i int) int64 { return 5 })
	hold := make(chan struct{})
	f.store.setHold(hold)
	f.startWorker(t)
	c := signInPaul(t, f.fx)
	c.Timeout = 3 * time.Second
	if status, _, _ := get(t, c, f.fx.u("/")); status != http.StatusOK {
		t.Fatalf("first page = %d", status)
	}
	select {
	case <-f.store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never reached a read")
	}
	_, _, body := get(t, c, f.fx.u("/"))
	i := strings.Index(body, `data-app-name="kass"`)
	row := body[i : i+strings.Index(body[i:], "</li>")]
	if !strings.Contains(row, `<path d="M2 10H58"/>`) || strings.Contains(row, "<polyline") {
		t.Fatal("while the read is held the row is not the dashed line")
	}
	close(hold)
	waitFor(t, "kass line", func() bool { return f.traffic(t, "kass") != nil })
	_, _, body = get(t, c, f.fx.u("/"))
	i = strings.Index(body, `data-app-name="kass"`)
	if !strings.Contains(body[i:i+strings.Index(body[i:], "</li>")], "<polyline") {
		t.Fatal("after the read the row has no line")
	}
}

func TestAppTrafficEvictionProtectsTheBudget(t *testing.T) {
	c := &appTrafficCache{max: 2}
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	win := "2026-12-13"
	a, b, x := appTrafficKey{1, "a"}, appTrafficKey{1, "b"}, appTrafficKey{1, "c"}
	for i, k := range []appTrafficKey{a, b} {
		if !c.begin(k, win, t0.Add(time.Duration(i)*time.Second)) {
			t.Fatal("begin refused with room")
		}
		c.finish(k, win, appTraffic{Last: win})
	}
	if c.begin(x, win, t0.Add(time.Minute)) {
		t.Fatal("a third app was admitted over two protected entries")
	}
	if tr, _ := c.lookup(a, win, t0.Add(time.Minute)); tr == nil {
		t.Fatal("a protected entry was evicted")
	}
	if _, due := c.lookup(b, win, t0.Add(time.Minute)); due {
		t.Fatal("a read inside the window is due again")
	}
	// Next window, past the ten minutes: the old entries are no longer protected.
	next := "2026-12-14"
	later := t0.Add(24 * time.Hour)
	if !c.begin(x, next, later) {
		t.Fatal("no room opened at the next window")
	}
	// finish never evicts another entry: its own entry gone, the result drops.
	c.finish(a, next, appTraffic{Last: next, Views: [7]int64{9}})
	c.mu.Lock()
	n := len(c.entries)
	_, hasX := c.entries[x]
	c.mu.Unlock()
	if n > 2 || !hasX {
		t.Fatalf("finish evicted another entry: %d entries, x kept=%v", n, hasX)
	}
}

func TestAppTrafficQueueHoldsTwoHundredLifetimes(t *testing.T) {
	s := &Server{}
	due := map[string]bool{}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for i := 0; i < appTrafficJobMax+50; i++ {
		l := AppLife{App: fmt.Sprintf("a%d", i), Lifetime: fmt.Sprintf("l%d", i)}
		s.setTraffic(&Account{ID: 1}, &appRow{App: l.App, URL: l.App + ".example.com", Verdict: "ok"}, l, "2026-12-13", now, due)
	}
	if len(due) != appTrafficJobMax {
		t.Fatalf("%d lifetimes marked due, want %d", len(due), appTrafficJobMax)
	}
}

func TestAppsPageWithoutReleasesDrawsDashedLines(t *testing.T) {
	f := newTrafficFixture(t)
	f.fx.srv.cfg.Releases = nil
	c := signInPaul(t, f.fx)
	status, _, body := get(t, c, f.fx.u("/"))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if strings.Count(body, `<path d="M2 10H58"/>`) < 2 || strings.Contains(body, "<polyline") {
		t.Fatal("rows with no counts do not all draw the dashed line")
	}
}
