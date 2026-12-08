package console

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// The copy unhealthy rule's randomized simulation (app alerts addendum
// §3.3, §5.1, §10). Each pass runs the production path in memory: the root
// heartbeats, as the hubs' jobs measured the copies, encoded and decoded;
// sig.copyEvidence (what heartbeatSignals calls) and copySignals; then
// stepIncidents and the listings, as the step commits them. An independent
// model works out from the same ground truth what the members should be,
// and the invariant's entry, exit and liveness rules are checked from the
// ground truth directly.

// csEngine is the console's side: what the database holds between passes.
type csEngine struct {
	open     []alertIncident
	recent   map[alertKey][]time.Time
	listings map[copyID]copyListing
	nextID   int64
}

func newCsEngine() *csEngine {
	return &csEngine{recent: map[alertKey][]time.Time{}, listings: map[copyID]copyListing{}}
}

// csSettings is one pass's copy rule settings.
type csSettings struct {
	scope  map[string]alertRuleSetting
	perApp map[[2]string]appRuleSetting
	live   map[[2]string]bool
}

// pass runs one engine pass over the root heartbeats: listed is the root
// LIST's labels (nil: the LIST failed), decoded the heartbeats read.
func (e *csEngine) pass(t *testing.T, listed map[string]bool, decoded []status.Box, st csSettings, now time.Time) {
	t.Helper()
	sig := newAlertSignals()
	if listed != nil {
		var boxes []status.Box
		for _, b := range decoded {
			raw, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			var got status.Box
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			got.Label = b.Label
			boxes = append(boxes, got)
		}
		sig.copyEvidence(listed, boxes, now)
	}
	extras := (&Server{}).copySignals(sig, e.open, e.listings, st.scope, st.perApp, st.live, now)
	changed, fires, _ := stepIncidents(e.open, e.recent, sig.withGone(e.open, now), func(alertKey) bool { return false }, now)
	for i := range changed {
		if changed[i].ID == 0 {
			e.nextID++
			changed[i].ID = e.nextID
		}
	}
	byID := map[int64]alertIncident{}
	for _, in := range changed {
		byID[in.ID] = in
	}
	var open []alertIncident
	for _, in := range e.open {
		if c, ok := byID[in.ID]; ok {
			in = c
			delete(byID, in.ID)
		}
		if in.ClosedAt.IsZero() {
			open = append(open, in)
		}
	}
	for _, in := range changed {
		if _, new := byID[in.ID]; new && in.ClosedAt.IsZero() {
			open = append(open, in)
		}
	}
	e.open = open
	for _, f := range fires {
		e.recent[f.Key] = append(e.recent[f.Key], f.At)
	}
	for k, ats := range e.recent {
		ats = slices.DeleteFunc(ats, func(at time.Time) bool { return at.Before(now.Add(-alertFlapWindow)) })
		if len(ats) == 0 {
			delete(e.recent, k)
		} else {
			e.recent[k] = ats
		}
	}
	for _, l := range extras.Listings {
		e.listings[l.ID] = l
	}
	for _, id := range extras.DropListings {
		delete(e.listings, id)
	}
}

// restart is a console restart: incidents and listings as read back from
// their columns.
func (e *csEngine) restart(t *testing.T) {
	t.Helper()
	var open []alertIncident
	for _, in := range e.open {
		raw, err := json.Marshal(in.Members)
		if err != nil {
			t.Fatal(err)
		}
		in.Members = nil
		if err := json.Unmarshal(raw, &in.Members); err != nil {
			t.Fatal(err)
		}
		for _, p := range []*time.Time{&in.OpenedAt, &in.NotifyAt, &in.LastSeenAt, &in.LastReminderAt, &in.LastUpdateAt} {
			*p = alertTime(alertUnix(*p))
		}
		open = append(open, in)
	}
	e.open = open
	for id, l := range e.listings {
		l.SampledAt = copySampledTime(copySampledAt(l.SampledAt))
		e.listings[id] = l
	}
}

func (e *csEngine) incident(rule string) (alertIncident, bool) {
	for _, in := range e.open {
		if in.Rule == rule {
			return in, true
		}
	}
	return alertIncident{}, false
}

// ---- the world -----------------------------------------------------------------

const csAccount = "tst"

var csApps = []string{"shop", "blog", "wiki"}

// csBoxes are where copies run; b1 is in two fleets.
var csBoxes = [][2]string{{"", "b1"}, {"r10r", "b1"}, {"r10r", "b2"}}

