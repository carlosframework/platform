package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// The billing sync. The Billing pages used to gather their slow inputs on
// every view: last month's Economics view (a cold one reads every usage day
// object of the month, about 1,300 bucket reads on the flagship in November
// 2026, some 4 s) and six months of bills, one bucket read each. Now a sync
// gathers them in the background and keeps them here, and a page view only
// reads what the last sync kept, with SQLite for the rest.
//
// A sync is the billing worker's money pass (the payment reconcile, the
// euro rates, today's snapshot) and then the cost inputs. The hourly round
// runs one after the subscription sync, as before. A Billing page whose
// figures are older than billingSyncFresh starts one from its script
// (POST /fleet/billing/sync, so the GET stays free of side effects), and so
// does the Sync now button. One runs at a time: a page's start while one
// runs joins it, and the hourly round waits for it and then runs its own.
//
// Request budget. A sync reads no more of the bucket than a page view did
// before: the cost inputs are one LoadEconomics("last") (through its own
// cache and the settled-day cache) and the six bills. The hourly round
// gathers the cost inputs only when they are missing, incomplete, of
// another month or older than billingCostsMaxAge, so a console nobody
// visits re-reads last month's usage once a day; a visit's sync gathers
// them when they are older than billingSyncFresh. Visits start at most one
// sync per billingSyncFresh (the Sync now button, per billingSyncManualGap).

const (
	// billingSyncFresh is how old a sync may be before a Billing page
	// view starts another.
	billingSyncFresh = 10 * time.Minute
	// billingSyncManualGap is the least time from the end of one sync to
	// a Sync now press starting another.
	billingSyncManualGap = time.Minute
	// billingCostsMaxAge is how old the cost inputs may be before the
	// hourly round gathers them again when nothing else asks it to.
	billingCostsMaxAge = 24 * time.Hour
	// billingCostsRetry is how old cost inputs the gate refuses (a failed
	// or incomplete Economics view) may be before the hourly round tries
	// again: a month whose coverage never completes is re-read four times a
	// day, not every hour.
	billingCostsRetry = 6 * time.Hour
	// billingCostMonths is how many months of platform cost a sync reads:
	// the overview's money table's months.
	billingCostMonths = 6
)

// billingSyncTimeout bounds a sync a page started. The hourly round runs
// under the worker's own context, as it always has. A variable so a test
// can shorten it.
var billingSyncTimeout = 2 * time.Minute

// The steps of a sync, in order. The display names are billingSyncSteps.
const (
	billingStepSubscriptions = "subscriptions"
	billingStepPayments      = "payments"
	billingStepRates         = "rates"
	billingStepSnapshot      = "snapshot"
	billingStepCosts         = "costs"
)

// billingSyncSteps names each step for the syncing line.
var billingSyncSteps = map[string]string{
	billingStepSubscriptions: billCopySyncStepSubscriptions,
	billingStepPayments:      billCopySyncStepPayments,
	billingStepRates:         billCopySyncStepRates,
	billingStepSnapshot:      billCopySyncStepSnapshot,
	billingStepCosts:         billCopySyncStepCosts,
}

// errBillingNotSynced is the Economics error of a console with no cost
// inputs yet: econComplete refuses it, as it refuses any error.
var errBillingNotSynced = errors.New("billing: no sync has gathered the cost inputs yet")

// costBasisPending is the basis of a month the last sync did not read (or
// no sync yet). Like costBasisMissing, it is never stored on a bill.
const costBasisPending = "pending"

// platformUSD is one month's carlosPlatformCostUSD as a sync read it.
type platformUSD struct {
	USD   float64
	Basis string
	OK    bool
}

// billingCosts is the cost inputs one sync gathered at At: last month's
// Economics view (Econ and EconErr as LoadEconomics returned them) and each
// of the six months' platform cost. Read-only once stored.
type billingCosts struct {
	At       time.Time
	Econ     *EconomicsView
	EconErr  error
	Platform map[string]platformUSD
}

