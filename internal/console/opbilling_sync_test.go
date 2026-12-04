package console

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/release"
)

// readCountStore counts every bucket read the console makes through it. It
// wraps the fixture's store and passes on only the optional listings that
// store has (ListMod, ListSizes); everything else falls back to Get and
// List, which it counts.
type readCountStore struct {
	release.Store
	reads atomic.Int64
	// failing, when set, fails every Get and ListDirs: a bucket outage.
	failing atomic.Bool
}

var errReadCountOutage = errors.New("test: bucket outage")

func (c *readCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.reads.Add(1)
	if c.failing.Load() {
		return nil, "", errReadCountOutage
	}
	return c.Store.Get(ctx, key)
}

func (c *readCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.reads.Add(1)
	return c.Store.List(ctx, prefix)
}

func (c *readCountStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	c.reads.Add(1)
	if c.failing.Load() {
		return nil, errReadCountOutage
	}
	return c.Store.ListDirs(ctx, prefix)
}

func (c *readCountStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	c.reads.Add(1)
	return c.Store.(interface {
		ListMod(context.Context, string) ([]release.KeyMod, error)
	}).ListMod(ctx, prefix)
}

func (c *readCountStore) ListSizes(ctx context.Context, prefix string) ([]release.KeySize, error) {
	c.reads.Add(1)
	return c.Store.(interface {
		ListSizes(context.Context, string) ([]release.KeySize, error)
	}).ListSizes(ctx, prefix)
}

// billingSyncFixture is overviewFixture's console on a store that counts
// the console's bucket reads, with October's bill on file as CARLOS-only.
func billingSyncFixture(t *testing.T) (*consoleFixture, *readCountStore) {
	t.Helper()
	var counter *readCountStore
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WrapReleases: func(st release.Store) release.Store {
		counter = &readCountStore{Store: st}
		return counter
	}})
	enableBilling(t, fx.srv)
	fx.srv.opNow = func() time.Time { return overviewNow }
	fx.srv.cfg.CostScope = CostScope{AccountCarlosOnly: true}
	putStoreJSON(t, fx.rel, economics.BillKey("2026-10"), economics.Bill{Schema: 1, Month: "2026-10", TotalUSD: 112,
		Services: map[string]float64{"AmazonEC2": 112}, Source: economics.SourceCostExplorer, Basis: economics.BasisAccount})
	return fx, counter
}

