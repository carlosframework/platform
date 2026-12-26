// `carlos system ha-readiness` (HA conversion and moves design §5.1, #2161):
// for every instance, whether it could convert to HA, or every reason it
// can't. It changes nothing: the records say what they can
// (provision.HABlockers), each instance's own box says the rest in its
// private report (status.HAReadinessRow), and this joins the two. Missing,
// old or misplaced evidence is "unknown", never "ready".
//
// GATE: apiSystemRoller, the status door's.
package console

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// The states, on the wire.
const (
	haStateReady   = "ready"
	haStateOn      = "on"      // already HA
	haStateBlocked = "blocked" // something HA doesn't support today
	haStateWaiting = "waiting" // only things that end on their own
	haStateUnknown = "unknown" // no current word from its box
	haStateOther   = "other"   // a static site or a service: nothing to convert
)

// The reasons only a box gives; the rest are provision's and hostfiles'.
const (
	haReasonReplication = "replication" // batched or daily
	haReasonFlat        = "flat"        // the layout pass moves it to nested first
	haReasonLayout      = "layout"
)

// haEvidenceAge is how old a box's check may be. A box checks each instance
// every 6 hours, so a day is several missed.
const haEvidenceAge = 24 * time.Hour

// systemHAReadinessView is the door's answer. Complete is false when a
// record, a box's report or an app's sidecars could not be read, so a count
// may be short; Unreadable counts the records that would not come back or
// did not parse.
type systemHAReadinessView struct {
	Complete   bool                `json:"complete"`
	Unreadable int                 `json:"unreadable"`
	Regions    []haReadinessRegion `json:"regions"`
	Instances  []haReadinessItem   `json:"instances"`
}

type haReadinessRegion struct {
	Region  string `json:"region"`
	Name    string `json:"name"`
	Ready   int    `json:"ready"`
	On      int    `json:"on"`
	Blocked int    `json:"blocked"`
	Waiting int    `json:"waiting"`
	Unknown int    `json:"unknown"`
	Other   int    `json:"other"`
}

type haReadinessItem struct {
	Account string `json:"account"`
	Region  string `json:"region"`
	State   string `json:"state"`
	// Files and Bytes are what a restore would keep, and CheckedAt when its
	// box last looked: all absent without a current check.
	Files     int64               `json:"files,omitempty"`
	Bytes     int64               `json:"bytes,omitempty"`
	CheckedAt *time.Time          `json:"checked_at,omitempty"`
	Reasons   []haReadinessReason `json:"reasons"`
	// Untrusted is what the app's owner chose.
	Untrusted struct {
		App  string `json:"app"`
		Host string `json:"host"`
	} `json:"untrusted"`
}

type haReadinessReason struct {
	Reason string `json:"reason"`
	// Wait is set when it ends on its own: ask again later.
	Wait bool `json:"wait,omitempty"`
	// Count is how many files or folders, for a reason about files, and
	// Untrusted.Examples up to three of their names.
	Count     int64                 `json:"count,omitempty"`
	Untrusted *haReadinessUntrusted `json:"untrusted,omitempty"`
}

type haReadinessUntrusted struct {
	Examples []string `json:"examples"`
}

// haAppFacts is what an instance's app adds: an ordinary sidecar, which has
// its own record and database and would be left behind, that its sidecars
// could not be read, or that one of the platform's box reports could not: it
// may be of a box that holds the instance. SharedHost is that another live
// record names the same host: HA forwards to neither, and what a box says
// about the host is about one of them at most.
type haAppFacts struct {
	Sidecar, SidecarsUnread, BoxesUnread, SharedHost bool
}

// haEvidence is what one box of the platform's says about one instance it
// names, in a report written at At. The caller passes the boxes of the
// instance's own region and those in no region it knows. One that is not
// Current (silent, or in no known region) gives no reasons, and keeps the
// instance from being ready.
type haEvidence struct {
	At      time.Time
	Current bool
	Layout  *status.RowLayout
	Files   *status.HAReadinessRow
}

// haReadinessOf judges one live instance record. Every reason found is
// listed whatever the state: blocked, then waiting, then unknown, then
// ready.
func haReadinessOf(rec provision.Record, app haAppFacts, ev []haEvidence, now time.Time) haReadinessItem {
	it := haReadinessItem{Account: rec.Account, Reasons: []haReadinessReason{}}
	it.Untrusted.App, it.Untrusted.Host = rec.App, rec.Host
	switch {
	case rec.KindOrDefault() != "instance":
		it.State = haStateOther
		return it
	case rec.HA:
		it.State = haStateOn
		return it
	}
	add := func(r haReadinessReason) {
		for i, have := range it.Reasons {
			if have.Reason == r.Reason {
				// Two boxes hold two copies: the fuller loss stands for both.
				if r.Count > have.Count {
					it.Reasons[i] = r
				}
				return
			}
		}
		it.Reasons = append(it.Reasons, r)
	}
	for _, b := range provision.HABlockers(rec) {
		add(haReadinessReason{Reason: b.Reason, Wait: b.Wait})
	}
	if app.Sidecar {
		add(haReadinessReason{Reason: provision.HASidecar})
	}
	if app.SharedHost {
		add(haReadinessReason{Reason: provision.HAInvalid})
		ev = nil
	}
	// What was written before this copy of the instance began is about
	// another one.
	since := provision.CopySince(rec)
	if rec.CreatedAt.After(since) {
		since = rec.CreatedAt
	}
	checked, proven := false, !app.SidecarsUnread && !app.BoxesUnread
	for _, e := range ev {
		if e.At.Before(since) {
			continue
		}
		checked = true
		if !e.Current || !haAddEvidence(&it, e, since, now, add) {
			proven = false
		}
	}
	proven = proven && checked
	slices.SortFunc(it.Reasons, func(a, b haReadinessReason) int { return strings.Compare(a.Reason, b.Reason) })
	switch {
	case slices.ContainsFunc(it.Reasons, func(r haReadinessReason) bool { return !r.Wait }):
		it.State = haStateBlocked
	case len(it.Reasons) > 0:
		it.State = haStateWaiting
	case !proven:
		it.State = haStateUnknown
	default:
		it.State = haStateReady
	}
	return it
}

