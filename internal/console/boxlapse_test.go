package console

import (
	"context"
	"errors"
	"maps"
	"math"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/usage"
)

// lapseBoxes is an account with a paid plan, two small boxes in "one" and a
// mailbox, its box subscription in status.
type lapseBoxes struct {
	*boxFixture
	mail *fakeConsoleMail
}

func newLapseBoxes(t *testing.T) *lapseBoxes {
	t.Helper()
	o := newPlaceFixture(t)
	mail := &fakeConsoleMail{ready: true}
	o.srv.consoleMail, o.srv.sendFederated = mail, nil
	l := &lapseBoxes{o, mail}
	l.status(t, "active", 2)
	if err := o.reserve("one", "one", "small", 2); err != nil {
		t.Fatal(err)
	}
	l.status(t, "active", 2) // creating them read it on the real clock
	return l
}

func (l *lapseBoxes) status(t *testing.T, status string, places int64) {
	t.Helper()
	l.put(l.boxSub("sub_box", status, map[string]int64{"small": places}))
	l.sync(t, "sub_box")
}

func (l *lapseBoxes) pass(t *testing.T, now time.Time) {
	t.Helper()
	if err := l.srv.planGraceAccount(context.Background(), l.acct, now); err != nil {
		t.Fatal(err)
	}
}

func (l *lapseBoxes) clock(t *testing.T) (capState, bool) {
	t.Helper()
	return capRow(t, l.consoleFixture, l.acct, capUnpaidBoxes)
}

// boxMail is the emails about boxes so far.
func (l *lapseBoxes) boxMail() []string {
	var out []string
	for _, m := range l.mail.sentCopy() {
		if strings.Contains(m, "no longer pays for its boxes") {
			out = append(out, m)
		}
	}
	return out
}

const boxWeek = 7 * 24 * time.Hour

func TestUnpaidBoxesStartTheClock(t *testing.T) {
	for _, c := range []struct {
		status string
		ends   bool
	}{{"active", false}, {"past_due", false}, {"unpaid", true}, {"canceled", true}, {"missing", true}} {
		t.Run(c.status, func(t *testing.T) {
			l := newLapseBoxes(t)
			if c.status == "missing" {
				if _, err := l.st.db.Exec(`UPDATE billing_boxes SET synced_at = synced_at - 1`); err != nil {
					t.Fatal(err)
				}
				if _, err := l.srv.endMissingBoxes(t.Context(), "sub_box", billingNow); err != nil {
					t.Fatal(err)
				}
			} else {
				l.status(t, c.status, 2)
			}
			l.pass(t, billingNow)
			st, on := l.clock(t)
			if on != c.ends {
				t.Fatalf("clock running = %v, want %v", on, c.ends)
			}
			if on && (st.Used != 2 || !st.Level.over() || !st.GraceEnds.Equal(billingNow.Add(boxWeek))) {
				t.Fatalf("clock = %+v", st)
			}
		})
	}
}

func TestPayingAgainStopsTheClock(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "canceled", 2)
	l.pass(t, billingNow)
	l.put(l.boxSub("sub_box2", "active", map[string]int64{"small": 2}))
	l.sync(t, "sub_box2")
	l.pass(t, billingNow.Add(24*time.Hour))
	if _, on := l.clock(t); on {
		t.Fatal("the clock runs for boxes that are paid for again")
	}
	l.put(l.boxSub("sub_box2", "canceled", map[string]int64{"small": 2}))
	l.sync(t, "sub_box2")
	later := billingNow.Add(20 * 24 * time.Hour)
	l.pass(t, later)
	if st, on := l.clock(t); !on || !st.FirstOver.Equal(later) || !st.GraceEnds.Equal(later.Add(boxWeek)) {
		t.Fatalf("a second lapse has no 7 days of its own: %+v %v", st, on)
	}
}