// csCopy is one copy's ground truth.
type csCopy struct {
	id       copyID
	inc      string
	assigned bool
	assignAt time.Time
	up       bool
	downAt   time.Time // when it last stopped running
	downKind string    // how it reads while not running: down, failed or unknown
}

// csHub is a root box's heartbeat writer.
type csHub struct {
	label    string
	listed   bool
	tunnels  bool          // false: armed without tunnels, reads every copy down
	armed    bool          // writes copy evidence
	start    time.Time     // the process (and its prober's jobs) started
	syncAt   time.Time     // the prober's first sync; before it, incomplete
	clockOff time.Duration // the wall clock's error
	silentTo time.Time     // writes nothing before this
	legacy   bool          // an older release: none of the new fields
	stuck    bool          // its next heartbeat repeats the last one's wall time
	hb       *csBeat
}

// csBeat is one written heartbeat and what it says, for the model.
type csBeat struct {
	box      status.Box
	complete bool
	sampled  *time.Time
	readings map[copyID]replicas.Copy
	dropped  bool
}

// read is the reading hub h's job would give c at w.
func (h *csHub) read(c *csCopy, w time.Time) replicas.Copy {
	start := h.start
	if c.assignAt.After(start) {
		start = c.assignAt
	}
	r := replicas.Copy{Host: c.id.Host, Account: c.id.Account, App: c.id.App, Fleet: c.id.Fleet, Box: c.id.Box, Incarnation: c.inc}
	since := func(from time.Time) int64 { return int64(w.Sub(from) / time.Second) }
	switch {
	case !h.tunnels:
		r.State, r.NotRunningFor = "down", since(start)
	case c.up:
		r.State, r.Healthy = "running", true
	case c.downAt.After(start):
		r.State, r.NotRunningFor = c.downKind, since(c.downAt)
	case c.downKind == "down":
		r.State, r.NotRunningFor = "down", since(start)
	case w.Sub(start) < 15*time.Minute:
		r.State, r.NotRunningFor = "starting", since(start)
	default:
		r.State, r.NotRunningFor = "failed", since(start)
	}
	return r
}

// write is h's heartbeat written at w.
func (h *csHub) write(copies []*csCopy, w time.Time, rnd *rand.Rand) *csBeat {
	wall := w.Add(h.clockOff)
	b := &csBeat{box: status.Box{Label: h.label, GeneratedAt: wall}, readings: map[copyID]replicas.Copy{}}
	m := &status.BoxMetrics{Release: "v0.48.0"}
	b.box.Metrics = m
	if !h.armed {
		return b
	}
	if rnd.Intn(50) == 0 {
		// Over the size bound: the copy fields dropped, with the marker.
		m.CopyFieldsDropped, b.dropped = true, true
		return b
	}
	synced := !w.Before(h.syncAt)
	if !h.legacy {
		b.sampled = &wall
		b.complete = synced
		m.ReplicaCopiesSampledAt, m.ReplicaCopiesComplete = &wall, synced
	}
	if !synced {
		return b // not synced (or stopping): an empty, incomplete table
	}
	for _, c := range copies {
		if !c.assigned {
			continue
		}
		r := h.read(c, w)
		if h.legacy {
			r.NotRunningFor = 0
		}
		if m.ReplicaCopies == nil {
			m.ReplicaCopies = map[string][]replicas.Copy{}
		}
		m.ReplicaCopies[r.Host] = append(m.ReplicaCopies[r.Host], r)
		b.readings[c.id] = r
	}
	return b
}

// csWorld is one seed's world.
type csWorld struct {
	rnd       *rand.Rand
	copies    []*csCopy
	hubs      []*csHub
	primary   *csHub
	hubSeq    int
	scopeOn   bool
	scopeN    *float64
	perApp    map[[2]string]appRuleSetting
	purged    map[string]bool
	listFails bool
	unread    map[string]bool
}

func newCsWorld(seed int64, now time.Time) *csWorld {
	rnd := rand.New(rand.NewSource(seed))
	w := &csWorld{rnd: rnd, perApp: map[[2]string]appRuleSetting{}, purged: map[string]bool{}}
	boxes := csBoxes[:1+rnd.Intn(len(csBoxes))]
	if rnd.Intn(2) == 0 && len(boxes) == 1 {
		boxes = csBoxes[:2] // the box name in two fleets
	}
	seen := map[copyID]bool{}
	for n := 1 + rnd.Intn(6); len(w.copies) < n; {
		box := boxes[rnd.Intn(len(boxes))]
		app := csApps[rnd.Intn(len(csApps))]
		id := copyID{Account: csAccount, App: app, Host: app + ".example.com", Fleet: box[0], Box: box[1]}
		if seen[id] {
			if len(seen) == len(boxes)*len(csApps) {
				break
			}
			continue
		}
		seen[id] = true
		w.copies = append(w.copies, &csCopy{id: id, inc: "inc-1", assigned: true, up: rnd.Intn(3) > 0,
			downAt: now.Add(-time.Duration(rnd.Intn(30)) * time.Minute), downKind: "down"})
	}
	w.primary = w.newHub(now, true)
	w.scopeOn = rnd.Intn(2) == 0
	return w
}

