package console

// Instances on other boxes (docs/superpowers/notes/console-remote-instances.md).
//
// The app pages used to draw every instance row from the console box's own
// registry, so an instance whose route lives on another box (a region move,
// an instance created in another region) was invisible: "No instances yet",
// no metrics, a 404 on its page. The account's bucket instance records are
// the region-neutral list, and every box's status report says what it serves.
// This file joins the two into extra RouteView rows for Assemble.
//
// Two reads, neither of them new polling:
//
//   - Records come from the change-index record view's latest Complete
//     snapshot when the console has one armed (zero requests), else from the
//     bucket, which is the read the Logs and Settings tabs already make.
//   - Box reports (status/boxes/*.json) come from one console-wide read held
//     for boxReportTTL. Boxes rewrite them every status.SnapshotPeriod (five
//     minutes), so a minute's cache loses nothing.
//
// The tenant boundary is the record: a remote row exists only for a host
// that a record under apps/<this account>/<this app>/ names. The box maps
// are keyed by host and carry no tenant, so they are joined only for those
// hosts, and a box whose rollout report names another tenant for the host
// is not joined at all (the R18 rule boxJoin.rollout applies).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// boxReportTTL is how long a page view's read of the box reports serves
// every later page view. boxReportFailTTL is the shorter hold for a read
// that failed, so a bucket hiccup costs the pages a few seconds of
// "can't tell" rather than a minute, without every view retrying at once.
const (
	boxReportTTL     = 60 * time.Second
	boxReportFailTTL = 10 * time.Second
)

// boxReportCache is the console-wide read of status/boxes/. One load at a
// time, so a burst of page views costs one read; mu guards the fields and
// is never held across a load, and loading is closed when the running load
// is published.
type boxReportCache struct {
	mu       sync.Mutex
	at       time.Time // when the held read FINISHED
	valid    bool
	failed   bool // the held read failed or was incomplete: boxReportFailTTL
	boxes    []status.Box
	complete bool
	// gen counts invalidations: a load that began before one publishes its
	// result to its own caller but does not hold it for later views.
	gen     uint64
	loading chan struct{}
	// now is the cache's clock; nil is time.Now. Tests set it.
	now func() time.Time
	// records holds the page views' reads of each app's instance records
	// (pageRecords), for boxReportTTL each, so a page view within the
	// minute reads no record, slot or listing. invalidate drops them all.
	records map[pageRecordsKey]heldRecords
}

// pageRecordsKey names one held record read: an app, and whether its
// reads were judged against the lifetime slots.
type pageRecordsKey struct {
	acct, app string
	judged    bool
}

type heldRecords struct {
	recs []provision.Record
	// whole is false when a record in the listing would not read.
	whole bool
	at    time.Time
}

// heldRecordsMax bounds the held record reads; past it, expired ones go.
const heldRecordsMax = 4096

func (c *boxReportCache) heldRecords(k pageRecordsKey) (heldRecords, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.records[k]
	if !ok || c.clock().Sub(h.at) >= boxReportTTL {
		return heldRecords{}, false
	}
	return h, true
}

// holdRecords holds a record read that began at generation gen, unless an
// invalidation came since.
func (c *boxReportCache) holdRecords(gen uint64, k pageRecordsKey, recs []provision.Record, whole bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	now := c.clock()
	if c.records == nil {
		c.records = map[pageRecordsKey]heldRecords{}
	}
	if len(c.records) >= heldRecordsMax {
		for old, h := range c.records {
			if now.Sub(h.at) >= boxReportTTL {
				delete(c.records, old)
			}
		}
	}
	c.records[k] = heldRecords{recs: recs, whole: whole, at: now}
}

