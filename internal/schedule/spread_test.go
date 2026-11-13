package schedule

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// spreadFixture is n hibernating instances of bab/app on one box.
func spreadFixture(t *testing.T, n int) (*registry.Registry, *release.DirStore, []string) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	var hosts []string
	for i := 0; i < n; i++ {
		host := fmt.Sprintf("t%03d.bab.oncarlos.com", i)
		hosts = append(hosts, host)
		if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Account: "bab", App: "app", Status: "ready", Hibernate: true}); err != nil {
			t.Fatal(err)
		}
	}
	return reg, release.NewDirStore(t.TempDir()), hosts
}

func convergeAt(t *testing.T, reg *registry.Registry, st release.Store, now time.Time) {
	t.Helper()
	c := NewConverger(reg, st, "box1", nil)
	c.Now = func() time.Time { return now }
	if err := c.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func nextAts(t *testing.T, reg *registry.Registry, hosts []string, name string) map[string]registry.Timer {
	t.Helper()
	rows := map[string]registry.Timer{}
	for _, h := range hosts {
		tm, err := reg.GetTimer(h, name)
		if err != nil {
			t.Fatalf("%s/%s: %v", h, name, err)
		}
		rows[h] = *tm
	}
	return rows
}

// The headline: one every-schedule fanned out to N instances gives N fire
// times spread over the period, the same ones after a restart, and each
// instance's next fire exactly one period after its own last.
func TestEveryScheduleIsSpreadAcrossItsInstances(t *testing.T) {
	const n = 100
	reg, st, hosts := spreadFixture(t, n)
	ctx := context.Background()
	now := at("2026-08-23T13:07:00Z")
	if _, err := UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sweep", Every: "1h", Path: "/jobs/sweep"}, now); err != nil {
		t.Fatal(err)
	}
	convergeAt(t, reg, st, now)

	first := nextAts(t, reg, hosts, "sweep")
	var times []int64
	distinct := map[int64]bool{}
	for h, tm := range first {
		if tm.NextAt <= now.Unix() || tm.NextAt > now.Add(time.Hour).Unix() {
			t.Fatalf("%s: next_at %d is not within one period of now", h, tm.NextAt)
		}
		if tm.DueAt != tm.NextAt {
			t.Fatalf("%s: due_at %d, next_at %d", h, tm.DueAt, tm.NextAt)
		}
		if !strings.HasPrefix(tm.Spec, "every 1h offset ") {
			t.Fatalf("%s: spec %q carries no offset", h, tm.Spec)
		}
		times = append(times, tm.NextAt)
		distinct[tm.NextAt] = true
	}
	if len(distinct) < n*9/10 {
		t.Fatalf("%d distinct fire times for %d hosts", len(distinct), n)
	}
	// Spread: no 15 minutes of the hour holds more than two fifths of them
	// (even is a quarter; stacked on the boundary, as before, is all).
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	peak := 0
	for i := range times {
		in := 0
		for j := range times {
			d := (times[j] - times[i] + 2*3600) % 3600
			if d < 900 {
				in++
			}
		}
		peak = max(peak, in)
	}
	if peak > n*2/5 {
		t.Fatalf("%d of %d instances fire inside one 15m window", peak, n)
	}
	t.Logf("%d instances on every 1h: at most %d fire inside any 15m", n, peak)

	// A restart: a new converger with no memory, later in the hour and
	// before anything fired. Not one row moves or is re-registered.
	convergeAt(t, reg, st, now.Add(30*time.Second))
	for h, tm := range nextAts(t, reg, hosts, "sweep") {
		if tm.NextAt != first[h].NextAt || tm.Spec != first[h].Spec || tm.Registration != first[h].Registration {
			t.Fatalf("%s: restart moved the row: %+v, was %+v", h, tm, first[h])
		}
	}
	// Declaring the same schedule again changes nothing either.
	if _, err := UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sweep", Every: "60m", Path: "/jobs/sweep"}, now); err != nil {
		t.Fatal(err)
	}
	convergeAt(t, reg, st, now.Add(40*time.Second))
	for h, tm := range nextAts(t, reg, hosts, "sweep") {
		if tm.NextAt != first[h].NextAt || tm.Registration != first[h].Registration {
			t.Fatalf("%s: re-declaring moved the row: %+v, was %+v", h, tm, first[h])
		}
	}

	// Fire them all through the runner, with the clock on the last one's
	// time: every row's next is its own last plus the period, exactly.
	d := &fakeDeliverer{status: 204}
	clock := &testClock{t: time.Unix(times[len(times)-1], 0)}
	r := &Runner{Reg: reg, Deliver: d, Timeout: time.Minute, Box: "box1", Build: "test", Now: clock.now,
		Token: func(string) (string, error) { return "tok", nil }}
	for i := 0; i < 10 && len(d.firedHosts()) < n; i++ {
		r.tick()
	}
	if got := d.firedHosts(); len(got) != n {
		t.Fatalf("delivered to %d hosts, want %d", len(got), n)
	}
	for h, tm := range nextAts(t, reg, hosts, "sweep") {
		if tm.NextAt-first[h].NextAt != 3600 {
			t.Fatalf("%s: next fire %ds after its last, want 3600", h, tm.NextAt-first[h].NextAt)
		}
		if tm.LastStatus != "204" || tm.Attempts != 0 {
			t.Fatalf("%s: %+v", h, tm)
		}
	}
	// And a restart after the fires leaves those where they are too.
	afterFire := nextAts(t, reg, hosts, "sweep")
	convergeAt(t, reg, st, clock.now().Add(time.Minute))
	for h, tm := range nextAts(t, reg, hosts, "sweep") {
		if tm.NextAt != afterFire[h].NextAt {
			t.Fatalf("%s: restart after a fire moved next_at %d → %d", h, afterFire[h].NextAt, tm.NextAt)
		}
	}
}