// billingSyncState is the sync in flight (Running, its Step of Total, done
// closed when it ends) and what the syncs left: when the last one ended
// and the last cost inputs gathered. The zero value is a console that has
// not synced since it started.
type billingSyncState struct {
	mu       sync.Mutex
	running  bool
	done     chan struct{}
	step     string
	stepN    int
	total    int
	finished time.Time
	gen      int // syncs ended since the console started
	costs    *billingCosts
}

// billingSyncNow is one look at the sync: whether one runs, its step, and
// when the last one ended (zero: none since the console started) and how
// many have ended (Gen).
type billingSyncNow struct {
	Running     bool
	Step        string
	Done, Total int
	Finished    time.Time
	Gen         int
}

func (st *billingSyncState) now() billingSyncNow {
	st.mu.Lock()
	defer st.mu.Unlock()
	return billingSyncNow{Running: st.running, Step: st.step, Done: st.stepN, Total: st.total, Finished: st.finished, Gen: st.gen}
}

// storedCosts is the last cost inputs gathered, nil before the first.
func (st *billingSyncState) storedCosts() *billingCosts {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.costs
}

// begin marks a sync of total steps running and returns its done channel.
// Must be called with st.mu held and no sync running.
func (st *billingSyncState) begin(total int) chan struct{} {
	st.running, st.step, st.stepN, st.total = true, "", 0, total
	st.done = make(chan struct{})
	return st.done
}

// end marks the sync over at now and wakes everyone waiting on it.
func (st *billingSyncState) end(now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.running, st.step = false, ""
	st.finished = now
	st.gen++
	close(st.done)
}

// enter records that the sync in flight started step.
func (st *billingSyncState) enter(step string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.running {
		return
	}
	st.step = step
	st.stepN = min(st.stepN+1, st.total)
}

// startBillingSync starts a sync on its own goroutine, bounded by
// billingSyncTimeout, unless one is running (true: the caller joins it) or
// one ended less than gap ago (false: nothing starts). It reports whether a
// sync is running when it returns.
func (s *Server) startBillingSync(gap time.Duration) bool {
	st := &s.billingSync
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.running {
		return true
	}
	if !st.finished.IsZero() && time.Since(st.finished) < gap {
		return false
	}
	st.begin(s.billingSyncTotal(false))
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("console: billing sync panic: %v", rec)
			}
			st.end(time.Now())
		}()
		ctx, cancel := context.WithTimeout(context.Background(), billingSyncTimeout)
		defer cancel()
		s.billingSyncBody(ctx, time.Now(), false)
	}()
	return true
}

// billingSyncHourly is the billing worker's round as one sync: it waits for
// a sync in flight to end, then runs the subscription sync, the money pass
// and, when they need it, the cost inputs, under ctx.
func (s *Server) billingSyncHourly(ctx context.Context, now time.Time) {
	st := &s.billingSync
	for {
		st.mu.Lock()
		if !st.running {
			st.begin(s.billingSyncTotal(true))
			st.mu.Unlock()
			break
		}
		wait := st.done
		st.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return
		}
	}
	defer func() { st.end(time.Now()) }()
	s.billingSyncBody(ctx, now, true)
}

// billingSyncTotal is how many steps a sync runs: the money pass's three
// only when billing is ready (billingMoneyPass does nothing otherwise),
// the subscription sync's on the hourly round, and the cost inputs.
func (s *Server) billingSyncTotal(hourly bool) int {
	n := 1
	if s.billing != nil && s.billing.ready.Load() {
		n += 3
		if hourly {
			n++
		}
	}
	return n
}