// haAddEvidence adds what one box says to it, and reports whether the box
// has looked at everything it should have.
func haAddEvidence(it *haReadinessItem, e haEvidence, since, now time.Time, add func(haReadinessReason)) bool {
	proven := true
	switch {
	case e.Layout == nil:
		proven = false
	case e.Layout.Layout == "nested":
	case e.Layout.Layout == "flat":
		add(haReadinessReason{Reason: haReasonFlat, Wait: true})
	default:
		add(haReadinessReason{Reason: haReasonLayout})
	}
	f := e.Files
	if f == nil || f.CheckedAt.Before(since) || f.CheckedAt.After(now.Add(time.Minute)) || now.Sub(f.CheckedAt) > haEvidenceAge {
		return false
	}
	switch f.Replication {
	case registry.ReplicationDefault, registry.ReplicationStream:
	default:
		add(haReadinessReason{Reason: haReasonReplication})
	}
	if f.Error != "" { // the class is the route's, whatever became of the walk
		return false
	}
	for _, l := range f.Losses {
		r := haReadinessReason{Reason: l.Reason, Count: l.Count}
		if len(l.Examples) > 0 {
			r.Untrusted = &haReadinessUntrusted{Examples: l.Examples}
		}
		add(r)
	}
	if it.CheckedAt == nil || f.CheckedAt.Before(*it.CheckedAt) {
		at := f.CheckedAt.UTC()
		it.Files, it.Bytes, it.CheckedAt = f.Files, f.Bytes, &at
	}
	return proven
}

func (s *Server) handleAPISystemHAReadiness(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	v, err := s.systemHAReadiness(r.Context(), time.Now())
	if err != nil {
		log.Printf("console: api system ha-readiness: %v", err)
		jsonError(w, http.StatusBadGateway, haReadinessCopy["read.err"])
		return
	}
	if want := strings.TrimSpace(r.URL.Query().Get("region")); want != "" {
		if !v.keepRegion(want) {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf(haReadinessCopy["region.err"], want, strings.Join(v.regionCodes(), ", ")))
			return
		}
	}
	writeJSON(w, http.StatusOK, v)
}

func (v *systemHAReadinessView) regionCodes() []string {
	var out []string
	for _, g := range v.Regions {
		out = append(out, g.Region)
	}
	return out
}

// keepRegion narrows v to the region want names, by code or by label, and
// reports whether there is one.
func (v *systemHAReadinessView) keepRegion(want string) bool {
	i := slices.IndexFunc(v.Regions, func(g haReadinessRegion) bool {
		return strings.EqualFold(g.Region, want) || strings.EqualFold(g.Name, want)
	})
	if i < 0 {
		return false
	}
	code := v.Regions[i].Region
	v.Regions = v.Regions[i : i+1]
	v.Instances = slices.DeleteFunc(v.Instances, func(it haReadinessItem) bool { return it.Region != code })
	return true
}