func (w *csWorld) newHub(now time.Time, tunnels bool) *csHub {
	w.hubSeq++
	h := &csHub{label: fmt.Sprintf("hub-%d", w.hubSeq), listed: true, tunnels: tunnels, armed: true,
		start: now.Add(-time.Duration(w.rnd.Intn(5)) * time.Minute)}
	h.syncAt = h.start.Add(time.Duration(w.rnd.Intn(8)) * time.Minute)
	w.hubs = append(w.hubs, h)
	return h
}

func (w *csWorld) settings() csSettings {
	st := csSettings{scope: map[string]alertRuleSetting{}, perApp: maps.Clone(w.perApp), live: map[[2]string]bool{}}
	if w.scopeOn || w.scopeN != nil || w.rnd.Intn(2) == 0 {
		st.scope[copyUnhealthyKind] = alertRuleSetting{Enabled: w.scopeOn, Threshold: w.scopeN}
	}
	for _, app := range csApps {
		if !w.purged[app] {
			st.live[[2]string{csAccount, app}] = true
		}
	}
	return st
}

// step moves the world on by one five-minute interval ending at now, and
// returns the root LIST's labels (nil: it failed) and the heartbeats read.
func (w *csWorld) step(now time.Time) (map[string]bool, []status.Box) {
	rnd := w.rnd
	from := now.Add(-5 * time.Minute)
	// The copies.
	for _, c := range w.copies {
		switch {
		case !c.assigned:
			if rnd.Intn(15) == 0 {
				c.assigned, c.assignAt = true, from
				if rnd.Intn(2) == 0 {
					c.inc = fmt.Sprintf("inc-%d", rnd.Intn(1000))
				}
			}
		case rnd.Intn(80) == 0:
			c.assigned = false
		case c.up && rnd.Intn(10) == 0:
			c.up, c.downAt = false, from
			c.downKind = []string{"down", "failed", "unknown", "down"}[rnd.Intn(4)]
		case !c.up && rnd.Intn(4) == 0:
			c.up = true
		}
	}
	// The settings.
	switch rnd.Intn(30) {
	case 0:
		w.scopeOn = !w.scopeOn
	case 1:
		n := float64([]int{3, 5, 10, 20}[rnd.Intn(4)])
		w.scopeN = &n
	case 2:
		app := [2]string{csAccount, csApps[rnd.Intn(len(csApps))]}
		if _, ok := w.perApp[app]; ok && rnd.Intn(2) == 0 {
			delete(w.perApp, app)
		} else {
			st := appRuleSetting{Enabled: rnd.Intn(3) > 0}
			if rnd.Intn(2) == 0 {
				n := float64([]int{3, 5, 15}[rnd.Intn(3)])
				st.Threshold = &n
			}
			w.perApp[app] = st
		}
	case 3:
		if rnd.Intn(10) == 0 {
			w.purged[csApps[rnd.Intn(len(csApps))]] = true
		}
	}
	// The hubs.
	if rnd.Intn(150) == 0 {
		// The primary leaves the listing; a new one takes over.
		w.primary.listed = false
		w.primary = w.newHub(now, true)
	}
	var second *csHub
	for _, h := range w.hubs {
		if !h.tunnels && h.listed {
			second = h
		}
	}
	switch {
	case second == nil && rnd.Intn(40) == 0:
		w.newHub(from, false) // joins w.hubs, where the loop below finds it
	case second != nil && rnd.Intn(15) == 0:
		second.listed = false
	}
	w.unread = map[string]bool{}
	for _, h := range w.hubs {
		if !h.listed {
			continue
		}
		switch rnd.Intn(40) {
		case 0, 1:
			// Restarts inside the interval: a stopping heartbeat, then
			// jobs afresh and a prober not synced for a while.
			h.start = from.Add(time.Duration(1+rnd.Intn(4)) * time.Minute)
			h.syncAt = h.start.Add(time.Duration(rnd.Intn(8)) * time.Minute)
		case 2:
			h.silentTo = now.Add(time.Duration(5+rnd.Intn(25)) * time.Minute) // goes stale
		case 3:
			h.clockOff += time.Duration(rnd.Intn(21)-10) * time.Minute
		case 4:
			h.legacy = !h.legacy && rnd.Intn(2) == 0
		case 5, 6:
			w.unread[h.label] = true
		case 7:
			// The wall clock steps back to the last heartbeat's time, so
			// the next sample is not after it.
			h.stuck = true
		}
		if now.Before(h.silentTo) || rnd.Intn(7) == 0 {
			continue // nothing new: the last heartbeat is read again
		}
		at := now.Add(-time.Duration(rnd.Intn(240)) * time.Second)
		if h.stuck && h.hb != nil {
			h.clockOff, h.stuck = h.hb.box.GeneratedAt.Sub(at), false
		}
		if at.Before(h.start) && !from.After(h.start) && rnd.Intn(2) == 0 {
			// Written while stopping: incomplete.
			stop := *h
			stop.syncAt = now.Add(time.Hour)
			h.hb = stop.write(w.copies, at, rnd)
			continue
		}
		h.hb = h.write(w.copies, at, rnd)
	}
	if rnd.Intn(30) == 0 {
		return nil, nil // the root LIST failed
	}
	listed := map[string]bool{}
	var decoded []status.Box
	for _, h := range w.hubs {
		if !h.listed {
			continue
		}
		listed[h.label] = true
		if h.hb != nil && !w.unread[h.label] {
			decoded = append(decoded, h.hb.box)
		}
	}
	return listed, decoded
}