func (c *boxReportCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

func (c *boxReportCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// invalidate drops the held read, so the next page view reads afresh. Every
// console path that deletes a record calls it (noteRecordDeletion): a held
// read may still name the deleted record's tenant for its host.
func (c *boxReportCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.valid = false
	c.records = nil
	c.gen++
}

// pageBoxReports returns every box's report, from the cache when it is
// young enough, and whether the read saw every box (status.LoadBoxesComplete).
//
// A read is held for boxReportTTL, or boxReportFailTTL when it failed or
// skipped a box (complete false: a partial read must not stand for a
// minute), timed from when the load finished, so a load that ran to its
// timeout is not published already expired. The load runs on its own
// bounded context, detached from the request's, so one closed browser tab
// cannot fail the read for the views behind it. A view that arrives while a
// load runs waits for it, and stops waiting when its own request ends: it
// then gets whatever the cache held before, reported incomplete. The
// snapshots are shared and must not be changed.
func (s *Server) pageBoxReports(ctx context.Context) ([]status.Box, bool) {
	if s.cfg.Releases == nil {
		return nil, false
	}
	c := &s.boxReports
	for {
		c.mu.Lock()
		ttl := boxReportTTL
		if c.failed {
			ttl = boxReportFailTTL
		}
		if c.valid && c.clock().Sub(c.at) < ttl {
			boxes, complete := c.boxes, c.complete
			c.mu.Unlock()
			return boxes, complete
		}
		if wait := c.loading; wait != nil {
			held := c.boxes
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return held, false
			}
		}
		done := make(chan struct{})
		c.loading = done
		gen := c.gen
		c.mu.Unlock()

		// A read of the platform's boxes this request has already finished
		// (the instance list's rollout join, loadBoxes) is the read this
		// load would make, so it is held instead, timed from when it
		// finished, but only when it began at this generation: a read that
		// began before an invalidation is what the invalidation discards.
		// Otherwise the load is the cache's own.
		var (
			boxes    []status.Box
			complete bool
			err      error
			at       time.Time
		)
		if l, ok := memoFinished[loadedBoxes](ctx, boxesMemoKey("")); ok && l.gen == gen {
			boxes, complete, at = l.boxes[:len(l.boxes):len(l.boxes)], l.complete, c.clock().Add(-time.Since(l.at))
		} else {
			loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), instanceStoreTimeout)
			boxes, complete, err = loadBoxesConcurrently(loadCtx, s.cfg.Releases)
			cancel()
			if err != nil {
				log.Printf("console: box reports for the app pages: %v", err)
				boxes, complete = nil, false
			}
			at = c.clock()
		}
		c.mu.Lock()
		c.at, c.valid, c.failed, c.boxes, c.complete = at, c.gen == gen, err != nil || !complete, boxes, complete
		c.loading = nil
		close(done)
		c.mu.Unlock()
		return boxes, complete
	}
}

// hostReport is one fresh box's word about one host it serves.
type hostReport struct {
	box string
	at  time.Time // the report's generation
	// version is the box's registry Version for the host (RouteVersions),
	// the same column a local row's Version reads.
	version string
	// serving is the build the box says it last started for the host
	// (RouteServing): what runs, where version is what is installed.
	serving string
	dbBytes *int64
	// reading is the host's own DNS and certificate reading (an Aliases
	// entry whose Route is the host itself), nil when the box has none.
	reading *status.AliasReading
	// aliases are the custom domains this box routes to the host.
	aliases []string
	// tenantKnown is whether the box's rollout report names the host's
	// account and app, the only identity a report can carry for a host;
	// awake, down and transient are that entry's process state.
	tenantKnown     bool
	account, app    string
	awake           bool
	down, transient bool
	// managed is the entry's word that the box's rollout manager manages
	// the host (status.HostRollout.Managed). False from a box that predates
	// the field, so a reader takes false as unknown, never as unmanaged.
	managed bool
}

// fleetReports is every fresh box's word about every host.
type fleetReports struct {
	byHost map[string][]hostReport
	// complete is whether every box's report was read. Only a complete read
	// can say "no box serves this host".
	complete bool
	// boxes counts the reports read. routes is every listed box's word,
	// from its last report, about which apps it runs routes of, managed or
	// not (status BoxMetrics.RouteChannels, #1634); silent is each listed
	// box whose last report cannot say (no Metrics, or a binary from before
	// RouteChannelsReported). A stale box counts by its last report too: it
	// may come back still running what it ran. Only running reads them.
	boxes  int
	routes []boxRoute
	silent []boxSeen
}

// boxSeen is one box's report: its label, when it was written, and
// whether the box has stopped reporting (status.BoxStale).
type boxSeen struct {
	box   string
	at    time.Time
	stale bool
}

// boxRoute is one box's report of one account/app/channel it runs a route
// of.
type boxRoute struct {
	boxSeen
	rc status.RouteChannel
}

