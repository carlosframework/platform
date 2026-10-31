package console

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/usage"
)

// TestUsageDayDateFleetEdgeDay: a fleet box's edge day, written through its
// store rebased under fleets/<fleet>/, is a day object the cache knows, so a
// settled fleet day is kept like a root one. A deeper path is not.
func TestUsageDayDateFleetEdgeDay(t *testing.T) {
	if got, ok := usageDayDate("fleets/f1/usage/edge/box-a/days/2026-11-02.json"); !ok || got != "2026-11-02" {
		t.Errorf("fleet edge day = %q, %v; want 2026-11-02, true", got, ok)
	}
	for _, key := range []string{
		"fleets/f1/usage/edge/box-a/x/days/2026-11-02.json",
		"fleets/f1/usage/edge/../days/2026-11-02.json",
		"fleets/f1/usage/edge/./days/2026-11-02.json",
		"fleets/f1/usage/edge//days/2026-11-02.json",
		"fleets/../usage/edge/box-a/days/2026-11-02.json",
		"fleets/./usage/edge/box-a/days/2026-11-02.json",
		"fleets//usage/edge/box-a/days/2026-11-02.json",
		"fleets/../metrics/boxes/box-a/days/2026-11-02.json",
		"usage/edge/../days/2026-11-02.json",
	} {
		if got, ok := usageDayDate(key); ok {
			t.Errorf("usageDayDate(%q) = %q, true; want not a day object", key, got)
		}
	}
}

// TestUsageDayCacheKeepsGuardDay: an edge day carrying guard tallies is
// still a day the settled-day cache keeps. The Protection tab reads its
// days through usageDayReader, so a settled day read once is answered from
// the cache the next time, tallies and all, without reaching the bucket.
func TestUsageDayCacheKeepsGuardDay(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	at := now.AddDate(0, 0, -3)
	date := usage.DayOf(at)
	if !usageDaySettled(date, now) {
		t.Fatalf("%s is not settled at %s; the test needs a settled day", date, now)
	}
	host := "shop.example.com"
	key := usage.EdgeDayKey("box-a", date)
	for h := 0; h < 24; h++ {
		hourAt := time.Date(at.Year(), at.Month(), at.Day(), h, 5, 0, 0, time.UTC)
		groups := map[string]int64{}
		for g := 0; g < 16; g++ {
			groups["probe/group"+string(rune('a'+g))] = 1
		}
		f := usage.EdgeFlush{
			Rows: map[string]usage.EdgeRow{host: {Account: "bab", App: "shop", Requests: 40}},
			Guard: map[string]usage.GuardDelta{usage.GuardKey(host, "bab", "shop"): {
				Host: host, Account: "bab", App: "shop", Checked: 40, Watch: 16, Block: 2, Groups: groups,
			}},
		}
		if err := usage.UpsertEdgeDay(ctx, fx.rel, "box-a", hourAt, f); err != nil {
			t.Fatal(err)
		}
	}

	bucket := fx.srv.cfg.Releases
	logged := &edKeyLog{Store: bucket}
	fx.srv.cfg.Releases = logged
	t.Cleanup(func() { fx.srv.cfg.Releases = bucket })

	read := func(label string) usage.EdgeDay {
		t.Helper()
		body, _, err := fx.srv.usageDayReader(now).Get(ctx, key)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		var day usage.EdgeDay
		if err := json.Unmarshal(body, &day); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		tally := day.Guard[usage.GuardKey(host, "bab", "shop")]
		if len(tally.Hours) != 24 || len(tally.Groups) != 16 || tally.Hours["09"].Checked != 40 {
			t.Fatalf("%s: guard tally has %d hours, %d groups, hour 09 %+v; want 24, 16, 40 checked",
				label, len(tally.Hours), len(tally.Groups), tally.Hours["09"])
		}
		return day
	}
	read("first read")
	if n, _ := fx.srv.usageDays.held(); n != 1 {
		t.Fatalf("the cache holds %d entries after the first read, want the guard day", n)
	}
	reached := func() int {
		n := 0
		for _, s := range logged.seen {
			if strings.HasSuffix(s, " "+key) {
				n++
			}
		}
		return n
	}
	first := reached()
	if first != 1 {
		t.Fatalf("the first read reached the bucket %d times for %s (%v), want once", first, key, logged.seen)
	}
	read("second read")
	if got := reached(); got != first {
		t.Errorf("the second read reached the bucket for %s (%v); want it answered from the cache", key, logged.seen)
	}
}