// Paying again and lapsing again between two passes is a new lapse, with
// its own 7 days and its own notice.
func TestASecondLapseBetweenPassesStartsAgain(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "canceled", 2)
	l.pass(t, billingNow)
	later := billingNow.Add(boxWeek + time.Hour)
	for _, status := range []string{"active", "canceled"} {
		l.put(l.boxSub("sub_box2", status, map[string]int64{"small": 2}))
		if err := l.srv.syncSubscription(t.Context(), "sub_box2", later); err != nil {
			t.Fatal(err)
		}
	}
	l.wantFiring(t, later)
	l.pass(t, later.Add(-time.Second)) // a pass that began just before the read
	st, _ := l.clock(t)
	if !st.FirstOver.Equal(later) || !st.GraceEnds.Equal(later.Add(boxWeek)) || st.NoticeAt.Before(later.Add(-time.Second)) {
		t.Fatalf("the second lapse inherited the first: %+v", st)
	}
	l.pass(t, later.Add(time.Hour))
	if got := len(l.boxMail()); got != 2 {
		t.Fatalf("%d emails, want one per lapse", got)
	}
}

// A replacement whose first payment hasn't gone through pays for nothing.
func TestAnUnfinishedPurchaseKeepsTheClock(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "canceled", 2)
	l.pass(t, billingNow)
	for _, status := range []string{"incomplete", "incomplete_expired"} {
		l.put(l.boxSub("sub_box2", status, map[string]int64{"small": 2}))
		if err := l.srv.syncSubscription(t.Context(), "sub_box2", billingNow.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		l.pass(t, billingNow.Add(2*time.Hour))
		if st, on := l.clock(t); !on || !st.FirstOver.Equal(billingNow) {
			t.Fatalf("%s: clock = %+v %v", status, st, on)
		}
		l.wantFiring(t, billingNow.Add(boxWeek), "managed_boxes_unpaid@acct: one/box-1 one/box-2")
		if status != "incomplete" {
			continue
		}
		// The provider refuses to change one, so stopping isn't offered.
		b, err := l.st.BillingAccount(l.acct.ID)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := l.srv.boxesViewFor(t.Context(), l.acct, billingPageInput{Billing: b, Owner: true, Ready: true}); err != nil || v.CanStop {
			t.Fatalf("offers to stop an unfinished purchase: %+v, %v", v, err)
		}
		if _, err := l.stop(t); !errors.Is(err, errBoxesOutstanding) || l.sub("sub_box2").CancelAtPeriodEnd {
			t.Fatalf("stopping an unfinished purchase: %v", err)
		}
	}
}

// A payment the provider gave up on is live and over at once. The page says
// only that.
func TestBoxesPageOfAnUnpaidSubscription(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "unpaid", 2)
	b, err := l.st.BillingAccount(l.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	b.State = billing.StateEnded
	v, err := l.srv.boxesViewFor(t.Context(), l.acct, billingPageInput{Billing: b, Owner: true, Ready: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.States, []string{billingCopy["boxes.state_lapsed"]}) || !v.CanStop || v.Stop != "" {
		t.Fatalf("states %q, can stop %v, hint %q", v.States, v.CanStop, v.Stop)
	}
	// Stopping it promises no 7 days: they run already.
	reply, err := l.stop(t)
	if err != nil || reply.Text != billingCopy["boxes.stopped_unpaid"] || !l.sub("sub_box").CancelAtPeriodEnd {
		t.Fatalf("stop = %+v, %v", reply, err)
	}
	if v, err = l.srv.boxesViewFor(t.Context(), l.acct, billingPageInput{Billing: b, Owner: true, Ready: true}); err != nil || v.CanStop {
		t.Fatalf("still offers to stop: %+v, %v", v, err)
	}
}

// Everything that speaks of unpaid boxes stops when someone pays again, not
// at the next grace pass.
func TestPayingAgainIsQuietAtOnce(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "canceled", 2)
	l.pass(t, billingNow)
	after := billingNow.Add(boxWeek)
	says := func() (out [4]bool) {
		t.Helper()
		lines, seen := l.srv.planBanner(t.Context(), l.acct, RoleOwner, after)
		out[0] = len(lines) > 0 || len(seen) > 0
		w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)
		r.Header.Set(planWarningsAccept, "1")
		l.srv.writePlanWarnings(w, r, Principal{}, l.acct)
		out[1] = w.Header().Get(planWarningHeader) != ""
		st, on := l.clock(t)
		if !on {
			t.Fatal("the row is gone before any pass")
		}
		before := len(l.boxMail())
		st.RemindedAt = time.Time{} // due
		if err := l.srv.notifyPlanOwners(t.Context(), l.acct, []capState{st}, after); err != nil {
			t.Fatal(err)
		}
		out[2] = len(l.boxMail()) > before
		out[3] = len(l.firing(t, after)) > 0
		return out
	}
	if got := says(); got != [4]bool{true, true, true, true} {
		t.Fatalf("unpaid: banner, terminal, email, alert = %v", got)
	}
	l.put(l.boxSub("sub_box2", "active", map[string]int64{"small": 2}))
	l.sync(t, "sub_box2")
	if got := says(); got != [4]bool{} {
		t.Fatalf("paid again: banner, terminal, email, alert = %v", got)
	}
}