// A cron schedule names a wall-clock moment and a one-shot names an
// instant: neither is spread. An every-schedule declared aligned is not
// either.
func TestCronOnceAndAlignedAreNotSpread(t *testing.T) {
	reg, st, hosts := spreadFixture(t, 20)
	ctx := context.Background()
	now := at("2026-08-23T13:07:00Z")
	for _, sc := range []Schedule{
		{Name: "morning", Cron: "0 9 * * *", Path: "/jobs/morning"},
		{Name: "together", Every: "1h", Aligned: true, Path: "/jobs/together"},
	} {
		if _, err := UpsertSchedule(ctx, st, "bab", "app", sc, now); err != nil {
			t.Fatal(err)
		}
	}
	// The instance's own one-shot (ScheduleAt, off its control socket).
	wake := at("2026-08-23T13:30:00Z")
	onceSpec := Spec{Kind: KindOnce, At: wake}
	for _, h := range hosts {
		if err := reg.UpsertTimer(registry.Timer{Host: h, Name: "wake", Kind: KindOnce, Spec: onceSpec.String(), Path: "/wake", NextAt: wake.Unix(), DueAt: wake.Unix(), CreatedAt: now.Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	convergeAt(t, reg, st, now)

	for h, tm := range nextAts(t, reg, hosts, "morning") {
		if tm.Spec != "cron 0 9 * * *" || tm.NextAt != at("2026-08-24T09:00:00Z").Unix() {
			t.Fatalf("%s: cron row %+v", h, tm)
		}
	}
	for h, tm := range nextAts(t, reg, hosts, "together") {
		if tm.Spec != "every 1h" || tm.NextAt != at("2026-08-23T14:00:00Z").Unix() {
			t.Fatalf("%s: aligned row %+v", h, tm)
		}
	}
	for h, tm := range nextAts(t, reg, hosts, "wake") {
		if tm.Spec != onceSpec.String() || tm.NextAt != wake.Unix() || tm.DueAt != wake.Unix() {
			t.Fatalf("%s: once row %+v", h, tm)
		}
		sp, err := ParseSpec(tm.Spec)
		if err != nil || !sp.Next(now).Equal(wake) {
			t.Fatalf("%s: once Next = %v, %v", h, sp.Next(now), err)
		}
	}

	// --aligned is refused where it means nothing.
	if err := (Schedule{Name: "x", Cron: "0 9 * * *", Aligned: true, Path: "/p"}).Validate(); err == nil {
		t.Fatal("aligned cron accepted")
	}
}

// A box that upgrades holds rows on the old boundary. The first converge
// pass re-arms each at its spread time; declaring the schedule aligned
// puts them back together, and dropping the flag spreads them again at the
// same points.
func TestConvergeMovesBoundaryRowsToTheirSpreadTimesAndBack(t *testing.T) {
	reg, st, hosts := spreadFixture(t, 10)
	ctx := context.Background()
	now := at("2026-08-23T13:07:00Z")
	boundary := at("2026-08-23T14:00:00Z").Unix()
	for _, h := range hosts {
		if err := reg.UpsertTimer(registry.Timer{Host: h, Name: "sweep", Kind: KindSchedule, Spec: "every 1h", Path: "/jobs/sweep", NextAt: boundary, DueAt: boundary, CreatedAt: now.Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sweep", Every: "1h", Path: "/jobs/sweep"}, now)
	convergeAt(t, reg, st, now)
	spread := nextAts(t, reg, hosts, "sweep")
	for h, tm := range spread {
		sp, err := Schedule{Name: "sweep", Every: "1h", Path: "/jobs/sweep"}.SpecFor(h)
		if err != nil {
			t.Fatal(err)
		}
		if tm.Spec != sp.String() || tm.NextAt != sp.Next(now).Unix() || tm.NextAt > boundary+3600-1 {
			t.Fatalf("%s: row %+v, want spec %q next %d", h, tm, sp.String(), sp.Next(now).Unix())
		}
	}

	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sweep", Every: "1h", Aligned: true, Path: "/jobs/sweep"}, now)
	convergeAt(t, reg, st, now)
	for h, tm := range nextAts(t, reg, hosts, "sweep") {
		if tm.Spec != "every 1h" || tm.NextAt != boundary {
			t.Fatalf("%s: aligned row %+v", h, tm)
		}
	}

	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sweep", Every: "1h", Path: "/jobs/sweep"}, now)
	convergeAt(t, reg, st, now)
	for h, tm := range nextAts(t, reg, hosts, "sweep") {
		if tm.NextAt != spread[h].NextAt || tm.Spec != spread[h].Spec {
			t.Fatalf("%s: spread again at %d, was %d", h, tm.NextAt, spread[h].NextAt)
		}
	}
}

// The residency inputs still read true for a spread row: the earliest
// timer per host is its own spread time, and HoldsAwake compares the
// period, not the offset, to the idle window.
func TestSpreadRowsFeedTheResidencyRuleAndHoldsAwake(t *testing.T) {
	reg, st, hosts := spreadFixture(t, 5)
	ctx := context.Background()
	now := at("2026-08-23T13:07:00Z")
	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sweep", Every: "1h", Path: "/jobs/sweep"}, now)
	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "tight", Every: "5m", Path: "/jobs/tight"}, now)
	convergeAt(t, reg, st, now)
	earliest, err := reg.EarliestTimers()
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts {
		rows, _ := reg.TimersFor(h)
		want := int64(0)
		for _, r := range rows {
			if want == 0 || r.NextAt < want {
				want = r.NextAt
			}
		}
		if earliest[h] != want {
			t.Fatalf("%s: EarliestTimers %d, want %d", h, earliest[h], want)
		}
		rt, _ := reg.Get(h)
		status, err := StatusFor(reg, *rt, "box1", now, 15*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		for _, ts := range status.Timers {
			if ts.HoldsAwake != (ts.Name == "tight") {
				t.Fatalf("%s/%s: HoldsAwake = %v", h, ts.Name, ts.HoldsAwake)
			}
			if ts.NextAt <= now.Unix() {
				t.Fatalf("%s/%s: next_at %d not in the future", h, ts.Name, ts.NextAt)
			}
		}
	}
}