// billingSyncBody is one sync's work. The hourly round also re-reads the
// subscriptions first, and gathers the cost inputs only when they need it
// (billingCostsDue); a page's sync gathers them when older than
// billingSyncFresh.
func (s *Server) billingSyncBody(ctx context.Context, now time.Time, hourly bool) {
	st := &s.billingSync
	ready := s.billing != nil && s.billing.ready.Load()
	if hourly && ready {
		st.enter(billingStepSubscriptions)
		s.billingSyncPass(ctx, now)
	}
	s.billingMoneyPass(ctx, now)
	st.enter(billingStepCosts)
	maxAge := billingSyncFresh
	if hourly {
		maxAge = billingCostsMaxAge
	}
	if !billingCostsDue(st.storedCosts(), now, maxAge) {
		return
	}
	// The Economics sweep runs detached under its own economicsSweepTimeout
	// (buildEconomicsView), so it starts only when the sync's deadline
	// leaves room for all of it.
	if d, ok := ctx.Deadline(); ctx.Err() != nil || ok && time.Until(d) < economicsSweepTimeout {
		log.Printf("console: billing sync: no time left for the cost inputs; the next sync gathers them")
		return
	}
	s.gatherBillingCosts(ctx, now)
}

// billingCostsDue is whether cost inputs c, at now, should be gathered
// again: none yet, of a month that is no longer this one, older than
// maxAge, or with an Economics view the gate refuses and older than
// billingCostsRetry (a page's sync, maxAge billingSyncFresh, retries
// sooner).
func billingCostsDue(c *billingCosts, now time.Time, maxAge time.Duration) bool {
	if c == nil {
		return true
	}
	if _, ok := c.Platform[now.UTC().Format("2006-01")]; !ok {
		return true
	}
	age := now.Sub(c.At)
	if age >= maxAge {
		return true
	}
	return age >= billingCostsRetry && !econComplete(c.Econ, c.EconErr, lastCompleteMonth(now))
}

// gatherBillingCosts reads last month's Economics view and the six months'
// bills, and stores them as read, replacing the last: a failed Economics
// read is stored with its error (econComplete refuses it, as a page view's
// own failed read was refused), never covered by an older view; a failed
// bill read is costBasisMissing, as carlosPlatformCostUSD says.
//
// The sync's deadline is enforced here, in one place: LoadEconomics may
// wait for another caller's sweep and then start its own, detached under
// economicsSweepTimeout, so the sync waits for it only until ctx is done.
// Then it gives up and stores nothing (the previous inputs stand, and the
// gate judges them as before); the abandoned sweep ends within its own
// timeout and still fills the Economics cache.
func (s *Server) gatherBillingCosts(ctx context.Context, now time.Time) {
	type econRead struct {
		v   *EconomicsView
		err error
	}
	read := make(chan econRead, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				read <- econRead{err: fmt.Errorf("economics sweep panic: %v", rec)}
			}
		}()
		v, err := s.LoadEconomics(ctx, "last")
		read <- econRead{v, err}
	}()
	var econ *EconomicsView
	var econErr error
	select {
	case r := <-read:
		econ, econErr = r.v, r.err
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		log.Printf("console: billing sync: cost inputs abandoned at the sync's deadline: %v", ctx.Err())
		return
	}
	if econErr != nil {
		log.Printf("console: billing sync: economics: %v", econErr)
	}
	plat := make(map[string]platformUSD, billingCostMonths)
	for _, m := range billingCostMonthsAt(now) {
		usd, basis, ok := s.carlosPlatformCostUSD(ctx, m)
		plat[m] = platformUSD{USD: usd, Basis: basis, OK: ok}
	}
	if ctx.Err() != nil { // a bill read cut off is no "missing" bill
		log.Printf("console: billing sync: cost inputs abandoned at the sync's deadline: %v", ctx.Err())
		return
	}
	c := &billingCosts{At: now, Econ: econ, EconErr: econErr, Platform: plat}
	st := &s.billingSync
	st.mu.Lock()
	defer st.mu.Unlock()
	st.costs = c
}

// billingCostMonthsAt is the six months ("2006-01") whose platform cost
// the overview shows at now, this month first.
func billingCostMonthsAt(now time.Time) []string {
	today := opMidnight(now)
	monthStart := today.AddDate(0, 0, 1-today.Day())
	months := make([]string, billingCostMonths)
	for i := range months {
		months[i] = monthStart.AddDate(0, -i, 0).Format("2006-01")
	}
	return months
}