// foldFleetReports folds box reports into per-host reports. Stale boxes are
// left out of the per-host reports under the fleet's one staleness rule
// (status.BoxStale), as every other box join does; the route-channel
// evidence (#1634) keeps every listed box's last report, stale or not.
// Only remoteFacts and remoteFactsFold call it.
func foldFleetReports(boxes []status.Box, complete bool, now time.Time) fleetReports {
	f := fleetReports{byHost: map[string][]hostReport{}, complete: complete, boxes: len(boxes)}
	for _, b := range boxes {
		m := b.Metrics
		stale := status.BoxStale(b, now, status.SnapshotPeriod)
		seen := boxSeen{box: b.Label, at: b.GeneratedAt, stale: stale}
		if m == nil || !m.RouteChannelsReported {
			f.silent = append(f.silent, seen)
		} else {
			for _, rc := range m.RouteChannels {
				f.routes = append(f.routes, boxRoute{boxSeen: seen, rc: rc})
			}
		}
		if m == nil || stale {
			continue
		}
		reps := map[string]*hostReport{}
		get := func(host string) *hostReport {
			r := reps[host]
			if r == nil {
				r = &hostReport{box: b.Label, at: b.GeneratedAt}
				reps[host] = r
			}
			return r
		}
		for host, v := range m.RouteVersions {
			get(host).version = v
		}
		for host, v := range m.RouteServing {
			get(host).serving = v
		}
		for host, n := range m.RouteDBBytes {
			get(host).dbBytes = &n
		}
		if m.Rollout != nil {
			for host, hr := range m.Rollout.Hosts {
				r := get(host)
				r.tenantKnown, r.account, r.app = hr.Account != "" && hr.App != "", hr.Account, hr.App
				r.awake = hr.Awake && !hr.Transient
				r.down = hr.Attempt == status.AttemptDown
				r.transient = hr.Transient
				r.managed = hr.Managed
			}
		}
		for name, reading := range m.Aliases {
			reading := reading
			if reading.Route == name {
				get(name).reading = &reading
				continue
			}
			if reading.Route != "" {
				r := get(reading.Route)
				r.aliases = append(r.aliases, name)
			}
		}
		for host, r := range reps {
			sort.Strings(r.aliases)
			f.byHost[host] = append(f.byHost[host], *r)
		}
	}
	return f
}

// appFacts is what the console may say about acct/app's instances on other
// boxes, from one read of the box reports. remoteFacts builds it, and every
// page, API answer and check that shows or decides anything about a remote
// host goes through it: nothing else folds or picks box reports for a
// remote host (TestRemoteFactsOneAccessor holds the package to that).
type appFacts struct {
	acct, app string
	reports   fleetReports
}

// remoteFacts is the one accessor for remote facts about acct/app.
func (s *Server) remoteFacts(ctx context.Context, acct, app string) appFacts {
	boxes, complete := s.pageBoxReports(ctx)
	return appFacts{acct: acct, app: app, reports: foldFleetReports(boxes, complete, time.Now())}
}

// remoteFactsFold is remoteFacts for many apps from one read and one fold:
// the pointer digests report asks it for every app it lists "no app on
// this console" (#1634), so the fleet is folded once per request, not once
// per app.
func (s *Server) remoteFactsFold(ctx context.Context) func(acct, app string) appFacts {
	boxes, complete := s.pageBoxReports(ctx)
	reports := foldFleetReports(boxes, complete, time.Now())
	return func(acct, app string) appFacts { return appFacts{acct: acct, app: app, reports: reports} }
}

// host is the one box report about rec's host that may be joined to it, or
// nil. Identity is the record plus a report entry naming the same account
// and app, generated after the record was created: a report naming another
// tenant may predate the host changing hands, one naming no tenant could be
// anyone's, and one generated before the record existed is about an earlier
// owner of the hostname. Anything else is unknown, and contributes nothing:
// not a version, a size, a domain, a state or a reading. Among the reports
// that qualify the freshest wins, then the lower box label, so the choice is
// stable; two boxes reporting one host is a move in flight.
func (f appFacts) host(rec provision.Record) *hostReport {
	if rec.Account != f.acct || rec.App != f.app {
		return nil
	}
	var best *hostReport
	for i := range f.reports.byHost[rec.Host] {
		r := &f.reports.byHost[rec.Host][i]
		if !r.tenantKnown || r.account != f.acct || r.app != f.app || !r.at.After(rec.CreatedAt) {
			continue
		}
		if best == nil || r.at.After(best.at) || (r.at.Equal(best.at) && r.box < best.box) {
			best = r
		}
	}
	return best
}

// complete is whether every box's report was read.
func (f appFacts) complete() bool { return f.reports.complete }

// appRunning is what the box reports say about acct/app's routes (#1634):
// how many reports were read and whether all were, each report naming a
// route of the app, and each report that cannot say which apps its box
// runs. A box that has stopped reporting counts by its last report, until
// the status listing drops it a day after (status.LoadBoxesComplete).
// Read-only evidence: it shows what the boxes said, never that nothing
// runs the app now, since a report is a snapshot.
type appRunning struct {
	complete bool
	boxes    int
	running  []boxRoute
	silent   []boxSeen
}

