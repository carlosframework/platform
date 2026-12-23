// The app Overview dashboard's numbers, and the Instances tab's one table.
// Both are joins over reads the app pages already do — AppView (routes +
// channels), InstanceMetrics (the shared metrics sweep) and VersionView —
// assembled here in Go so the templates render facts, never compute them.
package console

import (
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// OverviewStats is the Overview dashboard: the handful of numbers an owner
// checks before anything else. Every field is derived from platform state the
// page was already reading — this struct adds no bucket or registry I/O.
type OverviewStats struct {
	// Deployment is what this account's routes report serving. Channel
	// pointers are desired targets, not proof that a route adopted them.
	Deployment DeploymentStatus

	// The app's instances (routes owned by the viewed account), and how many
	// of them the last metrics sweep actually saw. The TOTAL comes from the
	// routes, never the sweep: a failed sweep costs the readings, and must
	// not make the dashboard claim a live fleet has no hosts. Asleep counts
	// hibernating non-reporters — expected quiet, not missing.
	InstanceTotal     int
	InstanceReporting int
	InstanceAsleep    int
	// InstanceNoReadings counts instance-kind routes nobody could sample: not
	// provisioned, no carlos-app@ backing, no stamped unit. They are honest
	// unknowns — the tile names them separately and the verdict must not
	// treat them as down (the 2026-08-10 tito false alarm).
	InstanceNoReadings int
	// InstanceUnknown counts routes on other boxes, of any kind, whose state
	// no box report vouches for (RouteView.unknown). The instance-kind ones
	// are left out of the denominator like InstanceNoReadings; the verdict
	// says it can't tell, and the tile does not claim "Served".
	InstanceUnknown int
	// InstanceCounted is the Running tile's denominator: InstanceExpected
	// minus the unknowable. Templates render facts, never compute them.
	InstanceCounted int

	// CopiesDesired is the copies the app's instances with more than one
	// copy should have, summed, and CopiesRunning how many of them the
	// hub's live reading proves healthy: desired minus the missing or
	// unhealthy entries (replicaViews), never the number of assigned boxes.
	// CopiesUnknown counts assigned copies with no live reading. All zero
	// for an app whose instances have one copy each, which shows nothing.
	CopiesDesired int
	CopiesRunning int
	CopiesUnknown int

	// SidecarTotal is how many of this account's routes are standalone
	// workers (Kind "sidecar") — counted apart from InstanceTotal on
	// purpose. A sidecar never serves a request and is never static either
	// (registry.Route.IsSidecar's doc), so folding it into InstanceTotal
	// would make an app with only sidecars read as "static — nothing to
	// run" once InstanceExpected (instance-kind only) stays 0, and would
	// make a mixed app's tile count a worker as if it were a copy of the
	// app process. It has no health rollup here, mirroring InstanceTotal's
	// role before InstanceExpected existed — the Instances tab's per-row
	// healthWord is where a sidecar's own state (Running/Asleep/Waking/
	// Crashed/Never started) is read.
	SidecarTotal int

	// MetricsUnavailable: the sweep itself failed (nil metrics) while an
	// instance on the console's own box needed it, which is "readings
	// unavailable", not "zero instances reporting". The Running tile and
	// the verdict read it. An instance on another box has its state from
	// its box report even when the sweep fails, so an app with none on
	// this box keeps counting the reports' awake state; its readings, only
	// samples tagged with its own tenant (remote-instance-metrics), are
	// extra evidence it is running.
	MetricsUnavailable bool
	// ResourcesUnavailable: no readings were taken at all (nil metrics):
	// the sweep failed, or the app has no instance. The Resources tile's
	// "no data right now" reads it.
	ResourcesUnavailable bool

	// InstanceExpected is how many of this account's routes are lifecycle-
	// managed processes (kind "instance") — the only kind the metrics sweep
	// can ever hear from. Static and service routes are served without a
	// tenant process, so they are never "silent": expecting a reading from
	// them would flag every static site as unhealthy forever.
	InstanceExpected int

	// Verdict is the dashboard's one-word answer to "is this app healthy",
	// computed here so templates render it as a fact. Verdict is the CSS
	// suffix ("ok", "attention", "notdeployed", "unknown"); VerdictLabel the
	// words. The rule errs toward "can't tell" over a guessed "all good" —
	// same honesty contract as the em-dash.
	Verdict      string
	VerdictLabel string

	// Current resource use summed across every reporting instance. Nil when
	// nothing reports — the tiles render the em-dash, never zeros.
	CPUSum *float64
	MemSum *int64

	// DBSizeSum is this app's total on-disk SQLite footprint (each route's
	// file plus its -wal, status.BoxMetrics.RouteDBBytes via dbJoin), summed
	// across every one of the account's own routes with a sized database —
	// not gated on the metrics sweep reporting, since a hibernating
	// instance's database is still on disk and still worth showing. Nil
	// when no route could be sized.
	DBSizeSum *int64

	// Domains, and how many need someone's attention: a custom domain not
	// pointing here yet, or a cert that is not ready.
	DomainTotal     int
	DomainAttention int
	// DomainUnknown counts domains of instances on other boxes that no
	// accepted box report has a DNS or certificate reading for: the tile
	// must not call those OK.
	DomainUnknown int

	// Shipped releases. The versions list is capped (versionsCap), so
	// ReleasesCapped says "20+" rather than lying with "20".
	ReleaseCount   int
	ReleasesCapped bool
	LatestVersion  string
}

// assembleOverview derives the dashboard from what handleApp already loaded.
// metrics may be nil (a failed sweep costs the readings and says so, never
// the page or the instance count); versions may be nil the same way.
//
// The tenant boundary is drawn from the ROUTES, on every number here: routes
// are grouped by app NAME across accounts (Assemble's byApp), so both the
// instance count and the domains count must skip rows stamped with another
// account — a same-named app elsewhere must not inflate this dashboard or
// wave its failed cert on it.
func assembleOverview(view *AppView, acct string, metrics []InstanceMetrics, versions []VersionView, dbJoin boxJoin) OverviewStats {
	st := OverviewStats{ResourcesUnavailable: metrics == nil}
	unknownInstances := 0
	// localInstances is how many of the account's instances are on the
	// console's own box, whose state rests on the sweep alone. With none,
	// a failed sweep leaves every state to the box reports.
	localInstances := 0
	st.Deployment = observedDeployment(view.Routes, acct)
	reporting := make(map[string]bool, len(metrics))
	for _, m := range metrics {
		if !m.Reporting() {
			continue
		}
		reporting[m.Host] = true
		if m.CPUFrac != nil {
			if st.CPUSum == nil {
				st.CPUSum = new(float64)
			}
			*st.CPUSum += *m.CPUFrac
		}
		if m.MemBytes != nil {
			if st.MemSum == nil {
				st.MemSum = new(int64)
			}
			*st.MemSum += *m.MemBytes
		}
	}
	for _, rt := range view.Routes {
		if rt.Account != acct || rt.Platform {
			continue
		}
		// A remote row carries the size from the one box report it joined
		// (remoteinstances.go: never a report naming another tenant); the
		// host-keyed join has no tenant to check.
		n := dbJoin.dbSize(rt.Host)
		if rt.remote {
			n = rt.dbBytes
		}
		if n != nil {
			if st.DBSizeSum == nil {
				st.DBSizeSum = new(int64)
			}
			*st.DBSizeSum += *n
		}
		if rt.Kind == "sidecar" {
			st.SidecarTotal++
			continue
		}
		st.InstanceTotal++
		// A remote instance's process state comes only from the box report
		// appFacts.host accepted for it (rt.box names that box). One with
		// none, "Setting up" because no box reports the host yet, is not
		// asleep on the strength of its hibernate setting: unknown.
		unknown := rt.unknown || (rt.remote && rt.Kind == "instance" && rt.box == "")
		if unknown {
			// A route on another box whose state no report vouches for,
			// whatever its kind: neither up, down nor asleep, and a static
			// one is not "served" on no evidence (remoteinstances.go).
			st.InstanceUnknown++
		}
		if rt.Kind == "instance" {
			st.InstanceExpected++
			if !rt.remote {
				localInstances++
			}
			if unknown {
				unknownInstances++
			} else if rt.Status == "failed" {
				// Failed (an instance held down after a failed build) wins
				// over a reading: a sample from before the failure is not
				// health. Counted, and neither reporting nor asleep.
			} else if reporting[rt.Host] || rt.boxAwake {
				st.InstanceReporting++
			} else if rt.Hibernate && rt.Status != "failed" { // display: a resident reads as running, which is true
				// A failed instance (one held down after a failed build) is
				// not sleeping: it will not wake, so it is not counted here.
				st.InstanceAsleep++
			} else if !expectsReadings(rt.Provisioned, rt.Unit, rt.Backing) {
				st.InstanceNoReadings++
			}
		}
	}
	st.InstanceCounted = st.InstanceExpected - st.InstanceNoReadings - unknownInstances
	st.MetricsUnavailable = metrics == nil && localInstances > 0
	// Routes and Domains are parallel slices — Assemble appends one of each
	// per registry route, in the same loop — which is what lets the domain
	// rows be account-filtered here at all (DomainView carries no account of
	// its own). Guarded rather than assumed, and the guard fails toward
	// counting nothing: a miscount that says 0 invites a look, one that
	// includes another tenant's failure does not.
	if len(view.Domains) == len(view.Routes) {
		for i, rt := range view.Routes {
			if rt.Account != acct || rt.Platform {
				continue
			}
			st.DomainTotal++
			if domainNeedsAttention(view.Domains[i]) {
				st.DomainAttention++
			}
		}
	}
	st.DomainUnknown = view.unreadDomains(acct)
	st.ReleaseCount = len(versions)
	st.ReleasesCapped = len(versions) == versionsCap
	if len(versions) > 0 {
		st.LatestVersion = versions[0].Version
	}
	st.Verdict, st.VerdictLabel = healthVerdict(st)
	return st
}

// healthVerdict folds the dashboard's numbers into one word. Order matters:
// no owned routes means not deployed; a route with no observed version is
// unknown, never "all good"; and a failed sweep with real instances is
// "can't tell" too. Channel pointer failures do not enter this verdict:
// they obscure a target, not what the routes already report serving.
func healthVerdict(st OverviewStats) (string, string) {
	switch {
	case !st.Deployment.HasRoutes():
		return "notdeployed", "Not deployed yet"
	case st.DomainAttention > 0:
		return "attention", "Needs attention"
	case st.InstanceReporting+st.InstanceAsleep < st.InstanceCounted:
		return "attention", "Needs attention"
	case st.CopiesRunning+st.CopiesUnknown < st.CopiesDesired:
		// A copy the hub reads down or failed, or a slot no box holds.
		return "attention", "Needs attention"
	case st.InstanceUnknown > 0, st.CopiesUnknown > 0:
		return "unknown", "Can't tell right now"
	case st.Deployment.ReportableCount == 0:
		return "ok", "All good"
	case !st.Deployment.HasReportedVersion():
		return "unknown", "Can't tell right now"
	case st.Deployment.UnknownCount > 0:
		return "unknown", "Can't tell right now"
	case st.MetricsUnavailable && st.InstanceExpected > 0:
		return "unknown", "Can't tell right now"
	default:
		return "ok", "All good"
	}
}

// countCopies adds the live copy views to the dashboard and recomputes its
// verdict: a copy the hub reads down, or a slot no box holds, needs
// attention, and a copy with no reading cannot be called fine.
func (st *OverviewStats) countCopies(views map[string]replicas.Snapshot) {
	for _, v := range views {
		st.CopiesDesired += v.Desired
		st.CopiesRunning += copiesRunning(v)
		st.CopiesUnknown += copiesUnknown(v)
	}
	st.Verdict, st.VerdictLabel = healthVerdict(*st)
}

// domainNeedsAttention is the dashboard's one-bit read of a Domains row:
// guidance text means DNS isn't pointing here, and a TLS status other than
// ready/issuing means issuance failed. Issuing is patience, not attention.
func domainNeedsAttention(d DomainView) bool {
	if d.Guidance != "" {
		return true
	}
	switch {
	case d.TLS == "", strings.HasPrefix(d.TLS, "ready"), strings.HasPrefix(d.TLS, "issuing"):
		return false
	}
	return true
}

// unreadDomains counts the account's domains on other boxes that no box
// report says anything of. Routes and Domains are parallel slices.
func (v AppView) unreadDomains(acct string) int {
	n := 0
	if len(v.Domains) != len(v.Routes) {
		return 0
	}
	for i, rt := range v.Routes {
		d := v.Domains[i]
		if rt.Account == acct && !rt.Platform && rt.remote && d.DNS == "" && d.TLS == "" && !domainNeedsAttention(d) {
			n++
		}
	}
	return n
}

// InstanceRow is one line of the Instances tab's table: a route joined with
// its readings from the shared sweep. The join key is the host — the one name
// owners have for an instance.
type InstanceRow struct {
	Host string
	// PublicHost is Host as the platform shows it (canonical.go): the name
	// host where the account has a subdomain. Links to the app use it; the
	// detail path, logs and form actions keep Host.
	PublicHost string
	Channel    string
	Version    string // the build installed for the route, "" unknown
	Serving    string // the build its running process serves, "" unknown
	Kind       string
	Status     string // registry status; "" means ready
	Hibernate  bool
	Metrics    InstanceMetrics // zero-valued (Reporting false) when unswept

	// HealthWord is the Status enum + hibernate + reporting folded into one
	// plain word — the column's whole job.
	HealthWord  string
	Restartable bool
	// Region is the row's region label text and Moving its move phrase,
	// "" with none (region labels spec §3).
	Region string
	Moving string
}

// Worker is a row that is only a process: its host names it and answers to
// nobody, so no page links it.
func (r InstanceRow) Worker() bool { return isWorker(r.Kind) }

func isWorker(kind string) bool { return kind == "sidecar" }

// ShownHost is the host the Running tab and the instance page show and
// link to.
func (r InstanceRow) ShownHost() string { return shownHost(r.Host, r.PublicHost) }

// Permanent is the sqid host when the page shows a name host in its place,
// else "": the instance page's permanent address.
func (r InstanceRow) Permanent() string {
	if r.ShownHost() != r.Host {
		return r.Host
	}
	return ""
}

// assembleInstanceRows joins the app's routes with the sweep's readings, in
// host order (the routes' own order). Only routes stamped with the viewed
// account join — the same tenant boundary appResourceMetrics draws, kept
// byte-for-byte: rows here and metrics there must cover the same hosts.
func assembleInstanceRows(view *AppView, acct *Account, metrics []InstanceMetrics) []InstanceRow {
	byHost := make(map[string]InstanceMetrics, len(metrics))
	for _, m := range metrics {
		byHost[m.Host] = m
	}
	rows := make([]InstanceRow, 0, len(view.Routes))
	for _, rt := range view.Routes {
		if rt.Account != acct.Sqid || rt.Platform {
			continue
		}
		status := rt.Status
		if status == "" {
			status = "ready" // registry contract: empty status means ready
		}
		health := healthWord(rt.Kind, status, rt.Hibernate, byHost[rt.Host].Reporting() || rt.boxAwake,
			expectsReadings(rt.Provisioned, rt.Unit, rt.Backing))
		if rt.unknown || metrics == nil && !rt.remote && (health == "Asleep" || health == "Not responding" || health == "Crashed" && status != "failed") {
			// Nobody vouches for it, or no sweep answered: silence is then
			// neither sleep nor an outage.
			health = healthUnknown
		}
		rows = append(rows, InstanceRow{
			Host:        rt.Host,
			PublicHost:  rt.PublicHost,
			Channel:     rt.Channel,
			Version:     rt.Version,
			Serving:     rt.serving,
			Kind:        rt.Kind,
			Status:      status,
			Hibernate:   rt.Hibernate,
			Metrics:     byHost[rt.Host],
			Restartable: rt.Restartable,
			HealthWord:  health,
			Region:      rt.Region.Text,
			Moving:      rt.Moving,
		})
	}
	return rows
}

// expectsReadings is the one rule for whether silence from a route's process
// is meaningful: the platform runs the process (a provisioned instance or a
// carlos-app@ tenant) or a stamped unit tells the sweep where to look.
// Everything else — a manually-added route whose process some bespoke,
// unstamped unit owns — is honest ignorance, not an outage, and must not
// render red (the 2026-08-10 tito false alarm: 18 serving routes flagged
// "Not responding" because their titogo@* units matched no sweep key).
func expectsReadings(provisioned bool, unit, backing string) bool {
	return provisioned || unit != "" || backing == registry.BackingUnit
}

// healthWord folds provisioning state, hibernation, liveness and whether a
// reading was ever possible into the one word the table shows. Provisioning
// words win while provisioning is real (a cert mid-issue IS the situation);
// once the platform says ready, the question becomes "is the process alive",
// which only instance-kind routes can answer — static and service routes are
// served without a tenant process, so ready means Serving, full stop. Among
// silent instances, expectReadings decides whether the silence is an outage
// ("Not responding") or honest ignorance about a route the sweep was never
// told how to sample ("No readings") — see expectsReadings.
func healthWord(kind, status string, hibernate, reporting, expectReadings bool) string {
	if kind == "sidecar" {
		return sidecarHealthWord(status, hibernate, reporting, expectReadings)
	}
	switch status {
	case "pending", "creating", "starting", "issuing":
		return "Setting up"
	case "failed":
		return "Failed"
	}
	if kind != "instance" {
		return "Serving"
	}
	switch {
	case reporting:
		return "Running"
	case hibernate:
		return "Asleep"
	case expectReadings:
		return "Not responding"
	default:
		return "No readings"
	}
}

// sidecarHealthWord is healthWord's vocabulary for Kind=="sidecar" rows,
// split out because "Serving" — the word every other non-instance kind gets
// — is simply false for a sidecar: it is a standalone worker that never
// binds a socket or answers a request (registry.Route.IsSidecar's doc), so
// nothing it does is ever "serving". Its five words: Running (reporting a
// version over the agent socket), Asleep (hibernating, the app manifest's
// choice), Waking (mid-provisioning, mirrors "Setting up"), Crashed (the
// platform runs its process and it has gone silent — mirrors "failed" and
// the instance family's "Not responding", but a sidecar's silence reads as
// a crash rather than a request timing out, since nothing dials it) and
// Never started (nobody has ever run it: not reporting, not hibernating,
// and not yet provisioned to run at all). Every word here is also in
// healthWords (listquery.go), which is what makes it filterable on the
// Running tab.
func sidecarHealthWord(status string, hibernate, reporting, expectReadings bool) string {
	switch status {
	case "pending", "creating", "starting", "issuing":
		return "Waking"
	case "failed":
		return "Crashed"
	}
	switch {
	case reporting:
		return "Running"
	case hibernate:
		return "Asleep"
	case expectReadings:
		return "Crashed"
	default:
		return "Never started"
	}
}
