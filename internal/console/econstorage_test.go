package console

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/usage"
)

// storageMonthCosts seeds every day of the wall clock's last month with an
// edge day and a storage day, lets damage change one storage day, reads
// the month as the billing sync does (LoadEconomics, over the bucket) and
// stores the view as the sync's, dated to overviewNow's month.
func storageMonthCosts(t *testing.T, fx *consoleFixture, sqid string, damage func(key string)) *EconomicsView {
	t.Helper()
	from, to := economicsPeriodBounds("last", time.Now().UTC())
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		date := usage.DayOf(d)
		putStoreJSON(t, fx.rel, usage.EdgeDayKey("box1", date), usage.EdgeDay{V: 1, Box: "box1", Date: date,
			Hours: map[string]map[string]usage.EdgeRow{"09": {"a.example.com": {Account: sqid, App: "a", BytesOut: 1e9}}}})
		putStoreJSON(t, fx.rel, usage.StorageDayKey(date), usage.StorageDay{V: 1, Date: date,
			Apps: map[string]usage.AppStorage{sqid + "/a": {BucketBytes: 4e9}}})
	}
	if damage != nil {
		damage(usage.StorageDayKey(usage.DayOf(from.AddDate(0, 0, 9))))
	}
	view, err := fx.srv.LoadEconomics(context.Background(), "last")
	if err != nil {
		t.Fatal(err)
	}
	if view.CoveredDays != view.PeriodDays {
		t.Fatalf("covered %d of %d days; the edge days cover them all", view.CoveredDays, view.PeriodDays)
	}
	costs := completeCosts(overviewNow.Add(-time.Hour))
	last := *view
	last.GeneratedAt = costs.At
	costs.Econ = &last
	fx.srv.billingSync.mu.Lock()
	fx.srv.billingSync.costs = costs
	fx.srv.billingSync.mu.Unlock()
	return view
}

// TestUnreadStorageDayRefusesMargins: one storage day of the month that
// cannot be read, or does not parse, is one read failure even though edge
// usage covers the day, so no margin of that month shows: the dashboard
// and Accounts give the reason, and Accounts' margin sort falls back. A day
// with no storage object is not a failure, as before.
func TestUnreadStorageDayRefusesMargins(t *testing.T) {
	for _, tc := range []struct {
		name     string
		damage   func(t *testing.T, fx *consoleFixture) func(key string)
		failures int
	}{
		{"whole", func(*testing.T, *consoleFixture) func(string) { return nil }, 0},
		{"missing", func(t *testing.T, fx *consoleFixture) func(string) {
			return func(key string) {
				if err := fx.rel.Delete(context.Background(), key); err != nil {
					t.Fatal(err)
				}
			}
		}, 0},
		{"unreadable", func(t *testing.T, fx *consoleFixture) func(string) {
			return func(key string) { fx.srv.cfg.Releases = failDayStore{Store: fx.srv.cfg.Releases, key: key} }
		}, 1},
		{"malformed", func(t *testing.T, fx *consoleFixture) func(string) {
			return func(key string) { putAlertBody(t, fx.rel, key, []byte("{not json")) }
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, first, _ := acctMarginWorld(t, overviewNow.Add(-time.Hour))
			view := storageMonthCosts(t, fx, first.Sqid, tc.damage(t, fx))
			if view.ReadFailures != tc.failures {
				t.Errorf("ReadFailures = %d, want %d", view.ReadFailures, tc.failures)
			}
			c := signInOperator(t, fx)
			refused := tc.failures > 0
			for _, path := range []string{"/fleet", "/fleet/accounts"} {
				if got := strings.Contains(acctGet(t, fx, c, path), billCopyWhyEconomics); got != refused {
					t.Errorf("%s gives the economics reason = %v, want %v", path, got, refused)
				}
			}
			if _, margins := dashMargins(t, acctGet(t, fx, c, "/fleet")); (len(margins) == 0) != refused {
				t.Errorf("/fleet margins = %q, refused %v", margins, refused)
			}
			body := acctGet(t, fx, c, "/fleet/accounts?sort=margin")
			if got := strings.Contains(body, fmt.Sprintf(billCopySortFallback, billCopyWhyEconomics)); got != refused {
				t.Errorf("the margin sort says it fell back = %v, want %v", got, refused)
			}
		})
	}
}