// running is appRunning for f's app, boxes in label order.
func (f appFacts) running() appRunning {
	r := f.reports
	out := appRunning{complete: r.complete, boxes: r.boxes}
	for _, br := range r.routes {
		if br.rc.Account == f.acct && br.rc.App == f.app {
			out.running = append(out.running, br)
		}
	}
	slices.SortFunc(out.running, func(a, b boxRoute) int {
		return cmp.Or(cmp.Compare(a.box, b.box), cmp.Compare(a.rc.Channel, b.rc.Channel))
	})
	out.silent = slices.SortedFunc(slices.Values(r.silent), func(a, b boxSeen) int { return cmp.Compare(a.box, b.box) })
	return out
}

// seen reports whether any fresh box report names host at all, whoever it
// says the host belongs to: a host some box serves is not "not minted
// anywhere", even when nothing about it can be joined.
func (f appFacts) seen(host string) bool { return len(f.reports.byHost[host]) > 0 }

// unrecorded is a host a fresh box report names as this app's (by its
// rollout entry) that no record names, and the box reporting it.
func (f appFacts) unrecorded(recorded map[string]bool) (host, box string, ok bool) {
	hosts := make([]string, 0, len(f.reports.byHost))
	for h := range f.reports.byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		if recorded[h] {
			continue
		}
		for _, r := range f.reports.byHost[h] {
			if r.tenantKnown && r.account == f.acct && r.app == f.app {
				return h, r.box, true
			}
		}
	}
	return "", "", false
}

// remoteRows is what Assemble needs to add the account's instances on other
// boxes: a record reader and the remote facts, both scoped to the viewed
// account.
type remoteRows struct {
	// records reads app's records (pageRecords).
	records func(app string) ([]provision.Record, error)
	facts   func(app string) appFacts
	// labels says rows get region labels (Server.remoteSource sets it),
	// from home and the name map as they were when the view began.
	labels bool
	home   string
	names  regionlabel.Names
}

// remoteRoute folds one record that has no row in the console box's registry
// into a RouteView and its parallel DomainView, with rep the report
// appFacts.host accepted for it (or nil).
//
// Status: "ready" when an accepted report names the host; "pending" (Setting
// up) when every box was read and none reports the host at all, which is a
// record whose route has not been minted anywhere; "" otherwise. A record
// placed on a customer fleet is never "pending": fleet boxes report
// elsewhere, so the platform's reports cannot vouch for its absence.
//
// unknown: with no accepted report, the row shows the record's facts and
// says "Can't tell right now" for its live state, rather than guessing
// Asleep, Not responding or Serving. That includes static sites and
// instances that never sleep, which the rollout report does not cover.
//
// Metrics: a remote row reads only samples its box tagged with the
// record's own account and app, from the record's created_at on
// (RouteView.tenant and since; ownerAppMetricsFrom). The hostname alone is
// never enough. Unit and Caps are deliberately empty. Restartable is false: the browser restart door acts on the console box's
// registry only.
func remoteRoute(rec provision.Record, rep *hostReport, f appFacts, acct string, dns DNSTargets) (RouteView, DomainView) {
	kind := rec.Kind
	if kind == "" {
		kind = "instance"
	}
	ch := rec.Channel
	if ch == "" {
		ch = "stable"
	}
	_, fleetPlaced := registry.FleetPlacement(rec.Region)
	rv := RouteView{
		Host: rec.Host, Kind: kind, Channel: ch,
		Hibernate:   rec.HibernateOrDefault(),
		Account:     acct,
		Environment: rec.Environment,
		Provisioned: true,
		Replica:     rec.Role == "replica",
		SignIn:      rec.SignIn != nil,
		Gated:       recordGated(rec),
		remote:      true,
		tenant:      metrics.Owner{Account: rec.Account, App: rec.App},
		since:       rec.CreatedAt,
		bounded:     true,
		desired:     desiredCopies(rec),
	}
	typ := "custom"
	if strings.HasPrefix(ch, "canary/") {
		typ += " · " + ch
	}
	dv := DomainView{Domain: rec.Host, Type: typ}
	switch {
	case rep != nil:
		rv.Status = "ready"
		rv.Version, rv.serving = rep.version, rep.serving
		rv.box, rv.boxAt = rep.box, rep.at
		rv.dbBytes = rep.dbBytes
		rv.aliases = rep.aliases
		switch {
		case rep.down:
			// Held down after a failed hold-mode build: the local rows'
			// word for an instance that will not start, "Failed".
			rv.Status = "failed"
		case rep.transient:
			// Starting or stopping: not healthy sleep, and not up either.
			rv.unknown = true
		default:
			rv.boxAwake = rep.awake
		}
		if rd := rep.reading; rd != nil {
			dv.DNS = rd.DNSStatus
			if rd.CertExpiresAt > 0 {
				dv.TLS = "ready · renews " + time.Unix(rd.CertExpiresAt, 0).UTC().Format("2006-01-02")
			}
			// domainView's rule: guidance only for a reading that says the
			// member's record is missing or wrong. No reading is not that.
			if rd.DNSStatus != "" && rd.DNSStatus != "pointing" && rd.DNSStatus != "unresolved" {
				dv.Guidance = domainGuidance(rec.Host, dns)
			}
		}
	case f.complete() && !fleetPlaced && !f.seen(rec.Host):
		rv.Status = "pending"
	default:
		rv.unknown = true
	}
	return rv, dv
}

