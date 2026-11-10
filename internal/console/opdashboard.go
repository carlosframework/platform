package console

import (
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// The dashboard (/fleet, spec 2026-10-25 Part 3): who is using the
// platform, what they are doing, and whether everything is running. It
// reads SQLite for the people, accounts and activity, the job registry and
// the alert projection in memory, and the same bucket objects Boxes reads
// (opboxes.go), each once per view.

// dashSummaryOld is the age past which fleet.json no longer describes the
// boxes: three missed snapshot periods, the boxes' own staleness rule.
const dashSummaryOld = 3 * status.SnapshotPeriod

// Latest activity is one row per person (dashActors) among the newest
// dashActivityWindow audit rows, up to dashActivityPeople of them. A
// window of rows rather than of time: one indexed read of a bounded size
// however busy the platform is, and never empty while anything has
// happened; at twenty times the people shown, one person's burst (a
// deploy is about ten rows) cannot crowd out the rest.
const (
	dashActivityWindow = 200
	dashActivityPeople = 10
)

// The words the dashboard computes (copy record OPS-21 to OPS-76).
const (
	dashAllClear   = "Everything is running."
	dashOneThing   = "1 thing needs attention"
	dashThings     = "%d things need attention"
	dashWordHealth = "Healthy"
	dashWordBusy   = "Busy"
	dashWordSilent = "Silent"
	dashWordStale  = "Stale"
	dashUnknown    = "unknown"
	// opHostsUnread stands for the box reports when they could not be
	// listed or read: a callout item, the dashboard's Boxes section and
	// the Hosts section of Boxes.
	opHostsUnread = "Could not read the box reports."
)

// attentionItem is one line of the needs-attention callout: Lead, then Code
// (a box, service, rule or job name, shown as code) when set, then Tail,
// then a link to where it can be seen.
type attentionItem struct{ Lead, Code, Tail, Href, Link string }

// attentionInput is everything the callout is judged from. Boxes is the
// very slice the Boxes table renders (dashBoxes), so the two never
// disagree about a box.
type attentionInput struct {
	Fleet        *status.Fleet
	FleetErr     error
	Boxes        []dashBox
	HostsErr     error
	Now          time.Time
	Alerts       []FiringAlert
	AlertsKnown  bool
	StorePending *int
	Jobs         []JobStatus
	// HostsIncomplete is a listing read with some reports missing from
	// it (opHostRows): the same item as HostsErr.
	HostsIncomplete bool
}

// attnCode is an item whose format holds one %s, the code: the text before
// it is Lead and the text after it, formatted with rest, is Tail.
func attnCode(format, code, href, link string, rest ...any) attentionItem {
	lead, tail, _ := strings.Cut(format, "%s")
	if len(rest) > 0 {
		tail = fmt.Sprintf(tail, rest...)
	}
	return attentionItem{Lead: lead, Code: code, Tail: tail, Href: href, Link: link}
}

// attentionItems is the callout's list and tone: one item per Silent row of
// Boxes, box reports that could not be listed or read, an old summary, a
// summary that could not be read, each down
// service, each firing alert (once the projection is known), the storage
// queue when it is waiting, and each job whose last run failed. The tone is
// negative when a service is down, warning for anything else, positive for
// nothing. No fleet.json yet is not an item: Boxes says so.
func attentionItems(in attentionInput) (items []attentionItem, tone string) {
	boxes := opRailLabel("boxes")
	for _, b := range in.Boxes {
		if b.Status.Label == dashWordSilent {
			items = append(items, attnCode("Box %s has stopped reporting.", b.Label, "/fleet/boxes#box-"+b.Label, boxes))
		}
	}
	if in.HostsErr != nil || in.HostsIncomplete {
		items = append(items, attentionItem{Lead: opHostsUnread, Href: "/fleet/boxes", Link: boxes})
	}
	down := false
	if in.FleetErr != nil {
		items = append(items, attentionItem{Lead: "Could not read the fleet summary."})
	} else if in.Fleet != nil {
		if age := in.Now.Sub(in.Fleet.GeneratedAt); age > dashSummaryOld {
			items = append(items, attentionItem{
				Lead: fmt.Sprintf("The fleet summary is %s old. Box readings may be out of date.", humanAge(age)),
				Href: "/fleet/boxes", Link: boxes,
			})
		}
		for _, svc := range in.Fleet.Services {
			if !svc.Up {
				down = true
				items = append(items, attnCode("%s is down.", svc.Name, "/fleet/boxes", boxes))
			}
		}
	}
	if in.AlertsKnown {
		for _, a := range in.Alerts {
			items = append(items, attnCode("Alert %s is firing on %s.", a.Rule, "/fleet/metrics", opRailLabel("metrics"), a.Box))
		}
	}
	if n := in.StorePending; n != nil && *n > 0 {
		lead := fmt.Sprintf("%d storage requests are waiting for approval.", *n)
		if *n == 1 {
			lead = "1 storage request is waiting for approval."
		}
		items = append(items, attentionItem{Lead: lead, Href: "/fleet/store", Link: opRailLabel("store")})
	}
	var failed []string
	for _, j := range in.Jobs {
		if j.State == JobFailed {
			label, ok := jobLabels[j.Name]
			if !ok {
				label = j.Name
			}
			failed = append(failed, label)
		}
	}
	sort.Strings(failed)
	for _, label := range failed {
		items = append(items, attnCode("%s failed on its last run.", label, "/fleet/boxes#jobs", "Background jobs"))
	}
	switch {
	case down:
		tone = "negative"
	case len(items) > 0:
		tone = "warning"
	default:
		tone = "positive"
	}
	return items, tone
}

// dashBar is one day of the new-people chart: its count and its height
// bucket, 0 to 20 (co-h, styled by ops.css).
type dashBar struct {
	Day  time.Time
	N, H int
}

// dashBars is the chart's bars, in days' order. A bar's height is
// round(20 × n / max), at least 1 for a day with anyone, and 0 for every
// day when nobody joined in the window.
func dashBars(days []DayCount) []dashBar {
	top := 0
	for _, d := range days {
		top = max(top, d.N)
	}
	out := make([]dashBar, len(days))
	for i, d := range days {
		out[i] = dashBar{Day: d.Day, N: d.N}
		if top > 0 && d.N > 0 {
			out[i].H = max(int(math.Round(20*float64(d.N)/float64(top))), 1)
		}
	}
	return out
}

// dashDelta is a week-on-week change: a rise is positive, a fall or no
// change neutral (fewer sign-ups is not an error).
func dashDelta(now, prev int) (text, tone string) {
	switch d := now - prev; {
	case d > 0:
		return fmt.Sprintf("+%s from last week", opNumber(d)), "positive"
	case d < 0:
		return fmt.Sprintf("−%s from last week", opNumber(-d)), "neutral"
	default:
		return "same as last week", "neutral"
	}
}

// dashStats is the headline band: People (the lead), new people and new
// accounts this week against last, apps, and deploys today.
func dashStats(c OperatorCounts) []opStat {
	people := opStat{Label: "People", Value: opNumber(c.People), Lead: true,
		Note: fmt.Sprintf("%s active in the last 30 days", opNumber(c.Active30))}
	newPeople := opStat{Label: "New people this week", Value: opNumber(c.NewPeople7)}
	newPeople.Delta, newPeople.Tone = dashDelta(c.NewPeople7, c.NewPeoplePrev7)
	newAccounts := opStat{Label: "New accounts this week", Value: opNumber(c.NewAccounts7)}
	newAccounts.Delta, newAccounts.Tone = dashDelta(c.NewAccounts7, c.NewAccountsPrev7)
	apps := opStat{Label: "Apps", Value: opNumber(c.Apps), Delta: "none new this week", Tone: "neutral"}
	if c.NewApps7 > 0 {
		apps.Delta, apps.Tone = fmt.Sprintf("+%s this week", opNumber(c.NewApps7)), "positive"
	}
	deploys := opStat{Label: "Deploys today", Value: opNumber(c.DeploysToday)}
	if c.DeploysToday > 0 {
		deploys.Note = fmt.Sprintf("across %s apps", opNumber(c.DeployApps))
		if c.DeployApps == 1 {
			deploys.Note = "across 1 app"
		}
	}
	return []opStat{people, newPeople, newAccounts, apps, deploys}
}

// billingDashStat is the Dashboard's billing tile (billing dashboard plan 2,
// Task 7): Paying accounts, the paying count, and under it ARR in euros a
// year; when any of it converted, its amounts in their own currencies and
// the rate day follow, as the overview's converted totals carry them. Both
// figures go through opMoney: the count declares the facts and payments,
// ARR those, the amounts and its currencies' rates. A refused count reads
// Not available yet with ARR's reason under it; a refused ARR beside a
// shown count reads Not available yet and its reason in place of the note.
// The whole tile links to Billing, and says so in test mode.
func billingDashStat(rev billingRevenue, in moneyInputs) (opStat, []opMoneyFigure) {
	var figs []opMoneyFigure
	st := opStat{Label: billCopyDashTile, Href: "/fleet/billing", Link: billCopyDashTileLink}
	if rev.TestMode {
		st.Flag = billCopyDashTileTestMode
	}
	paying := opMoney(&figs, "dash.paying", in, moneyUse{Inputs: inFacts | inPayments}, nil,
		func() string { return opNumber(rev.Paying) })
	st.Value = paying.Text
	cur := slices.Sorted(maps.Keys(rev.ByCurrency))
	arrUse := opBillingUse(inFacts|inPayments|inAmounts, cur, "")
	arr := opBillingMoney(&figs, "dash.arr", in, arrUse, nil, rev.EUR, nativeAmounts(rev.ByCurrency))
	switch {
	case !arr.Shown && !paying.Shown:
		st.Note = arr.Reason
	case !arr.Shown:
		st.Note = arr.Text + ". " + arr.Reason
	case arr.Native != "":
		st.Note = fmt.Sprintf(billCopyDashTileNote, arr.Text) + " (" + arr.Native + "), " +
			fmt.Sprintf(billCopyRateNote, opBillingRateDay(in.Rates.Day))
	default:
		st.Note = fmt.Sprintf(billCopyDashTileNote, arr.Text)
	}
	return st, figs
}

// dashBox is one row of the dashboard's Boxes table. Meter is nil for a
// silent box or one with no metrics block; LastSeen is zero for a box no
// report was read for.
type dashBox struct {
	Label, Region string
	Status        opPill
	Meter         *opMeter
	LastSeen      time.Time
}

// Unknown is the word for a reading the row does not have (OPS-76).
func (dashBox) Unknown() string { return dashUnknown }

// dashLoadPill is a reporting box's status from its fleet.json load word.
func dashLoadPill(load *string) opPill {
	if load != nil {
		switch *load {
		case "busy":
			return opPill{Label: dashWordBusy, Tone: "warning"}
		case "critical":
			return opPill{Label: dashWordBusy, Tone: "negative"}
		}
	}
	return opPill{Label: dashWordHealth, Tone: "positive"}
}

// dashSummaryStale is whether f is too old to describe the boxes.
func dashSummaryStale(f *status.Fleet, now time.Time) bool {
	return f != nil && now.Sub(f.GeneratedAt) > dashSummaryOld
}

// dashBoxes is the Boxes table: one row per HostRow, in label order, joined
// by label with fleet.json's box for its load word, plus a row for any box
// fleet.json lists that no report was read for (no meter, no last report).
// Every row is Stale when fleet.json itself is old (stale is then true);
// otherwise a stale HostRow, or for a fleet.json-only box FleetBox.Stale,
// is Silent, a busy or critical load is Busy, and the rest are Healthy.
// Staleness is judged against now.
func dashBoxes(f *status.Fleet, hosts []HostRow, now time.Time) (rows []dashBox, stale bool) {
	stale = dashSummaryStale(f, now)
	byLabel := map[string]*status.FleetBox{}
	if f != nil {
		for i := range f.Boxes {
			byLabel[f.Boxes[i].Label] = &f.Boxes[i]
		}
	}
	seen := map[string]bool{}
	for _, h := range hosts {
		seen[h.Label] = true
		row := dashBox{Label: h.Label, Region: h.Region, LastSeen: h.LastSeen}
		var load *string
		if fb := byLabel[h.Label]; fb != nil {
			load = fb.Load
			if row.Region == "" {
				row.Region = fb.Region
			}
		}
		if h.Stale {
			row.Status = opPill{Label: dashWordSilent, Tone: "negative"}
		} else {
			row.Status = dashLoadPill(load)
			if p := memUsedPercent(h.Metrics); p >= 0 {
				row.Meter = &opMeter{Percent: p, Text: fmt.Sprintf("%d%%", p)}
			}
		}
		rows = append(rows, row)
	}
	if f != nil {
		for _, fb := range f.Boxes {
			if seen[fb.Label] {
				continue
			}
			row := dashBox{Label: fb.Label, Region: fb.Region, Status: dashLoadPill(fb.Load)}
			if fb.Stale {
				row.Status = opPill{Label: dashWordSilent, Tone: "negative"}
			}
			rows = append(rows, row)
		}
	}
	return dashFinish(rows, stale), stale
}

// dashFinish sorts rows by label, names an empty region unknown, and marks
// every row Stale under an old summary.
func dashFinish(rows []dashBox, stale bool) []dashBox {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Label < rows[j].Label })
	for i := range rows {
		if rows[i].Region == "" {
			rows[i].Region = dashUnknown
		}
		if stale {
			rows[i].Status = opPill{Label: dashWordStale, Tone: "warning"}
		}
	}
	return rows
}