// A late answer that the provider has no such subscription can't undo a
// newer read, or touch a replacement.
func TestAMissingAnswerDoesNotOverwriteANewerRead(t *testing.T) {
	l := newLapseBoxes(t)
	if known, err := l.srv.endMissingBoxes(t.Context(), "sub_box", billingNow); err != nil || !known {
		t.Fatal(known, err)
	}
	if b := l.boxes(t); !b.Live || !b.PeriodPaid || b.ended() {
		t.Fatalf("an answer from the same second ended it: %+v", b)
	}
	l.status(t, "canceled", 2)
	l.put(l.boxSub("sub_box2", "active", map[string]int64{"small": 2}))
	l.sync(t, "sub_box2")
	if known, err := l.srv.endMissingBoxes(t.Context(), "sub_box", billingNow.Add(time.Hour)); err != nil || known {
		t.Fatal(known, err)
	}
	if b := l.boxes(t); b.Subscription != "sub_box2" || !b.PeriodPaid {
		t.Fatalf("the replacement was ended: %+v", b)
	}
}

func TestUnpaidBoxesLeavesOutLostAndTerminated(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "canceled", 2)
	l.setBox(t, "one", "box-1", "ready", "$.lost", `{"confirmed_at":"2026-10-20T00:00:00Z"}`)
	l.pass(t, billingNow)
	if st, _ := l.clock(t); st.Used != 1 {
		t.Fatalf("a lost box counts: %+v", st)
	}
	l.setBox(t, "one", "box-2", "terminated", "$.cleared", `true`)
	l.pass(t, billingNow.Add(time.Hour))
	if _, on := l.clock(t); on {
		t.Fatal("the clock runs with no box left")
	}
}

func TestUnpaidBoxNotices(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "canceled", 2)
	at := func(d time.Duration, want int) {
		t.Helper()
		l.pass(t, billingNow.Add(d))
		if got := len(l.boxMail()); got != want {
			t.Fatalf("after %s: %d emails, want %d", d, got, want)
		}
	}
	day := 24 * time.Hour
	at(0, 1)
	first := l.boxMail()[0]
	for _, want := range []string{"one/box-1, one/box-2", "1 November 2026", l.srv.cfg.Origin + billingPagePath(l.acct.Sqid)} {
		if !strings.Contains(first, want) {
			t.Errorf("the email lacks %q:\n%s", want, first)
		}
	}
	at(time.Hour, 1)
	at(day, 2)
	at(6*day+12*time.Hour, 3)
	banner := func(now time.Time) string {
		lines, _ := l.srv.planBanner(context.Background(), l.acct, RoleOwner, now)
		return strings.Join(lines, "\n")
	}
	if b := banner(billingNow.Add(day)); !strings.Contains(b, "until 1 November 2026") {
		t.Errorf("banner in the 7 days = %q", b)
	}
	at(boxWeek, 4) // the 7 days are over: at once
	if last := l.boxMail()[3]; !strings.Contains(last, "ended on 1 November 2026") {
		t.Errorf("the last email = %s", last)
	}
	at(boxWeek+2*day, 4)
	at(2*boxWeek, 5) // then weekly
	if b := banner(billingNow.Add(boxWeek)); !strings.Contains(b, "7 days are over") {
		t.Errorf("banner after = %q", b)
	}
	st, _ := l.clock(t)
	if !st.NoticeAt.Equal(billingNow) {
		t.Errorf("notice recorded at %v", st.NoticeAt)
	}
}