// pageRecords reads acct/app's instance records for a page view, every one
// of them: no cap, so no instance is ever dropped from the pages. The read
// is held in the box-report cache for boxReportTTL, so a page view within
// the minute makes no request for records, and every console path that
// deletes a record drops it (noteRecordDeletion). A record created since
// shows within the minute, as a box report does. Uncached, with the record
// view armed and its latest snapshot Complete, the reads are the
// snapshot's: the run and seed sweeps keep it within a pass of the bucket,
// and a page view does not refresh it. Otherwise it is one LIST plus a GET
// per record. With lifetimes on, each record is judged against its host's
// incarnation slot, one GET each. A record that will not read is logged
// and left out; one deleted since the listing is simply gone.
func (s *Server) pageRecords(ctx context.Context, acct, app string) ([]provision.Record, error) {
	recs, _, err := s.pageRecordsWhole(ctx, acct, app)
	return recs, err
}

// errRecordsUnread comes with the records that did read when some did not.
var errRecordsUnread = errors.New("some of the app's instance records could not be read")

// pageRecordsWhole is pageRecords, and whether every listed record read.
func (s *Server) pageRecordsWhole(ctx context.Context, acct, app string) (recs []provision.Record, whole bool, err error) {
	if s.cfg.Releases == nil {
		return nil, true, nil
	}
	judge := provision.JudgeFrom(ctx)
	k := pageRecordsKey{acct: acct, app: app, judged: judge != nil}
	if h, ok := s.boxReports.heldRecords(k); ok {
		return slices.Clone(h.recs), h.whole, nil
	}
	gen := s.boxReports.generation()
	store := s.cfg.Releases
	if v := s.recordView; v != nil && !s.recentlyDeleted(acct, app, time.Now()) {
		if sn := v.Snapshot(); sn != nil && sn.Complete {
			store = sn.Store(s.cfg.Releases)
		}
	}
	prefix := provision.RecordsPrefix(acct, app)
	keys, err := store.List(ctx, prefix)
	if err != nil {
		return nil, false, err
	}
	var hosts []string
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok || rest == "" || strings.Contains(rest, "/") {
			continue
		}
		host, ok := strings.CutSuffix(rest, ".json")
		if !ok || host == "" {
			continue
		}
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	// Each host's record (and, judged, its slot after it) is read on its
	// own, readConcurrency hosts at a time; recs keeps host order.
	read := make([]*provision.Record, len(hosts))
	var unread atomic.Bool
	forEachLimit(len(hosts), readConcurrency, func(i int) {
		rec, _, err := provision.ReadRecordJudged(ctx, store, judge, acct, app, hosts[i])
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			log.Printf("console: instance record %s/%s/%s: %v", acct, app, hosts[i], err)
			unread.Store(true)
		default:
			read[i] = rec
		}
	})
	recs = make([]provision.Record, 0, len(hosts))
	for _, rec := range read {
		if rec != nil {
			recs = append(recs, *rec)
		}
	}
	whole = !unread.Load()
	s.boxReports.holdRecords(gen, k, slices.Clone(recs), whole)
	return recs, whole, nil
}

// remoteSource builds Assemble's remote input for one page view of acct.
func (s *Server) remoteSource(ctx context.Context, acct string) *remoteRows {
	if s.cfg.Releases == nil {
		return nil
	}
	return &remoteRows{
		records: func(app string) ([]provision.Record, error) {
			rctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
			defer cancel()
			recs, whole, err := s.pageRecordsWhole(rctx, acct, app)
			if err == nil && !whole {
				err = errRecordsUnread
			}
			return recs, err
		},
		facts:  func(app string) appFacts { return s.remoteFacts(ctx, acct, app) },
		labels: true,
		home:   s.regionHome(),
		names:  s.regionNames(),
	}
}