// dashView is the dashboard's data (page.Dash).
type dashView struct {
	Attention []attentionItem
	Tone      string
	Stats     []opStat
	Bars      []dashBar
	Newest    []PersonRow
	// Actors is Latest activity: one row per person (dashActors).
	Actors   []dashActor
	Boxes    []dashBox
	HasFleet bool
	// HostsUnread is OPS-154 when the box reports could not be listed,
	// shown in place of the Boxes rows, or when some could not be read,
	// shown above the rows that were; "" otherwise.
	HostsUnread string
	Jobs        []opJobRow
}

// NotAvailable is the billing tile's word for a figure it cannot stand
// behind (BDP-7): the template mutes a tile showing it, as the Billing
// overview does.
func (d *dashView) NotAvailable() string { return billCopyNotAvailable }

// ActorsHead is Latest activity's head row.
func (d *dashView) ActorsHead() []string { return activityDashHead }

// Title is the callout's heading.
func (d *dashView) Title() string {
	switch len(d.Attention) {
	case 0:
		return dashAllClear
	case 1:
		return dashOneThing
	default:
		return fmt.Sprintf(dashThings, len(d.Attention))
	}
}

// Icon is the callout's icon slug for its tone.
func (d *dashView) Icon() string {
	switch d.Tone {
	case "negative":
		return "circle-x"
	case "warning":
		return "triangle-alert"
	default:
		return "circle-check"
	}
}