// ---- the model -----------------------------------------------------------------

// csTruth is what one pass's root heartbeats say about one copy, worked
// out from the hubs' own records, not from the production builder.
type csTruth struct {
	listers []*csHub // fresh heartbeats listing it
	reading *replicas.Copy
}

func (w *csWorld) truth(listed map[string]bool, now time.Time) map[copyID]csTruth {
	out := map[copyID]csTruth{}
	for _, h := range w.hubs {
		if !listed[h.label] || h.hb == nil || w.unread[h.label] || now.Sub(h.hb.box.GeneratedAt) > 15*time.Minute {
			continue
		}
		for id := range h.hb.readings {
			t := out[id]
			t.listers = append(t.listers, h)
			out[id] = t
		}
	}
	for id, t := range out {
		if len(t.listers) == 1 && t.listers[0].hb.complete {
			r := t.listers[0].hb.readings[id]
			t.reading = &r
			out[id] = t
		}
	}
	return out
}

// admitted is the model's admission: a live app's own row, else the
// fleet's, else off; its threshold, else the fleet's, else 5 minutes.
func (st csSettings) admitted(app string) (bool, time.Duration) {
	key := [2]string{csAccount, app}
	n := 5.0
	sc, scoped := st.scope[copyUnhealthyKind]
	if scoped && sc.Threshold != nil {
		n = *sc.Threshold
	}
	pa, own := st.perApp[key]
	if own && pa.Threshold != nil {
		n = *pa.Threshold
	}
	on := false
	switch {
	case !st.live[key]:
	case own:
		on = pa.Enabled
	case scoped:
		on = sc.Enabled
	}
	return on, time.Duration(n * float64(time.Minute))
}

func csPastN(r *replicas.Copy, n time.Duration) bool {
	return (r.State == "down" || r.State == "failed" || r.State == "unknown") && r.NotRunningFor > 0 &&
		time.Duration(r.NotRunningFor)*time.Second >= n
}

// csModel is the expected incidents, kept apart from the production
// structures.
type csModel struct {
	listings  map[copyID]copyListing
	incidents map[string]*csIncident
	fires     map[alertKey][]time.Time
}

type csIncident struct {
	firing, kept map[string]bool
	flapping     bool
	quiet        bool
	quietSince   time.Time
}

type csVerdict int

const (
	csKeep csVerdict = iota
	csFiring
	csNotFiring
	csGone
)