// assembleApps is Assemble for a page view: the console box's registry rows
// plus the account's instances on other boxes, each app's release-store
// reads from the frame cache (appframe.go).
func (s *Server) assembleApps(ctx context.Context, acct string, apps []string) ([]AppView, error) {
	return s.assembleAppsNamed(ctx, acct, "", apps)
}

// assembleAppsNamed is assembleApps for a caller that knows the account's
// name, which the frame cache keeps so a write addressed by name clears it.
//
// Each view's hosts carry their shown host (RouteView.PublicHost and its
// kin, canonical.go), from one namespace listing.
//
// Each app's frame and instance records, and the box reports, are read
// before Assemble runs, all at once (readConcurrency at a time), and
// Assemble is handed what they read: the same reads, through the same
// caches, that Assemble would otherwise make one app after another.
func (s *Server) assembleAppsNamed(ctx context.Context, acct, acctName string, apps []string) ([]AppView, error) {
	remote := s.remoteSource(ctx, acct)
	var names []string
	for _, app := range apps {
		if app != "" && !slices.Contains(names, app) {
			names = append(names, app)
		}
	}
	type records struct {
		recs []provision.Record
		err  error
	}
	frames := make([]appFrame, len(names))
	recs := make([]records, len(names))
	var dns DNSTargets
	// Task 0 is the DNS guidance's edge addresses (a cached fold, read
	// when it has aged); tasks 1 to len(names) are the apps' frames; with
	// remote rows, the next len(names) are their records and the last
	// warms the box reports remote rows join against (remoteFacts, whose
	// read every app's facts share).
	tasks := 1 + len(names)
	if remote != nil && len(names) > 0 {
		tasks += len(names) + 1
	}
	forEachLimit(tasks, readConcurrency, func(task int) {
		i := task - 1
		switch {
		case i < 0:
			dns = s.dnsTargets(ctx)
		case i < len(names):
			frames[i] = s.appFrame(ctx, acct, acctName, names[i])
		case i < 2*len(names):
			r, err := remote.records(names[i-len(names)])
			recs[i-len(names)] = records{r, err}
		default:
			remote.facts(names[0])
		}
	})
	index := func(app string) int { return slices.Index(names, app) }
	if remote != nil {
		read := *remote
		read.records = func(app string) ([]provision.Record, error) {
			if i := index(app); i >= 0 {
				return recs[i].recs, recs[i].err
			}
			return remote.records(app)
		}
		remote = &read
	}
	views, err := assembleViews(ctx, s.cfg.Registry, acct, apps, dns, remote, func(app string) appFrame {
		if i := index(app); i >= 0 {
			return frames[i]
		}
		return s.appFrame(ctx, acct, acctName, app)
	})
	if err != nil {
		return nil, err
	}
	// Every host the pages show from these views, as the platform shows it
	// (canonical.go): one namespace listing for the whole page.
	s.canon(ctx).canonicalViews(views)
	return views, nil
}

// errRetireUnsettled is channelHosts' answer when no record names the
// channel but the app has not settled long enough for that to mean nobody
// follows it.
var errRetireUnsettled = errors.New("the app's instances have not settled")