// handleDashboard serves the dashboard at /fleet, for signed-in operators
// only, behind operatorOnly's 404-to-everyone gate. A failed SQLite read
// leaves its section empty and a failed bucket read is a callout item (and,
// for the box reports, OPS-154 in place of the Boxes rows, or above the
// rows read when some reports could not be); neither is a 500.
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	now := s.now()
	p := s.opPage(addr, raw, "dashboard")
	d := &dashView{}

	if c, err := s.store.OperatorCounts(now); err != nil {
		log.Printf("console: dashboard counts: %v", err)
	} else {
		d.Stats = dashStats(c)
	}
	// The billing tile, only on a console with billing on; a failed read
	// leaves it out.
	if s.billing != nil {
		if rev, _, err := s.billingRevenueNow(now); err != nil {
			log.Printf("console: dashboard billing: %v", err)
		} else {
			st, _ := billingDashStat(rev, rev.Inputs)
			d.Stats = append(d.Stats, st)
		}
	}
	if days, err := s.store.NewPeoplePerDay(now, 30); err != nil {
		log.Printf("console: dashboard new people per day: %v", err)
	} else {
		d.Bars = dashBars(days)
	}
	if people, err := s.store.NewestPeople(5); err != nil {
		log.Printf("console: dashboard newest people: %v", err)
	} else {
		d.Newest = people
	}
	if feed, err := s.store.ActivityFeed(ActivityFilter{}, 0, dashActivityWindow); err != nil {
		log.Printf("console: dashboard activity: %v", err)
	} else {
		d.Actors = dashActors(feed, dashActivityPeople)
	}

	// The dashboard's three bucket reads are independent and run at once:
	// status/fleet.json, the box reports and the storage queue. Operator
	// pages are seldom viewed and keep no cache.
	var (
		f                  *status.Fleet
		fleetErr, hostsErr error
		hosts              []HostRow
		complete           bool
		pending            *int
		pendingErr         error
	)
	runConcurrently(
		func() { f, fleetErr = s.opFleetJSON(ctx, &p) },
		func() { hosts, complete, hostsErr = s.opHostRows(ctx, &p) },
		func() { pending, pendingErr = s.opStorePending(ctx, &p) },
	)
	if fleetErr != nil {
		log.Printf("console: dashboard fleet view: %v", fleetErr)
		f = nil
	}
	d.HasFleet = f != nil
	if hostsErr != nil {
		log.Printf("console: dashboard fleet hosts: %v", hostsErr)
		d.HostsUnread = opHostsUnread
	} else {
		d.Boxes, _ = dashBoxes(f, hosts, now)
		if !complete {
			log.Printf("console: dashboard fleet hosts: some box reports could not be read")
			d.HostsUnread = opHostsUnread
		}
	}
	for i := range d.Boxes {
		if _, name := s.boxRegion(d.Boxes[i].Label); name != "" {
			d.Boxes[i].Region = name
		}
	}
	if pendingErr != nil {
		log.Printf("console: dashboard storage queue: %v", pendingErr)
	}
	alerts, known := s.alertsNow.Firing()
	jobs := s.jobs.Snapshot()
	d.Attention, d.Tone = attentionItems(attentionInput{
		Fleet: f, FleetErr: fleetErr, Boxes: d.Boxes, HostsErr: hostsErr, HostsIncomplete: hostsErr == nil && !complete, Now: now,
		Alerts: alerts, AlertsKnown: known, StorePending: pending, Jobs: jobs,
	})
	d.Jobs = opJobRows(jobs)
	p.Dash = d
	s.render(w, http.StatusOK, "ops_dashboard", p)
}