// verdict is §3.3 for one copy, from the ground truth.
func (m *csModel) verdict(id copyID, tr csTruth, w *csWorld, listed map[string]bool, firing bool, n time.Duration, now time.Time) csVerdict {
	if len(tr.listers) > 1 {
		return csKeep
	}
	if r := tr.reading; r != nil {
		if r.State == "running" && r.Healthy {
			return csNotFiring
		}
		if csPastN(r, n) {
			return csFiring
		}
	}
	if l, ok := m.listings[id]; ok && len(tr.listers) == 0 {
		if !listed[l.Hub] {
			return csGone
		}
		for _, h := range w.hubs {
			if h.label != l.Hub || h.hb == nil || !listed[h.label] || w.unread[h.label] || !h.hb.complete ||
				now.Sub(h.hb.box.GeneratedAt) > 15*time.Minute {
				continue
			}
			if !l.SampledAt.IsZero() && h.hb.sampled.After(l.SampledAt) {
				return csGone // fresh, complete, later, and it does not list it
			}
		}
	}
	if len(tr.listers) == 1 && (firing || tr.reading == nil) {
		return csKeep
	}
	if tr.reading != nil {
		return csNotFiring
	}
	return csKeep
}

// csSignal is one model signal.
type csSignal struct {
	v     csVerdict
	admin bool
}

// step applies one pass to the model, returning how many flapping
// incidents an administrative gone closed.
func (m *csModel) step(w *csWorld, listed map[string]bool, st csSettings, now time.Time) (adminCloses int) {
	signals := map[string]map[string]csSignal{} // rule -> member
	add := func(rule, member string, s csSignal) {
		if signals[rule] == nil {
			signals[rule] = map[string]csSignal{}
		}
		if prev, ok := signals[rule][member]; ok && prev.v == csGone {
			return
		}
		signals[rule][member] = s
	}
	for rule, in := range m.incidents {
		for member := range in.members() {
			parts := strings.SplitN(member, "/", 3)
			if on, _ := st.admitted(parts[1]); !on || parts[0] != csAccount {
				add(rule, member, csSignal{v: csGone, admin: true})
			}
		}
	}
	if listed != nil {
		truth := w.truth(listed, now)
		ids := map[copyID]bool{}
		for id := range m.listings {
			ids[id] = true
		}
		for id := range truth {
			ids[id] = true
		}
		for id := range ids {
			rule, member := copyRule(id), copyMember(id)
			on, n := st.admitted(id.App)
			in := m.incidents[rule]
			firing := in != nil && !in.quiet && in.firing[member]
			tr := truth[id]
			switch v := m.verdict(id, tr, w, listed, firing, n, now); v {
			case csGone:
				delete(m.listings, id)
				if in != nil && in.members()[member] {
					add(rule, member, csSignal{v: csGone})
				}
				continue
			case csFiring, csNotFiring:
				if on {
					add(rule, member, csSignal{v: v})
				}
			}
			if len(tr.listers) == 1 {
				h := tr.listers[0]
				l := copyListing{ID: id, Hub: h.label, Incarnation: h.hb.readings[id].Incarnation}
				if h.hb.sampled != nil {
					l.SampledAt = *h.hb.sampled
				}
				m.listings[id] = l
			}
		}
	}
	flaps := func(k alertKey) bool {
		n := 0
		for _, at := range m.fires[k] {
			if !at.Before(now.Add(-alertFlapWindow)) {
				n++
			}
		}
		return n+1 >= alertFlapFires
	}
	for rule, sigs := range signals {
		in := m.incidents[rule]
		if in == nil {
			in = &csIncident{firing: map[string]bool{}, kept: map[string]bool{}}
			for member, s := range sigs {
				if s.v == csFiring {
					in.firing[member] = true
					k := alertKey{alertScopeFleet, rule, member}
					in.flapping = in.flapping || flaps(k)
					m.fires[k] = append(m.fires[k], now)
				}
			}
			if len(in.firing) > 0 {
				m.incidents[rule] = in
			}
			continue
		}
		firingNow := map[string]bool{}
		if !in.quiet {
			firingNow = maps.Clone(in.firing)
		}
		kept := maps.Clone(in.members())
		admin := false
		for member, s := range sigs {
			switch s.v {
			case csGone:
				admin = admin || (s.admin && in.members()[member])
				delete(firingNow, member)
				delete(kept, member)
			case csFiring:
				if !firingNow[member] {
					firingNow[member] = true
					k := alertKey{alertScopeFleet, rule, member}
					in.flapping = in.flapping || flaps(k)
					m.fires[k] = append(m.fires[k], now)
				}
			case csNotFiring:
				delete(firingNow, member)
			}
		}
		switch {
		case len(firingNow) > 0:
			in.firing, in.kept, in.quiet = firingNow, map[string]bool{}, false
		case in.flapping && admin && len(kept) == 0:
			adminCloses++
			delete(m.incidents, rule)
		case in.flapping:
			if !in.quiet {
				in.quiet, in.quietSince = true, now
			}
			in.firing, in.kept = map[string]bool{}, kept
			if !now.Before(in.quietSince.Add(alertFlapHold)) {
				delete(m.incidents, rule)
			}
		default:
			delete(m.incidents, rule)
		}
	}
	// A quiet incident with no signal this pass still closes after its
	// hour.
	for rule, in := range m.incidents {
		if _, stepped := signals[rule]; !stepped && in.quiet && !now.Before(in.quietSince.Add(alertFlapHold)) {
			delete(m.incidents, rule)
		}
	}
	for k, ats := range m.fires {
		m.fires[k] = slices.DeleteFunc(ats, func(at time.Time) bool { return at.Before(now.Add(-alertFlapWindow)) })
	}
	return adminCloses
}

