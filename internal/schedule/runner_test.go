package schedule

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

type fakeDeliverer struct {
	mu     sync.Mutex
	status int
	err    error
	calls  []*http.Request
	hosts  []string
}

func (f *fakeDeliverer) Deliver(_ context.Context, rt registry.Route, req *http.Request) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	f.hosts = append(f.hosts, rt.Host)
	return f.status, f.err
}

func runnerFixture(t *testing.T, d *fakeDeliverer) (*registry.Registry, *Runner) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "a.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "app", Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Reg: reg, Deliver: d, Timeout: time.Minute, Box: "box1", Build: "test",
		Token: func(string) (string, error) { return "tok", nil }}
	return reg, r
}

func TestClassify(t *testing.T) {
	cases := []struct {
		status int
		err    error
		want   Outcome
	}{
		{204, nil, Outcome{Status: "204", Retry: false}},
		{200, nil, Outcome{Status: "200", Retry: false}},
		{404, nil, Outcome{Status: "404 (app refused)", Retry: false}},
		{403, nil, Outcome{Status: "403 (app refused)", Retry: false}},
		{302, nil, Outcome{Status: "302 (app refused)", Retry: false}},
		{500, nil, Outcome{Status: "500", Retry: true}},
		{503, nil, Outcome{Status: "503", Retry: true}},
		{429, nil, Outcome{Status: "429", Retry: true}},
		{408, nil, Outcome{Status: "408", Retry: true}},
		{0, errors.New("instance failed to wake"), Outcome{Status: "503: instance failed to wake", Retry: true}},
		{0, ErrTimeout, Outcome{Status: "timeout after 1m0s", Retry: false}},
	}
	for _, c := range cases {
		if got := classify(c.status, c.err, time.Minute); got != c.want {
			t.Errorf("classify(%d, %v) = %+v, want %+v", c.status, c.err, got, c.want)
		}
	}
}

func TestBuildRequestCarriesTheContract(t *testing.T) {
	rt := registry.Route{Host: "a.bab.oncarlos.com"}
	tm := registry.Timer{Name: "sync", Kind: KindSchedule, Path: "/jobs/sync?x=1", NextAt: 1787004000}
	req := BuildRequest(rt, tm, "tok", "abc")
	if req.Method != http.MethodPost || req.Host != rt.Host || req.URL.Path != "/jobs/sync" || req.URL.RawQuery != "x=1" {
		t.Fatalf("req = %s %s %s", req.Method, req.Host, req.URL)
	}
	h := req.Header
	if h.Get("Authorization") != "Bearer tok" || h.Get("X-Carlos-Schedule") != "sync" || h.Get("X-Carlos-Schedule-Kind") != "schedule" ||
		h.Get("X-Carlos-Schedule-At") != "1787004000" || h.Get("User-Agent") != "carlos-schedule/abc" || req.ContentLength != 0 {
		t.Fatalf("headers = %v", h)
	}
}

func TestTickFiresDueAdvancesScheduleAndFinishesOnce(t *testing.T) {
	d := &fakeDeliverer{status: 204}
	reg, r := runnerFixture(t, d)
	now := at("2026-08-23T13:07:00Z")
	r.Now = func() time.Time { return now }
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "sync", Kind: KindSchedule, Spec: "every 6h0m0s", Path: "/jobs/sync", NextAt: now.Unix() - 5})
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "remind", Kind: KindOnce, Spec: "at 1", Path: "/r", NextAt: 1})
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "later", Kind: KindSchedule, Spec: "every 1h0m0s", Path: "/l", NextAt: now.Unix() + 60})
	var events []string
	r.Event = func(_ registry.Route, level, msg string) { events = append(events, level+": "+msg) }
	var reports int
	r.Report = func(registry.Route, Status) { reports++ }
	r.Tick(context.Background())
	if len(d.calls) != 2 {
		t.Fatalf("delivered %d, want 2 (not the future one)", len(d.calls))
	}
	sync, _ := reg.GetTimer("a.bab.oncarlos.com", "sync")
	if sync.LastStatus != "204" || sync.LastAt != now.Unix() || sync.NextAt != at("2026-08-23T18:00:00Z").Unix() || sync.Attempts != 0 {
		t.Fatalf("sync = %+v", sync)
	}
	once, _ := reg.GetTimer("a.bab.oncarlos.com", "remind")
	if once.NextAt != 0 || once.LastStatus != "204" {
		t.Fatalf("once = %+v", once)
	}
	if len(events) != 2 || events[0][:5] != "info:" {
		t.Fatalf("events = %v", events)
	}
	if reports != 1 { // one report per host per tick, not per timer
		t.Fatalf("reports = %d", reports)
	}
}