// Another cap due in the same pass has its own email, and each is marked by
// itself.
func TestUnpaidBoxesGetTheirOwnEmail(t *testing.T) {
	l := newLapseBoxes(t)
	l.status(t, "canceled", 2)
	other := capState{AccountID: l.acct.ID, Cap: capRunningThings, Level: levelOver, Used: 9, Limit: 5, FirstOver: billingNow, GraceEnds: billingNow.Add(boxWeek)}
	boxes := capState{AccountID: l.acct.ID, Cap: capUnpaidBoxes, Level: levelOver, Used: 2, FirstOver: billingNow, GraceEnds: billingNow.Add(boxWeek)}
	if err := l.srv.notifyPlanOwners(t.Context(), l.acct, []capState{other, boxes}, billingNow); err != nil {
		t.Fatal(err)
	}
	sent := l.mail.sentCopy()
	if len(sent) != 2 || len(l.boxMail()) != 1 {
		t.Fatalf("%d emails, %d about boxes", len(sent), len(l.boxMail()))
	}
	for _, m := range sent {
		if strings.Contains(m, "9 of 5 apps") == strings.Contains(m, "one/box-1") {
			t.Errorf("one email mixes both, or says neither:\n%s", m)
		}
	}
	l.mail.mu.Lock()
	l.mail.err = errors.New("no")
	l.mail.mu.Unlock()
	next := billingNow.Add(24 * time.Hour)
	if err := l.srv.notifyPlanOwners(t.Context(), l.acct, []capState{boxes}, next); err != nil {
		t.Fatal(err)
	}
	if st, _ := l.clock(t); !st.RemindedAt.Equal(billingNow) {
		t.Errorf("a failed email was marked as sent: %+v", st)
	}
}