// waitBillingSync waits for the sync in flight to end.
func waitBillingSync(t *testing.T, srv *Server) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for srv.billingSync.now().Running {
		if time.Now().After(deadline) {
			t.Fatal("billing sync still running after 30 s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// TestBillingPagesReadNoBucket pins the speed property: a Billing page view
// reads nothing from the bucket, before the first sync and after it, and a
// GET never starts a sync. The costs come from what the sync stored.
func TestBillingPagesReadNoBucket(t *testing.T) {
	fx, counter := billingSyncFixture(t)
	c := signInOperator(t, fx)
	pages := []string{"/fleet/billing", opBillingAccountsPath, opBillingPaymentsPath}

	view := func(when string) {
		for _, p := range pages {
			before := counter.reads.Load()
			status, _, body := get(t, c, fx.ts.URL+p)
			if status != http.StatusOK {
				t.Fatalf("%s %s = %d", when, p, status)
			}
			if n := counter.reads.Load() - before; n != 0 {
				t.Errorf("%s: GET %s read the bucket %d times, want 0", when, p, n)
			}
			if !strings.Contains(body, "data-billing-sync") {
				t.Errorf("%s: GET %s has no sync line", when, p)
			}
		}
	}

	view("before a sync")
	if n := fx.srv.billingSync.now(); n.Running || !n.Finished.IsZero() {
		t.Fatalf("a GET started a sync: %+v", n)
	}
	in, err := fx.srv.opBillingInputs(context.Background(), overviewNow)
	if err != nil {
		t.Fatal(err)
	}
	if in.Gate.PlatformOK["2026-10"] || in.Platform["2026-10"].Hint != billCopyWhyNotSynced || in.Gate.EconomicsComplete {
		t.Errorf("before a sync: platform %+v, economics complete %v; want refused, not synced", in.Platform["2026-10"], in.Gate.EconomicsComplete)
	}

	if !fx.srv.startBillingSync(billingSyncFresh) {
		t.Fatal("no sync started")
	}
	waitBillingSync(t, fx.srv)
	if counter.reads.Load() == 0 {
		t.Fatal("the sync read nothing: the costs did not come from the bucket")
	}
	in, err = fx.srv.opBillingInputs(context.Background(), overviewNow)
	if err != nil {
		t.Fatal(err)
	}
	if pc := in.Platform["2026-10"]; !in.Gate.PlatformOK["2026-10"] || pc.USD != 11200 {
		t.Errorf("after a sync: October platform cost %+v, want the bill's $112 shown", pc)
	}
	view("after a sync")
}

// TestBillingSyncDebouncedAndSingleFlight: a page's sync does not start
// again within billingSyncFresh (no bucket read), Sync now waits
// billingSyncManualGap, a start while one runs joins it, and the hourly
// round with fresh, complete cost inputs reads no bucket for them.
func TestBillingSyncDebouncedAndSingleFlight(t *testing.T) {
	fx, counter := billingSyncFixture(t)
	fx.srv.startBillingSync(billingSyncFresh)
	waitBillingSync(t, fx.srv)

	before := counter.reads.Load()
	if fx.srv.startBillingSync(billingSyncFresh) {
		t.Error("a page's sync started again within billingSyncFresh")
	}
	if fx.srv.startBillingSync(billingSyncManualGap) {
		t.Error("Sync now started again within billingSyncManualGap")
	}
	if n := counter.reads.Load() - before; n != 0 {
		t.Errorf("debounced starts read the bucket %d times", n)
	}

	// A start while one runs joins it: nothing new begins.
	st := &fx.srv.billingSync
	st.mu.Lock()
	done := st.begin(3)
	st.mu.Unlock()
	if !fx.srv.startBillingSync(0) {
		t.Error("a start while a sync runs did not join it")
	}
	if n := st.now(); n.Total != 3 {
		t.Errorf("the start replaced the sync in flight: %+v", n)
	}
	// The hourly round waits for it.
	hourly := make(chan struct{})
	go func() { fx.srv.billingSyncHourly(context.Background(), time.Now()); close(hourly) }()
	select {
	case <-hourly:
		t.Fatal("the hourly round ran while a sync was in flight")
	case <-time.After(50 * time.Millisecond):
	}
	st.end(time.Now())
	<-done
	<-hourly

	// Fresh, complete cost inputs: the hourly round leaves them alone.
	now := time.Now()
	st.mu.Lock()
	st.costs = &billingCosts{At: now,
		Econ:     &EconomicsView{Period: "last", GeneratedAt: now, CoveredDays: 31, PeriodDays: 31},
		Platform: map[string]platformUSD{now.UTC().Format("2006-01"): {Basis: costBasisMissing}}}
	st.mu.Unlock()
	before = counter.reads.Load()
	fx.srv.billingSyncHourly(context.Background(), now)
	if n := counter.reads.Load() - before; n != 0 {
		t.Errorf("the hourly round re-read complete, fresh cost inputs: %d bucket reads", n)
	}
	// A day later it reads them again.
	if !billingCostsDue(st.storedCosts(), now.Add(billingCostsMaxAge), billingCostsMaxAge) {
		t.Error("cost inputs a day old are not due")
	}
	if !billingCostsDue(st.storedCosts(), now.AddDate(0, 1, 0), billingCostsMaxAge) {
		t.Error("cost inputs of another month are not due")
	}
}

// TestBillingSyncDoors: both doors answer the missing-route 404 to anyone
// but an operator and to a wrong method; the start needs the CSRF token;
// the status is JSON, no-store, with no figure; the page's script start
// answers with the status and Sync now goes back to its page.
func TestBillingSyncDoors(t *testing.T) {
	fx, _ := billingSyncFixture(t)
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if status, _, _ := get(t, anon, fx.ts.URL+"/fleet/billing/sync/status"); status != http.StatusNotFound {
		t.Errorf("anonymous status = %d, want 404", status)
	}
	if status, _, _ := postForm(t, anon, fx.ts.URL+"/fleet/billing/sync", url.Values{}); status != http.StatusNotFound {
		t.Errorf("anonymous start = %d, want 404", status)
	}
	c := signInOperator(t, fx)
	if status, _, _ := get(t, c, fx.ts.URL+"/fleet/billing/sync"); status != http.StatusNotFound {
		t.Errorf("GET of the start = %d, want 404", status)
	}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/billing/sync", url.Values{"auto": {"1"}}); status != http.StatusForbidden {
		t.Errorf("start without CSRF = %d, want 403", status)
	}
	if n := fx.srv.billingSync.now(); n.Running || !n.Finished.IsZero() {
		t.Fatalf("a refused start started a sync: %+v", n)
	}

	_, _, page := get(t, c, fx.ts.URL+"/fleet/billing/payments")
	m := csrfField.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no CSRF field on the page")
	}
	if !strings.Contains(page, "data-gen=\"0\" data-auto") || !strings.Contains(page, html.EscapeString(billCopyNotSynced)) {
		t.Error("an unsynced page does not ask its script to start a sync")
	}
	status, _, body := postForm(t, c, fx.ts.URL+"/fleet/billing/sync", url.Values{"csrf": {m[1]}, "auto": {"1"}})
	var got struct {
		Syncing bool   `json:"syncing"`
		Label   string `json:"label"`
		Done    int    `json:"done"`
		Total   int    `json:"total"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || !strings.HasPrefix(got.Label, billCopySyncing) && got.Syncing {
		t.Errorf("script start = %d %q", status, body)
	}
	waitBillingSync(t, fx.srv)

	res, err := c.Get(fx.ts.URL + "/fleet/billing/sync/status")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Errorf("status = %d, %v", res.StatusCode, res.Header)
	}
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil || len(keys) != 5 || keys["syncing"] != false {
		t.Errorf("status body = %s", raw)
	}

	// Sync now goes back to its page; the page says when it synced.
	fx.srv.billingSync.mu.Lock()
	fx.srv.billingSync.finished = time.Now().Add(-2 * billingSyncManualGap)
	fx.srv.billingSync.mu.Unlock()
	status, loc, _ := postForm(t, c, fx.ts.URL+"/fleet/billing/sync", url.Values{"csrf": {m[1]}, "back": {opBillingPaymentsPath}})
	if status != http.StatusSeeOther || loc != opBillingPaymentsPath {
		t.Errorf("Sync now = %d to %q", status, loc)
	}
	waitBillingSync(t, fx.srv)
	_, _, page = get(t, c, fx.ts.URL+"/fleet/billing")
	if !strings.Contains(page, "Synced 0m ago") || regexp.MustCompile(`data-gen="\d+" data-auto`).MatchString(page) {
		t.Error("a fresh sync is not shown as fresh")
	}
}

// completeCosts is cost inputs gathered at at whose Economics view the gate
// accepts for last month.
func completeCosts(at time.Time) *billingCosts {
	return &billingCosts{At: at,
		Econ:     &EconomicsView{Period: "last", GeneratedAt: at, CoveredDays: 31, PeriodDays: 31},
		Platform: map[string]platformUSD{at.UTC().Format("2006-01"): {Basis: costBasisMissing}}}
}

// TestBillingSyncFailedRefreshRefuses (Astra R1 P1): after a complete
// view, a refresh whose Economics read fails stores the failure, and the
// gate refuses last month's costs; no older view stands in for it.
func TestBillingSyncFailedRefreshRefuses(t *testing.T) {
	fx, counter := billingSyncFixture(t)
	now := overviewNow // mid-month: an hour earlier is the same month
	fx.srv.billingSync.mu.Lock()
	fx.srv.billingSync.costs = completeCosts(now.Add(-time.Hour))
	fx.srv.billingSync.mu.Unlock()
	if c := fx.srv.billingSync.storedCosts(); !econComplete(c.Econ, c.EconErr, lastCompleteMonth(now)) {
		t.Fatal("the seeded view is not complete")
	}
	counter.failing.Store(true)
	fx.srv.gatherBillingCosts(context.Background(), now)
	c := fx.srv.billingSync.storedCosts()
	if c.EconErr == nil || econComplete(c.Econ, c.EconErr, lastCompleteMonth(now)) {
		t.Errorf("after a failed refresh: econ %+v, err %v; want the failure stored and refused", c.Econ, c.EconErr)
	}
}

// TestBillingCostsDueRetry (Astra R1 P3): the hourly round retries cost
// inputs the gate refuses only every billingCostsRetry, not every hour; a
// page's sync retries them once they are older than billingSyncFresh.
func TestBillingCostsDueRetry(t *testing.T) {
	now := overviewNow // mid-month: five hours earlier is the same month
	incomplete := completeCosts(now)
	incomplete.Econ.CoveredDays = 30
	for _, tc := range []struct {
		name   string
		age    time.Duration
		maxAge time.Duration
		want   bool
	}{
		{"hourly, an hour old", time.Hour, billingCostsMaxAge, false},
		{"hourly, five hours old", 5 * time.Hour, billingCostsMaxAge, false},
		{"hourly, six hours old", billingCostsRetry, billingCostsMaxAge, true},
		{"page, five minutes old", 5 * time.Minute, billingSyncFresh, false},
		{"page, ten minutes old", billingSyncFresh, billingSyncFresh, true},
	} {
		c := *incomplete
		c.At = now.Add(-tc.age)
		if got := billingCostsDue(&c, now, tc.maxAge); got != tc.want {
			t.Errorf("%s: due = %v, want %v", tc.name, got, tc.want)
		}
	}
	if c := completeCosts(now.Add(-5 * time.Hour)); billingCostsDue(c, now, billingCostsMaxAge) {
		t.Error("complete inputs five hours old are due on the hourly round")
	}
}

// TestBillingCostsMonthBoundary pins what happens when the month turns
// (main went red at 2026-12-01 00:18 UTC when the tests above used the
// wall clock): inputs gathered the evening before, complete then, are due
// at once, and their Economics view no longer stands behind last month,
// because last month is now the month the view was built in.
func TestBillingCostsMonthBoundary(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 18, 0, 0, time.UTC)
	for _, age := range []time.Duration{time.Hour, 5 * time.Hour} {
		c := completeCosts(now.Add(-age))
		if econComplete(c.Econ, c.EconErr, lastCompleteMonth(now)) {
			t.Errorf("%v old: a view built in November stands behind November", age)
		}
		if !billingCostsDue(c, now, billingCostsMaxAge) {
			t.Errorf("%v old: November's inputs are not due on 1 December's hourly round", age)
		}
		if !billingCostsDue(c, now, billingSyncFresh) {
			t.Errorf("%v old: November's inputs are not due on 1 December's page sync", age)
		}
	}
	// Gathered after midnight, the same inputs are complete and not due.
	if c := completeCosts(now.Add(-time.Minute)); !econComplete(c.Econ, c.EconErr, lastCompleteMonth(now)) ||
		billingCostsDue(c, now, billingCostsMaxAge) {
		t.Error("inputs gathered just after the month turned are refused or due")
	}
}

// TestBillingSyncDeadlineSkipsCosts (Astra R1 P4): a sync whose deadline
// has passed, or leaves less than the Economics sweep's own timeout, does
// not start the cost inputs.
func TestBillingSyncDeadlineSkipsCosts(t *testing.T) {
	fx, counter := billingSyncFixture(t)
	for _, left := range []time.Duration{-time.Second, economicsSweepTimeout / 2} {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(left))
		before := counter.reads.Load()
		fx.srv.billingSyncBody(ctx, time.Now(), false)
		cancel()
		if n := counter.reads.Load() - before; n != 0 || fx.srv.billingSync.storedCosts() != nil {
			t.Errorf("%v left: %d bucket reads, costs %+v; want none", left, n, fx.srv.billingSync.storedCosts())
		}
	}
}

// TestBillingSyncGenReloads (Astra R1 P2): the page renders how many syncs
// had ended, and the status reports more once one ends, so the script
// reloads even when it never saw the sync run.
func TestBillingSyncGenReloads(t *testing.T) {
	fx, _ := billingSyncFixture(t)
	c := signInOperator(t, fx)
	_, _, page := get(t, c, fx.ts.URL+"/fleet/billing")
	if !strings.Contains(page, `data-billing-sync data-gen="0"`) {
		t.Fatal("the page does not render the sync generation")
	}
	fx.srv.startBillingSync(billingSyncFresh)
	waitBillingSync(t, fx.srv)
	_, _, body := get(t, c, fx.ts.URL+"/fleet/billing/sync/status")
	var st struct {
		Syncing bool `json:"syncing"`
		Gen     int  `json:"gen"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Syncing || st.Gen != 1 {
		t.Errorf("status after one sync = %s", body)
	}
}

// TestBillingSyncDeadlineWhileWaitingForASweep (Astra R2 P2): a sync whose
// Economics read waits on another caller's sweep gives up at its own
// deadline and stores nothing.
func TestBillingSyncDeadlineWhileWaitingForASweep(t *testing.T) {
	fx, _ := billingSyncFixture(t)
	c := fx.srv.economicsCacheEntry("last")
	c.mu.Lock()
	c.sweeping, c.done = true, make(chan struct{}) // a sweep that never ends
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	fx.srv.gatherBillingCosts(ctx, time.Now())
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("gatherBillingCosts outlived its deadline by %v", took)
	}
	if got := fx.srv.billingSync.storedCosts(); got != nil {
		t.Errorf("abandoned cost inputs were stored: %+v", got)
	}
}

// TestBillingPageSyncIsTheHandlersSnapshot (Astra R2 P2): the sync line
// is the state the handler captured before its inputs, not a later one, so
// its generation never acknowledges a sync the page's figures missed.
func TestBillingPageSyncIsTheHandlersSnapshot(t *testing.T) {
	fx, _ := billingSyncFixture(t)
	fx.srv.startBillingSync(billingSyncFresh)
	waitBillingSync(t, fx.srv)
	if fx.srv.billingSync.now().Gen != 1 {
		t.Fatal("no sync ended")
	}
	p := fx.srv.billingPage("paul@keymail.dev", "", billCopyRail, billingSyncNow{})
	if p.BillingSync.Gen != 0 || !p.BillingSync.Auto {
		t.Errorf("sync line = %+v; want the captured state (generation 0, never synced)", p.BillingSync)
	}
}