func (in *csIncident) members() map[string]bool {
	if in.quiet {
		return in.kept
	}
	return in.firing
}

// ---- the run -------------------------------------------------------------------

// csStats counts what the runs exercised, so a world that stopped making
// some case fails rather than passing on nothing.
type csStats struct {
	joins, runningExits, goneExits, refusalExits, quietPasses, adminCloses, multiHubKept, restartKept, undatedListings int
}

func TestCopyUnhealthyInvariantSimulation(t *testing.T) {
	seeds := 500
	if testing.Short() {
		seeds = 50
	}
	var stats csStats
	for seed := int64(1); seed <= int64(seeds); seed++ {
		csRun(t, seed, 400, &stats)
		if t.Failed() {
			t.Fatalf("seed %d failed", seed)
		}
	}
	t.Logf("exercised: %+v", stats)
	for what, n := range map[string]int{"joins": stats.joins, "running exits": stats.runningExits, "gone exits": stats.goneExits,
		"refusal exits": stats.refusalExits, "quiet passes": stats.quietPasses, "admin closes": stats.adminCloses,
		"multi-hub members kept": stats.multiHubKept, "members kept under N": stats.restartKept, "undated listings": stats.undatedListings} {
		if n == 0 {
			t.Errorf("no %s in %d seeds: the world no longer makes the case", what, seeds)
		}
	}
	t.Run("witnesses", csWitnesses)
}

func csRun(t *testing.T, seed int64, passes int, stats *csStats) {
	t0 := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	w := newCsWorld(seed, t0)
	e := newCsEngine()
	m := &csModel{listings: map[copyID]copyListing{}, incidents: map[string]*csIncident{}, fires: map[alertKey][]time.Time{}}
	// sighted is, per copy, the hub that last was its only fresh lister and
	// that heartbeat's sample time (zero: none written), kept from the
	// ground truth alone, for csSafety's gone check.
	sighted := map[copyID]csSighting{}
	for p := 1; p <= passes; p++ {
		now := t0.Add(time.Duration(p) * 5 * time.Minute)
		listed, decoded := w.step(now)
		st := w.settings()
		before := map[string][]string{}
		for _, in := range e.open {
			before[in.Rule] = in.firingMembers()
		}
		e.pass(t, listed, decoded, st, now)
		stats.adminCloses += m.step(w, listed, st, now)
		where := fmt.Sprintf("seed %d pass %d", seed, p)
		csCompare(t, where, e, m)
		csSafety(t, where, w, e, m, listed, st, before, sighted, now, stats)
		if listed != nil {
			for id, tr := range w.truth(listed, now) {
				if len(tr.listers) == 1 {
					h := tr.listers[0]
					var at time.Time
					if h.hb.sampled != nil {
						at = *h.hb.sampled
					}
					sighted[id] = csSighting{hub: h.label, sampled: at}
				}
			}
		}
		for _, l := range e.listings {
			if l.SampledAt.IsZero() {
				stats.undatedListings++
			}
		}
		if t.Failed() {
			return
		}
		if w.rnd.Intn(50) == 0 {
			e.restart(t)
		}
	}
}