func TestPlanLapseMentionsPaidBoxes(t *testing.T) {
	l := newLapseBoxes(t)
	due := []capState{{AccountID: l.acct.ID, Cap: capRunningThings, Level: levelOver, Used: 9, Limit: 5, FirstOver: billingNow, GraceEnds: billingNow.Add(boxWeek)}}
	says := func() bool {
		_, body := l.srv.planNoticeEmail(t.Context(), l.acct, due, nil)
		said := strings.Contains(body, planNoticeCopy["email.boxes_stay"])
		// The banner says it too, whatever else is due.
		lines, _ := l.srv.planBanner(t.Context(), l.acct, RoleMember, billingNow)
		if slices.Contains(lines, billingCopy["boxes.state_no_plan"]) != said {
			t.Errorf("email says it: %v, banner: %q", said, lines)
		}
		return said
	}
	if says() {
		t.Error("said while the plan is paid")
	}
	b, err := l.st.BillingAccount(l.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.st.db.Exec(`UPDATE billing_accounts SET state = ? WHERE account_id = ?`, string(billing.StateEnded), b.AccountID); err != nil {
		t.Fatal(err)
	}
	if !says() {
		t.Error("not said once the plan has ended")
	}
	l.status(t, "canceled", 2)
	if says() {
		t.Error("said of boxes nobody pays for")
	}
}

// firing is the members each managed box rule names now, as "rule: box box",
// after a pass that starts from open.
func (l *lapseBoxes) firing(t *testing.T, now time.Time) []string {
	t.Helper()
	sig := newAlertSignals()
	l.srv.managedBoxSignals(context.Background(), sig, now)
	by := map[string][]string{}
	for _, sg := range sig.list {
		if sg.Firing {
			by[sg.Key.Rule] = append(by[sg.Key.Rule], sg.Key.Subject)
		}
	}
	var out []string
	for _, rule := range slices.Sorted(maps.Keys(by)) {
		out = append(out, strings.Replace(rule, l.acct.Sqid, "acct", 1)+": "+strings.Join(by[rule], " "))
	}
	return out
}

func (l *lapseBoxes) wantFiring(t *testing.T, now time.Time, want ...string) {
	t.Helper()
	if got := l.firing(t, now); !slices.Equal(got, want) {
		t.Fatalf("firing %q, want %q", got, want)
	}
}

func TestUnpaidBoxesAlert(t *testing.T) {
	l := newLapseBoxes(t)
	l.wantFiring(t, billingNow)
	l.status(t, "canceled", 2)
	l.pass(t, billingNow)
	l.wantFiring(t, billingNow.Add(boxWeek-time.Minute))
	over := billingNow.Add(boxWeek)
	l.wantFiring(t, over, "managed_boxes_unpaid@acct: one/box-1 one/box-2")
	l.setBox(t, "one", "box-1", "terminated", "$.cleared", `true`)
	l.wantFiring(t, over, "managed_boxes_unpaid@acct: one/box-2")
	l.put(l.boxSub("sub_box2", "active", map[string]int64{"small": 1}))
	l.sync(t, "sub_box2")
	l.wantFiring(t, over)
}

func TestTooManyBoxesAlert(t *testing.T) {
	l := newLapseBoxes(t)
	const both = "managed_boxes_over@acct: one/box-1 one/box-2"
	l.status(t, "past_due", 2)
	l.wantFiring(t, billingNow)
	l.status(t, "active", 1)
	l.wantFiring(t, billingNow, both)
	l.put(l.boxSub("sub_box", "active", map[string]int64{"large": 2, "small": 2}))
	l.sync(t, "sub_box")
	l.wantFiring(t, billingNow)
	if _, err := l.st.db.Exec(`DELETE FROM billing_boxes`); err != nil {
		t.Fatal(err)
	}
	l.wantFiring(t, billingNow, both)
	l.srv.billing.cfg.Boxes = nil
	l.wantFiring(t, billingNow)
}

// An open incident stays while it can't be judged, and closes when its
// boxes are gone or places aren't needed any more.
func TestBoxAlertsKeepStateWhenPricesAreBroken(t *testing.T) {
	l := newLapseBoxes(t)
	rule := metrics.RuleFor(unpaidBoxesRule, l.acct.Sqid)
	open := []alertIncident{{Scope: alertScopeFleet, Rule: rule, Level: "warning", Members: []string{"one/box-9"}}}
	gone := func() bool {
		sig := newAlertSignals()
		l.srv.managedBoxSignals(context.Background(), sig, billingNow)
		return slices.ContainsFunc(sig.withGone(open, billingNow), func(sg alertSignal) bool { return sg.Key.Subject == "one/box-9" && sg.Gone })
	}
	prices := l.srv.billing.cfg.Boxes
	l.srv.billing.cfg.Boxes, l.srv.billing.cfg.BoxesBroken = nil, true
	if gone() {
		t.Error("closed while the prices can't be used")
	}
	l.srv.billing.cfg.Boxes, l.srv.billing.cfg.BoxesBroken = prices, false
	l.srv.billing.boxesReady.Store(false)
	if gone() {
		t.Error("closed before the provider confirmed the prices")
	}
	l.srv.billing.boxesReady.Store(true)
	if !gone() {
		t.Error("a box that is gone keeps its incident")
	}
	l.srv.billing.cfg.Boxes = nil
	if !gone() {
		t.Error("open where no places are needed")
	}
}

func TestManagedBoxesAddNoFleetBoxHours(t *testing.T) {
	l := newLapseBoxes(t)
	reg, err := registry.Open(l.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "one", Account: l.acct.Sqid, Bucket: "one-data"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"box-1", "own"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "one", Label: label, TokenHash: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		hours := map[string]metrics.HourAgg{}
		for h := range 24 {
			hours[hourKey(h)] = metrics.HourAgg{Host: map[string]metrics.Agg{"cpu": {N: 60}}}
		}
		putStoreJSON(t, l.rel, "fleets/one/"+metrics.DayKey(label, "2026-10-24"), metrics.DayRollup{V: 1, Box: label, Date: "2026-10-24", Hours: hours})
	}
	hours := func() float64 {
		t.Helper()
		m, err := l.srv.fleetMeters(t.Context(), l.rel, billingNow.AddDate(0, 0, -2), billingNow)
		if err != nil {
			t.Fatal(err)
		}
		return m[l.acct.Sqid][usage.MeterFleetBoxHoursServer]
	}
	if got := hours(); math.Abs(got-24) > 1e-9 {
		t.Fatalf("hours = %v, want the enrolled box's 24", got)
	}
	l.setBox(t, "one", "box-1", "terminated", "$.cleared", `true`)
	if got := hours(); math.Abs(got-24) > 1e-9 {
		t.Fatalf("hours = %v once the managed box is gone, want 24", got)
	}
}