// retireUnsettled is the canary-retire guard's one conservative rule for an
// app with no follower by record. Box reports carry no channel, so nothing
// can prove a box has left a channel; instead the retire waits until the
// app has been still. It returns errRetireUnsettled when:
//
//   - any instance or sidecar record of the app was created or changed in
//     the last channelSettle, or is missing from the modification-time
//     listing (deleted since it was read);
//   - any was deleted in the last channelSettle (recentRecordDeletion):
//     every console path that deletes a record notes the app in memory
//     before deleting (beginRecordDeletion: retireHostRecord,
//     retireClaimHostRecord, deleteRead, finishSeedOnce, the owner's purge,
//     the claim purge, the expiry purge, every lifetime retirement step
//     (retirementStepsLocked, which detach and recovery reach too) and
//     every lifetime delete of a stale body, the previous owner's included
//     (deleteRecordIfMatch)), and the console refuses for channelSettle
//     after it starts; the audit log is read too;
//   - the box reports cannot all be read; or
//   - a fresh box report names this account and app (its rollout entry) for
//     a host no record names: a route still up after its record was
//     deleted, or a hand route on another box, either of which could be
//     following the channel.
//
// The inventory is the records, the console box's routes (channelHosts) and
// the box reports' hosts of the app, all through remoteFacts.
//
// Records of hosts on the console's own box count like any other: a local
// route says where one copy of a host is, not that no other copy exists.
// Other errors (no modification times, a failed listing) fail closed too.
func (s *Server) retireUnsettled(ctx context.Context, acct, app string, keys, hosts map[string]bool) error {
	now := time.Now()
	unsettled := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{errRetireUnsettled}, a...)...)
	}
	ml, ok := s.cfg.Releases.(release.ModLister)
	if !ok {
		return errors.New("the deployment store cannot list modification times, so a recent change cannot be ruled out")
	}
	listed := map[string]bool{}
	for _, prefix := range []string{provision.RecordsPrefix(acct, app), provision.SidecarsPrefix(acct, app)} {
		objs, err := ml.ListMod(ctx, prefix)
		if err != nil {
			return fmt.Errorf("record modification times of %s/%s: %w", acct, app, err)
		}
		for _, o := range objs {
			if !keys[o.Key] {
				// Not in the follower read: created since (and so recent,
				// which refuses below), or a record the lifetime judge does
				// not vouch for any more (retired, stale), which follows
				// nothing once it is old.
				if recordKeyUnder(o.Key, prefix) && (o.Mod.IsZero() || now.Sub(o.Mod) < channelSettle) {
					return unsettled("%s appeared or changed during the window", o.Key)
				}
				continue
			}
			listed[o.Key] = true
			if o.Mod.IsZero() {
				return unsettled("%s has no modification time", o.Key)
			}
			if now.Sub(o.Mod) < channelSettle {
				return unsettled("%s changed %s ago", o.Key, now.Sub(o.Mod).Round(time.Second))
			}
		}
	}
	for key := range keys {
		if !listed[key] {
			return unsettled("%s has no modification time (deleted since it was read)", key)
		}
	}
	if err := s.recentRecordDeletion(acct, app, now); err != nil {
		return err
	}
	facts := s.remoteFacts(ctx, acct, app)
	if !facts.complete() {
		return unsettled("not every box report could be read")
	}
	if host, box, ok := facts.unrecorded(hosts); ok {
		return unsettled("box %s still serves %s for this app, which no record names", box, host)
	}
	return nil
}

// recordKeyUnder reports whether key is a record key directly under
// prefix: <prefix><name>.json, the shape the record listings read.
func recordKeyUnder(key, prefix string) bool {
	rest, ok := strings.CutPrefix(key, prefix)
	if !ok || rest == "" || strings.Contains(rest, "/") {
		return false
	}
	name, ok := strings.CutSuffix(rest, ".json")
	return ok && name != ""
}

// recordStamps is every instance and sidecar record key of acct/app with
// its modification time. The canary retire takes it before its check and
// again just before deleting the pointer, and refuses on any difference:
// the check runs without the app lock, so this is what notices a follower
// created, moved or deleted in between. The second listing and the delete
// run under the app lock every console record write takes (recordlock.go).
func (s *Server) recordStamps(ctx context.Context, acct, app string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	if s.cfg.Releases == nil {
		return out, nil
	}
	ml, ok := s.cfg.Releases.(release.ModLister)
	if !ok {
		return nil, errors.New("the deployment store cannot list modification times, so a concurrent change cannot be ruled out")
	}
	for _, prefix := range []string{provision.RecordsPrefix(acct, app), provision.SidecarsPrefix(acct, app)} {
		objs, err := ml.ListMod(ctx, prefix)
		if err != nil {
			return nil, fmt.Errorf("record modification times of %s/%s: %w", acct, app, err)
		}
		for _, o := range objs {
			if recordKeyUnder(o.Key, prefix) {
				out[o.Key] = o.Mod
			}
		}
	}
	return out, nil
}

// retireAuditWindow is how many of an app's most recent audit rows the
// deletion check reads; if all of them are inside channelSettle it cannot
// see past them, and says the app has not settled.
const retireAuditWindow = 500

// processStart is when this console process started.
var processStart = time.Now()

// beginRecordDeletion is called before the console deletes any instance or
// sidecar record of acct/app, whichever path deletes it: keys are the
// records, none of them given meaning all the app has. It notes the
// deletion for the canary-retire guard (noteRecordDeletion), then applies
// the hostname history's start-up check to those records while that check
// is still running (checkBeforeDeletion, #1952). On an error nothing
// may be deleted: the caller fails as it does when the bucket refuses the
// delete, and is tried again later.
func (s *Server) beginRecordDeletion(ctx context.Context, acct, app string, keys ...string) error {
	s.noteRecordDeletion(acct, app, time.Now())
	return s.checkBeforeDeletion(ctx, acct, app, keys...)
}