// csCompare checks the firing and retained members against the model's.
func csCompare(t *testing.T, where string, e *csEngine, m *csModel) {
	t.Helper()
	rules := map[string]bool{}
	for _, in := range e.open {
		rules[in.Rule] = true
	}
	for rule := range m.incidents {
		rules[rule] = true
	}
	for rule := range rules {
		in, open := e.incident(rule)
		mi, mopen := m.incidents[rule]
		if open != mopen {
			t.Errorf("%s: %s open %v, model %v (members %v)", where, rule, open, mopen, in.Members)
			continue
		}
		if !open {
			continue
		}
		got := slices.Sorted(slices.Values(in.firingMembers()))
		want := slices.Sorted(maps.Keys(mi.firing))
		if !mi.quiet && !slices.Equal(got, want) || mi.quiet && len(got) > 0 {
			t.Errorf("%s: %s firing %v, model %v (quiet %v)", where, rule, got, want, mi.quiet)
		}
		if in.quiet() != mi.quiet {
			t.Errorf("%s: %s quiet %v, model %v", where, rule, in.quiet(), mi.quiet)
		}
		if mi.quiet {
			if kept, wantKept := slices.Sorted(slices.Values(in.Members)), slices.Sorted(maps.Keys(mi.kept)); !slices.Equal(kept, wantKept) {
				t.Errorf("%s: %s retained %v, model %v", where, rule, kept, wantKept)
			}
		}
	}
	if len(e.listings) != len(m.listings) {
		t.Errorf("%s: %d listings, model %d", where, len(e.listings), len(m.listings))
	}
	for id, l := range m.listings {
		got, ok := e.listings[id]
		if !ok || got.Hub != l.Hub || got.Incarnation != l.Incarnation || !got.SampledAt.Equal(l.SampledAt) {
			t.Errorf("%s: listing %v = %+v (%v), model %+v", where, id, got, ok, l)
		}
	}
}

// csSafety checks the invariant from the ground truth: how a copy enters
// and leaves the firing members, what a quiet incident retains, and that a
// reading past N always fires.
// csSighting is the last time exactly one fresh heartbeat listed a copy:
// its hub, and that heartbeat's sample time (zero: none).
type csSighting struct {
	hub     string
	sampled time.Time
}

// csGoneByTruth is whether the ground truth lets copy id go this pass: no
// fresh heartbeat lists it, and the hub that last listed it alone (seen,
// from before the pass) has left the root listing, or wrote a heartbeat
// that is read, fresh and complete, sampled strictly after a known
// sighting time, and does not list it.
func csGoneByTruth(w *csWorld, id copyID, tr csTruth, seen csSighting, ok bool, listed map[string]bool, now time.Time) bool {
	if listed == nil || len(tr.listers) > 0 || !ok {
		return false
	}
	if !listed[seen.hub] {
		return true
	}
	for _, h := range w.hubs {
		if h.label != seen.hub {
			continue
		}
		b := h.hb
		return b != nil && !w.unread[h.label] && now.Sub(b.box.GeneratedAt) <= 15*time.Minute && b.complete &&
			b.sampled != nil && !seen.sampled.IsZero() && b.sampled.After(seen.sampled) && !listsIt(b, id)
	}
	return false
}

func listsIt(b *csBeat, id copyID) bool {
	_, ok := b.readings[id]
	return ok
}

func csSafety(t *testing.T, where string, w *csWorld, e *csEngine, m *csModel, listed map[string]bool, st csSettings, before map[string][]string, sighted map[copyID]csSighting, now time.Time, stats *csStats) {
	t.Helper()
	var truth map[copyID]csTruth
	if listed != nil {
		truth = w.truth(listed, now)
	}
	byMember := map[[2]string]copyID{}
	for _, c := range w.copies {
		byMember[[2]string{copyRule(c.id), copyMember(c.id)}] = c.id
	}
	after := map[string][]string{}
	for _, in := range e.open {
		after[in.Rule] = in.firingMembers()
		if in.quiet() {
			stats.quietPasses++
			for _, member := range in.Members {
				id := byMember[[2]string{in.Rule, member}]
				if on, _ := st.admitted(id.App); !on {
					t.Errorf("%s: %s retains %s, whose app is not admitted", where, in.Rule, member)
				}
			}
		}
	}
	for rule, members := range after {
		for _, member := range members {
			if slices.Contains(before[rule], member) {
				continue
			}
			id := byMember[[2]string{rule, member}]
			tr := truth[id]
			on, n := st.admitted(id.App)
			if !on || tr.reading == nil || !csPastN(tr.reading, n) {
				t.Errorf("%s: %s joined %s without a reading past N from one fresh complete hub (on %v, reading %+v)", where, member, rule, on, tr.reading)
			}
			stats.joins++
		}
	}
	for rule, members := range before {
		for _, member := range members {
			if slices.Contains(after[rule], member) {
				continue
			}
			id := byMember[[2]string{rule, member}]
			tr := truth[id]
			on, _ := st.admitted(id.App)
			running := tr.reading != nil && tr.reading.State == "running" && tr.reading.Healthy
			seen, ok := sighted[id]
			gone := csGoneByTruth(w, id, tr, seen, ok, listed, now)
			if on && !running && !gone {
				t.Errorf("%s: %s left %s with no running reading, no gone and no refusal (reading %+v, listers %d)", where, member, rule, tr.reading, len(tr.listers))
			}
			switch {
			case !on:
				stats.refusalExits++
			case running:
				stats.runningExits++
			default:
				stats.goneExits++
			}
		}
	}
	for rule, members := range after {
		for _, member := range members {
			if !slices.Contains(before[rule], member) {
				continue
			}
			tr := truth[byMember[[2]string{rule, member}]]
			_, n := st.admitted(byMember[[2]string{rule, member}].App)
			switch {
			case len(tr.listers) > 1:
				stats.multiHubKept++
			case tr.reading != nil && tr.reading.State != "running" && !csPastN(tr.reading, n):
				stats.restartKept++
			}
		}
	}
	for id, tr := range truth {
		on, n := st.admitted(id.App)
		if on && tr.reading != nil && csPastN(tr.reading, n) && !slices.Contains(after[copyRule(id)], copyMember(id)) {
			t.Errorf("%s: %v reads %s for %ds, past %v, and is not firing", where, id, tr.reading.State, tr.reading.NotRunningFor, n)
		}
	}
}