func TestTickRetriesWithBackoffThenGivesUp(t *testing.T) {
	d := &fakeDeliverer{status: 503}
	reg, r := runnerFixture(t, d)
	now := at("2026-08-23T13:07:00Z")
	r.Now = func() time.Time { return now }
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "sync", Kind: KindSchedule, Spec: "every 6h0m0s", Path: "/jobs/sync", NextAt: now.Unix()})
	wantBackoff := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for i, b := range wantBackoff {
		r.Tick(context.Background())
		tm, _ := reg.GetTimer("a.bab.oncarlos.com", "sync")
		if tm.Attempts != i+1 || tm.NextAt != now.Add(b).Unix() || tm.LastStatus != "503" {
			t.Fatalf("attempt %d: %+v (want next=+%s)", i+1, tm, b)
		}
		now = now.Add(b)
	}
	r.Tick(context.Background()) // 5th failure: give up, advance to the natural next
	tm, _ := reg.GetTimer("a.bab.oncarlos.com", "sync")
	if tm.Attempts != 0 || tm.LastStatus != "failed after 5 attempts: 503" || tm.NextAt != at("2026-08-23T18:00:00Z").Unix() {
		t.Fatalf("after giving up: %+v", tm)
	}
}

func TestBackoffNeverPassesTheNaturalNext(t *testing.T) {
	d := &fakeDeliverer{status: 503}
	reg, r := runnerFixture(t, d)
	now := at("2026-08-23T13:59:30Z") // next natural 1m fire is 14:00:00, 30s away
	r.Now = func() time.Time { return now }
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "m", Kind: KindSchedule, Spec: "every 1m0s", Path: "/m", NextAt: now.Unix()})
	r.Tick(context.Background())
	tm, _ := reg.GetTimer("a.bab.oncarlos.com", "m")
	if tm.NextAt != at("2026-08-23T14:00:00Z").Unix() {
		t.Fatalf("next = %d, want the natural next, not now+1m", tm.NextAt)
	}
}

func TestAppRefusalDoesNotRetry(t *testing.T) {
	d := &fakeDeliverer{status: 404}
	reg, r := runnerFixture(t, d)
	now := at("2026-08-23T13:07:00Z")
	r.Now = func() time.Time { return now }
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "o", Kind: KindOnce, Spec: "at 1", Path: "/o", NextAt: 1})
	var levels []string
	r.Event = func(_ registry.Route, level, _ string) { levels = append(levels, level) }
	r.Tick(context.Background())
	tm, _ := reg.GetTimer("a.bab.oncarlos.com", "o")
	if tm.NextAt != 0 || tm.LastStatus != "404 (app refused)" || tm.Attempts != 0 {
		t.Fatalf("%+v", tm)
	}
	if len(levels) != 1 || levels[0] != "warn" {
		t.Fatalf("levels = %v", levels)
	}
}

func TestTimeoutCountsAsDelivered(t *testing.T) {
	d := &fakeDeliverer{err: ErrTimeout}
	reg, r := runnerFixture(t, d)
	now := at("2026-08-23T13:07:00Z")
	r.Now = func() time.Time { return now }
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "s", Kind: KindSchedule, Spec: "every 6h0m0s", Path: "/s", NextAt: now.Unix()})
	r.Tick(context.Background())
	tm, _ := reg.GetTimer("a.bab.oncarlos.com", "s")
	if tm.Attempts != 0 || tm.LastStatus != "timeout after 1m0s" || tm.NextAt != at("2026-08-23T18:00:00Z").Unix() {
		t.Fatalf("%+v", tm)
	}
}

func TestNoTokenIsRecordedNotDelivered(t *testing.T) {
	d := &fakeDeliverer{status: 204}
	reg, r := runnerFixture(t, d)
	r.Token = func(string) (string, error) { return "", errors.New("no CARLOS_ADMIN_TOKEN") }
	now := at("2026-08-23T13:07:00Z")
	r.Now = func() time.Time { return now }
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "s", Kind: KindSchedule, Spec: "every 6h0m0s", Path: "/s", NextAt: now.Unix()})
	r.Tick(context.Background())
	if len(d.calls) != 0 {
		t.Fatal("delivered without a token")
	}
	tm, _ := reg.GetTimer("a.bab.oncarlos.com", "s")
	if tm.Attempts != 1 || tm.LastStatus != "no instance token: no CARLOS_ADMIN_TOKEN" {
		t.Fatalf("%+v", tm)
	}
}

func TestTickSkipsRowsWhoseRouteIsGone(t *testing.T) {
	d := &fakeDeliverer{status: 204}
	reg, r := runnerFixture(t, d)
	reg.UpsertTimer(registry.Timer{Host: "ghost.bab.oncarlos.com", Name: "s", Kind: KindSchedule, Spec: "every 6h0m0s", Path: "/s", NextAt: 1})
	r.Tick(context.Background())
	if len(d.calls) != 0 {
		t.Fatal("delivered to a host with no route")
	}
}