// systemHAReadiness reads every record, box report and app's sidecars, and
// judges each instance.
func (s *Server) systemHAReadiness(ctx context.Context, now time.Time) (systemHAReadinessView, error) {
	v := systemHAReadinessView{Regions: []haReadinessRegion{}, Instances: []haReadinessItem{}}
	src, _ := s.recordWalkStore(ctx, s.cfg.Releases)
	recs, complete, unreadable, cov, err := provision.ListAllRecordsSelected(ctx, src, provision.JudgeFrom(ctx), false, nil, nil)
	if err != nil {
		return v, fmt.Errorf("records: %w", err)
	}
	// The platform's own boxes: a customer fleet's report could name any
	// host, so it is never read.
	boxes, boxesComplete, err := s.loadBoxes(ctx, s.cfg.Releases, "")
	if err != nil {
		return v, fmt.Errorf("box reports: %w", err)
	}
	v.Unreadable = len(unreadable) + cov.Unread
	v.Complete = complete && boxesComplete && len(unreadable) == 0

	recs = slices.DeleteFunc(recs, func(r provision.Record) bool { return r.Retired })
	apps, sidecarsRead := s.haSidecarFacts(ctx, recs)
	v.Complete = v.Complete && sidecarsRead
	evidence := s.haBoxEvidence(boxes, now)

	home, names := s.regionHome(), s.regionNames()
	regions := map[string]*haReadinessRegion{}
	named := map[string]int{}
	for _, rec := range recs {
		named[rec.Host]++
	}
	for _, rec := range recs {
		label := regionlabel.ForCode(rec.Region, home, names)
		facts := apps[AppRef{Sqid: rec.Account, App: rec.App}]
		facts.BoxesUnread, facts.SharedHost = !boxesComplete, named[rec.Host] > 1
		ev := slices.Concat(evidence[haPlace{label.Code, rec.Host}], evidence[haPlace{"", rec.Host}])
		it := haReadinessOf(rec, facts, ev, now)
		it.Region = label.Code
		v.Instances = append(v.Instances, it)
		g := regions[label.Code]
		if g == nil {
			g = &haReadinessRegion{Region: label.Code, Name: label.Text}
			regions[label.Code] = g
		}
		g.count(it.State)
	}
	for _, g := range regions {
		v.Regions = append(v.Regions, *g)
	}
	// The home first, then by code; a region's instances by host.
	rank := func(code string) string {
		if code == home {
			return ""
		}
		return code
	}
	slices.SortFunc(v.Regions, func(a, b haReadinessRegion) int { return strings.Compare(rank(a.Region), rank(b.Region)) })
	slices.SortFunc(v.Instances, func(a, b haReadinessItem) int {
		return cmp.Or(strings.Compare(rank(a.Region), rank(b.Region)), strings.Compare(a.Untrusted.Host, b.Untrusted.Host))
	})
	return v, nil
}

func (g *haReadinessRegion) count(state string) {
	switch state {
	case haStateReady:
		g.Ready++
	case haStateOn:
		g.On++
	case haStateBlocked:
		g.Blocked++
	case haStateWaiting:
		g.Waiting++
	case haStateUnknown:
		g.Unknown++
	default:
		g.Other++
	}
}

// haPlace is a box's region, as regionlabel.Label.Code has it ("" for a box
// this console can't place), and a host the box names.
type haPlace struct{ region, host string }

// haBoxEvidence is what each of the platform's boxes says about each instance
// it names, by the box's own region.
func (s *Server) haBoxEvidence(boxes []status.Box, now time.Time) map[haPlace][]haEvidence {
	home, names := s.regionHome(), s.regionNames()
	out := map[haPlace][]haEvidence{}
	for _, b := range boxes {
		if b.Metrics == nil {
			continue
		}
		region := ""
		code, known := names.BoxPlacement(b.Label)
		if known {
			region = regionlabel.ForCode(code, home, names).Code
		}
		current := known && !status.BoxStale(b, now, status.SnapshotPeriod)
		// A box names an instance in its layout, or, without one, as a route
		// it has started: then it holds the instance and proves nothing.
		held := map[string]haEvidence{}
		for host := range b.Metrics.RouteServing {
			held[host] = haEvidence{}
		}
		if b.Metrics.Layout != nil {
			for host, row := range b.Metrics.Layout.Rows {
				held[host] = haEvidence{Layout: &row}
			}
		}
		for host, e := range held {
			e.At, e.Current = b.GeneratedAt, current
			if f, ok := b.Metrics.HAReadiness[host]; ok {
				e.Files = &f
			}
			at := haPlace{region, host}
			out[at] = append(out[at], e)
		}
	}
	return out
}

// haSidecarFacts reads the sidecars of every app with an ordinary instance.
// ok is false when one app's could not be read.
func (s *Server) haSidecarFacts(ctx context.Context, recs []provision.Record) (facts map[AppRef]haAppFacts, ok bool) {
	facts = map[AppRef]haAppFacts{}
	for _, rec := range recs {
		if rec.KindOrDefault() == "instance" && !rec.HA {
			facts[AppRef{Sqid: rec.Account, App: rec.App}] = haAppFacts{}
		}
	}
	refs := make([]AppRef, 0, len(facts))
	for ref := range facts {
		refs = append(refs, ref)
	}
	got := make([]haAppFacts, len(refs))
	forEachLimit(len(refs), readConcurrency, func(i int) {
		sidecars, err := provision.ListSidecarRecordsStrict(ctx, s.cfg.Releases, refs[i].Sqid, refs[i].App)
		if err != nil {
			log.Printf("console: api system ha-readiness: sidecars of %s/%s: %v", refs[i].Sqid, refs[i].App, err)
			got[i].SidecarsUnread = true
			return
		}
		got[i].Sidecar = slices.ContainsFunc(sidecars, func(r provision.SidecarRecord) bool { return !r.HA })
	})
	ok = true
	for i, ref := range refs {
		facts[ref] = got[i]
		ok = ok && !got[i].SidecarsUnread
	}
	return facts, ok
}

// haReadinessCopy is the door's own words.
var haReadinessCopy = map[string]string{
	"read.err":   "Could not read the instances or the box reports. Try again.",
	"region.err": "There is no region %s. Choose from: %s.",
}