// csWitnesses are the deterministic cases, through the same engine.
func csWitnesses(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	on := 5.0
	st := csSettings{scope: map[string]alertRuleSetting{copyUnhealthyKind: {Enabled: true, Threshold: &on}},
		live: map[[2]string]bool{{csAccount, "shop"}: true, {csAccount, "blog"}: true}}
	cp := func(app, state string, nrf time.Duration) replicas.Copy {
		return replicas.Copy{Host: app + ".example.com", Account: csAccount, App: app, Fleet: "r10r", Box: "b1",
			Incarnation: "inc-1", State: state, Healthy: state == "running", NotRunningFor: int64(nrf / time.Second)}
	}
	beat := func(at time.Time, copies ...replicas.Copy) status.Box {
		return heartbeat("hub-a", at, &at, true, copies...)
	}
	listed := map[string]bool{"hub-a": true}
	rule := copyUnhealthyKind + "@r10r/b1"
	firing := func(e *csEngine) []string {
		in, _ := e.incident(rule)
		return slices.Sorted(slices.Values(in.firingMembers()))
	}
	member := func(app string) string { return csAccount + "/" + app + "/" + app + ".example.com" }

	t.Run("one of two recovers", func(t *testing.T) {
		e := newCsEngine()
		e.pass(t, listed, []status.Box{beat(now, cp("shop", "down", 10*time.Minute), cp("blog", "down", 10*time.Minute))}, st, now)
		if got := firing(e); !slices.Equal(got, []string{member("blog"), member("shop")}) {
			t.Fatalf("firing = %v", got)
		}
		at := now.Add(5 * time.Minute)
		e.pass(t, listed, []status.Box{beat(at, cp("shop", "running", 0), cp("blog", "down", 15*time.Minute))}, st, at)
		if got := firing(e); !slices.Equal(got, []string{member("blog")}) {
			t.Fatalf("firing after shop ran = %v, want blog alone", got)
		}
	})
	t.Run("starting at 14 minutes", func(t *testing.T) {
		e := newCsEngine()
		e.pass(t, listed, []status.Box{beat(now, cp("shop", "starting", 14*time.Minute))}, st, now)
		if got := firing(e); len(got) != 0 {
			t.Fatalf("firing = %v for a starting copy", got)
		}
	})
	t.Run("first heartbeat after the cap", func(t *testing.T) {
		e := newCsEngine()
		e.pass(t, listed, []status.Box{beat(now, cp("shop", "failed", 15*time.Minute+30*time.Second))}, st, now)
		if got := firing(e); !slices.Equal(got, []string{member("shop")}) {
			t.Fatalf("firing = %v after the 15-minute cap", got)
		}
	})
	t.Run("repeated cached reading under N", func(t *testing.T) {
		e := newCsEngine()
		b := beat(now, cp("shop", "down", 2*time.Minute))
		for i := range 3 {
			at := now.Add(time.Duration(i) * 5 * time.Minute)
			e.pass(t, listed, []status.Box{b}, st, at)
			if got := firing(e); len(got) != 0 {
				t.Fatalf("pass %d: firing = %v from a cached reading under N", i, got)
			}
		}
	})
}