// billingSyncView is what a Billing page says about the sync: the syncing
// line (Label, with Done of Total for the bar) while one runs, otherwise
// when the last one ended (Synced) and the Sync now button. Auto tells the
// page's script to start one: the figures are older than billingSyncFresh.
// Every word is chosen here; the page's script only sets textContent.
type billingSyncView struct {
	Syncing     bool
	Label       string
	Done, Total int
	Synced      string
	Auto        bool
	BarLabel    string
	Button      string
	Back        string // the page Sync now returns to; "" is the overview
	// Gen is how many syncs had ended when the page rendered: the script
	// reloads once the status reports more, whether or not it saw one run.
	Gen int
}

// billingSyncViewOf is the view of n at now.
func billingSyncViewOf(n billingSyncNow, now time.Time) billingSyncView {
	v := billingSyncView{BarLabel: billCopySyncBar, Button: billCopySyncNow, Gen: n.Gen}
	if n.Running {
		v.Syncing, v.Label, v.Done, v.Total = true, billCopySyncing, n.Done, n.Total
		if name, ok := billingSyncSteps[n.Step]; ok && n.Total > 0 {
			v.Label = fmt.Sprintf(billCopySyncingStep, name, opNumber(n.Done), opNumber(n.Total))
		}
		return v
	}
	if n.Finished.IsZero() {
		v.Synced, v.Auto = billCopyNotSynced, true
		return v
	}
	v.Synced = fmt.Sprintf(billCopySynced, humanAge(now.Sub(n.Finished))+" ago")
	v.Auto = now.Sub(n.Finished) >= billingSyncFresh
	return v
}

// billingSyncGate admits an operator on a console with billing on, for
// method, like billingPageGate: everyone else gets the missing-route 404.
func (s *Server) billingSyncGate(w http.ResponseWriter, r *http.Request, method string) (raw string, ok bool) {
	_, raw, ok = s.operatorOnly(w, r)
	if !ok {
		return "", false
	}
	if r.Method != method || s.billing == nil {
		http.NotFound(w, r)
		return "", false
	}
	return raw, true
}

// handleOpBillingSync is POST /fleet/billing/sync: start a sync. The page's
// script sends auto=1 when its figures are stale (a sync starts only if
// none ended within billingSyncFresh) and answers with the status; the Sync
// now button sends nothing (billingSyncManualGap) and is sent back to the
// page it was pressed on.
func (s *Server) handleOpBillingSync(w http.ResponseWriter, r *http.Request) {
	raw, ok := s.billingSyncGate(w, r, http.MethodPost)
	if !ok {
		return
	}
	if !s.storeFormCSRF(w, r, raw) {
		return
	}
	gap := billingSyncManualGap
	if r.FormValue("auto") == "1" {
		gap = billingSyncFresh
	}
	s.startBillingSync(gap)
	if r.FormValue("auto") == "1" {
		s.writeBillingSyncStatus(w)
		return
	}
	back := "/fleet/billing"
	switch r.FormValue("back") {
	case opBillingAccountsPath, opBillingPaymentsPath:
		back = r.FormValue("back")
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// handleOpBillingSyncStatus is GET /fleet/billing/sync/status: the syncing
// line for the page's script to poll. It has no side effect and carries no
// figure: a label, a step count, a boolean and how many syncs have ended.
func (s *Server) handleOpBillingSyncStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.billingSyncGate(w, r, http.MethodGet); !ok {
		return
	}
	s.writeBillingSyncStatus(w)
}

// writeBillingSyncStatus writes the sync's status as JSON, never cached.
func (s *Server) writeBillingSyncStatus(w http.ResponseWriter) {
	v := billingSyncViewOf(s.billingSync.now(), time.Now())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(struct {
		Syncing bool   `json:"syncing"`
		Label   string `json:"label"`
		Done    int    `json:"done"`
		Total   int    `json:"total"`
		Gen     int    `json:"gen"`
	}{v.Syncing, v.Label, v.Done, v.Total, v.Gen})
}