// noteRecordDeletion records that an instance or sidecar record of
// acct/app is being deleted now (beginRecordDeletion calls it first).
//
// It also drops what the pages hold about ownership: the shared box-report
// read is invalidated, and pageRecords reads this app's records from the
// bucket rather than the record view's snapshot until channelSettle has
// passed, so a deleted record cannot keep vouching for its tenant while
// the hostname passes to someone else.
func (s *Server) noteRecordDeletion(acct, app string, at time.Time) {
	s.deletionsMu.Lock()
	if s.deletions == nil {
		s.deletions = map[string]time.Time{}
	}
	s.deletions[acct+"/"+app] = at
	s.deletionsMu.Unlock()
	// The sign-in gate's removal evidence, on the lifetimes clock (#852
	// spec §4.2, pre-flight ruling F1).
	s.signinShape().noteRemoval(acct, app, lifetimesNow())
	s.boxReports.invalidate()
}

// deleteRecordIfMatch is the conditional delete of an instance record
// (key, a record key of acct/app) for every path that removes one: the
// deletion begins first (beginRecordDeletion), then the key is deleted on
// its ETag. A note for a delete that then fails
// costs at most one refused retire for channelSettle.
//
// It is the sign-in gate's delete backstop (spec §4, "Deletion and
// retirement paths"): it takes the caller's hold of the shape lock and
// refuses a protected app's record with one SQL read (ErrSigninProtected),
// before the note. TestSigninDeleteGuard keeps every other console delete
// of a record key off release.DeleteIfMatch.
func (s *Server) deleteRecordIfMatch(ctx context.Context, h signinHold, acct, app, key, etag string) error {
	if err := s.signinGuard(ctx, h, acct, app); err != nil {
		return err
	}
	if err := s.beginRecordDeletion(ctx, acct, app, key); err != nil {
		return err
	}
	return release.DeleteIfMatch(ctx, s.cfg.Releases, key, etag)
}

// recentlyDeleted reports whether the console began deleting a record of
// acct/app within channelSettle.
func (s *Server) recentlyDeleted(acct, app string, now time.Time) bool {
	s.deletionsMu.Lock()
	defer s.deletionsMu.Unlock()
	at, ok := s.deletions[acct+"/"+app]
	return ok && now.Sub(at) < channelSettle
}

// recentRecordDeletion is errRetireUnsettled when an instance or sidecar of
// acct/app may have been deleted within channelSettle. Every console path
// that deletes a record notes it in memory before deleting; a console that started within channelSettle cannot vouch for
// the time before it started, so it refuses until it has been up that
// long. The audit log is read as well, for a deletion another console
// process sharing this database made.
func (s *Server) recentRecordDeletion(acct, app string, now time.Time) error {
	s.deletionsMu.Lock()
	at, deleted := s.deletions[acct+"/"+app]
	s.deletionsMu.Unlock()
	if deleted && now.Sub(at) < channelSettle {
		return fmt.Errorf("%w: a record of %s/%s was deleted %s ago", errRetireUnsettled, acct, app, now.Sub(at).Round(time.Second))
	}
	started := s.startedAt
	if started.IsZero() {
		started = processStart
	}
	if now.Sub(started) < channelSettle {
		return fmt.Errorf("%w: the console started %s ago and cannot vouch for deletions before that", errRetireUnsettled, now.Sub(started).Round(time.Second))
	}
	a, err := s.store.AccountBySqid(acct)
	if err != nil || a == nil {
		return fmt.Errorf("%w: the account's audit log cannot be read: %v", errRetireUnsettled, err)
	}
	events, err := s.store.Events(a.ID, app, retireAuditWindow)
	if err != nil {
		return fmt.Errorf("%w: the app's audit log cannot be read: %v", errRetireUnsettled, err)
	}
	for _, e := range events {
		if now.Sub(e.CreatedAt) >= channelSettle {
			return nil // newest first: nothing older can be recent
		}
		// domain-detach: a detach of a first-route domain retires that
		// route's record (#415). Not every detach does, so this can hold a
		// retire that had nothing to wait for; it never lets one through.
		if e.Action == "instance-delete" || e.Action == "sidecar-delete" || e.Action == "domain-detach" {
			return fmt.Errorf("%w: %s deleted %s ago", errRetireUnsettled, e.Target, now.Sub(e.CreatedAt).Round(time.Second))
		}
	}
	if len(events) >= retireAuditWindow {
		return fmt.Errorf("%w: the audit log is too busy to rule out a recent deletion", errRetireUnsettled)
	}
	return nil
}
