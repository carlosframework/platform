// The live-tenancy read (`carlos status --instances`, discussion #11): which
// account is running what, right now, across the fleet.
//
// The question had no CLI or API answer at all. `GET /fleet/metrics` and
// `GET /fleet/economics/accounts` hold it, and both gate on s.session — a
// browser cookie — so a terminal cannot reach them however operator it is.
// `carlos economics backhaul` lists only accounts that backhauled something.
// `carlos status --live` reports boxes, not tenants. `carlos instances` reads
// /data/registry.db on the box and lists routes rather than what they are
// consuming.
//
// So the last time somebody asked "is this member hogging the flagship?", the
// answer came out of the bucket with `aws s3 cp` over four boxes' metrics and
// nine accounts' usage objects — which AGENTS.md's "operate via API and CLI"
// rule names as a product gap rather than a path. This is the door that
// closes it. Nothing new is measured or stored: the metrics loop already
// writes per-unit cpu and mem every 60s, and LoadMetrics already sweeps them
// for the browser page.
//
// GATE: cliUser + IsOperator, then a byte-identical 404 — the same shape
// handleAPIEconomicsBackhaul and handleAPIEmailPause use. What that buys is
// worth stating exactly, because it is easy to overclaim: a non-operator
// learns nothing about the CONTENT — whose accounts run what, on which box,
// consuming what — and nothing about who holds the operator bit, since the
// refusal is byte-identical to an unknown route's. It does NOT hide the
// path's existence. The route is method-scoped, so a POST to it gets the
// mux's own 405 with an Allow header, before any of this handler runs and to
// any caller at all. That is true of every method-scoped cliRoute (email
// pause included) and is not this door's to fix. Registered through cliRoute
// with an EMPTY role set, which closes it to every service credential
// outright: this is an operator's view of the whole fleet, and no app-scoped
// machine token has any business holding it.
//
// SCOPE: the readings are fleet-wide — every box writes metrics/boxes/<box>/
// and LoadMetrics sweeps all of it — and so is the join (#390). Each reading
// is attributed the way the economics passes attribute it
// (usageattrib.go): a reading its box tagged with a tenant is that tenant's;
// otherwise an instance's unit goes to the account its hostname names by
// construction (the account's platform namespace, or a sidecar's synthetic
// host), wherever the box is. An instance's unit neither can place (a custom
// domain with no tag) is shown as unattributed, never as the platform's:
// until #390
// a whole remote box's tenants read as platform overhead charged to the ops
// account, the opposite of what an operator asking "who is using what"
// would take from it.
//
// Fleet boxes (#1716) publish under fleets/<fleet>/ instead, and are read
// for this door alone (fleetmetrics.go). A fleet box's reading is an
// account's only when that account owns the fleet, the box's own overhead is
// the fleet owner's, and each such row names its fleet beside its box.
//
// The other limit is by design rather than a defect: an instance that is
// ASLEEP has no cgroup and therefore no sample, so it is not here at all.
// That is the right shape for the question ("who is using what RIGHT NOW")
// and the CLI says so too, rather than letting a short list read as the
// whole tenancy.
package console

import (
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// apiStatusInstance is one awake instance. Account and app are joined on
// through usageAttribution — the same rule the economics passes attribute
// cost with, deliberately shared rather than reimplemented.
type apiStatusInstance struct {
	Box  string `json:"box"`
	Unit string `json:"unit"`
	// Region and RegionName are the box's placement code and label from
	// the console's cached name map (region labels spec §4, labels 4),
	// both absent for a box the map does not know.
	Region     string `json:"region,omitempty"`
	RegionName string `json:"region_name,omitempty"`
	Host       string `json:"host,omitempty"`
	Account    string `json:"account"`
	App        string `json:"app,omitempty"`
	// CPU is a fraction of one core (0.017 = 1.7% of a core), Mem is bytes.
	// Both are pointers because a sample can legitimately lack a reading —
	// a unit seen for the first time has no CPU delta yet — and a missing
	// reading must print as "no answer" rather than as zero, which is a
	// number an operator would act on.
	CPU *float64 `json:"cpu,omitempty"`
	Mem *int64   `json:"mem_bytes,omitempty"`
	// Fleet is the fleet the box belongs to, "" for a platform box. A fleet
	// box's label is unique only within its fleet, so Fleet and Box together
	// name the box, which is the instance's copy (#1716).
	Fleet string `json:"fleet,omitempty"`
	// CPUMean, CPUPeak, MemMean and MemPeak summarise the 48 hours of
	// readings the sweep holds for the unit, from the samples tagged as its
	// latest is (the same tenant, or none), so a previous tenant's load on
	// the same unit name is not counted (#1716). Absent with no reading.
	CPUMean *float64 `json:"cpu_mean,omitempty"`
	CPUPeak *float64 `json:"cpu_peak,omitempty"`
	MemMean *int64   `json:"mem_mean_bytes,omitempty"`
	MemPeak *int64   `json:"mem_peak_bytes,omitempty"`
	// RequestsPerHour is the instance's requests per hour since 00:00 UTC
	// yesterday, from its box's usage days (statusRequestRates). Absent when
	// those days hold no count for it.
	RequestsPerHour *float64 `json:"requests_per_hour,omitempty"`
	// Platform marks a unit that matched no route: the console's own unit,
	// system units, the agent itself. They are charged to the ops account by
	// the economics pass and they are shown here for the same reason — an
	// operator asking what is on the box wants the box's own overhead in the
	// picture, clearly labelled rather than silently dropped.
	Platform bool `json:"platform,omitempty"`
	// Unattributed marks a tenant's unit whose account cannot be
	// established (usageattrib.go): no tag from its box, and a host in no
	// live account's namespace, or a unit stamped on a tenant's console-box
	// route. Account and App are empty; Host is the unit's host (the unit
	// itself for a stamped unit). The economics passes count such a reading
	// against no account.
	Unattributed bool `json:"unattributed,omitempty"`
}

func (s *Server) handleAPIStatusInstances(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api status instances: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		// Not a 404: the caller IS an operator and the route DOES exist, so
		// the honest answer is that this console cannot join the readings to
		// their owners. Answering with unattributed rows would be worse than
		// refusing — the whole question is whose they are.
		log.Printf("console: api status instances: registry: %v", err)
		jsonError(w, http.StatusServiceUnavailable,
			"this console serves no route registry, so it cannot say which account an instance belongs to")
		return
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: api status instances: registry list: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the route registry — try again")
		return
	}
	attrib, err := s.newUsageAttribution(routes)
	if err != nil {
		log.Printf("console: api status instances: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the route registry — try again")
		return
	}
	apps := s.appNames(r.Context())
	localApps := map[string]registry.Route{}
	for _, rt := range routes {
		localApps[rt.Host] = rt
	}
	boxes, _, err := s.LoadMetrics(r.Context())
	if err != nil {
		log.Printf("console: api status instances: metrics: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the fleet's metrics — try again")
		return
	}

	fleets, err := reg.ListFleets()
	if err != nil {
		log.Printf("console: api status instances: fleets: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the fleet list — try again")
		return
	}
	targets, fleetsUnread := fleetSweepTargets(r.Context(), reg, fleets)
	fleetBoxes, sweptUnread, boxesRefused := s.loadFleetMetrics(r.Context(), targets)
	fleetsUnread = append(fleetsUnread, sweptUnread...)
	sort.Strings(fleetsUnread)

	want := r.URL.Query().Get("account")
	rows := []apiStatusInstance{}
	add := func(row apiStatusInstance) {
		if want != "" && row.Account != want {
			return
		}
		rows = append(rows, row)
	}
	for _, b := range boxes {
		for _, u := range b.Units {
			row := statusRowBase(b, u)
			row.Region, row.RegionName = s.boxRegion(b.Box)
			who := attrib.attribute(u.Unit, b.latestOwner(u))
			switch who.class {
			case unitTenant:
				row.Host, row.Account, row.App = who.host, who.owner.Account, who.owner.App
				fillStatusApp(&row, who.host, apps, localApps)
			case unitPlatform:
				row.Platform, row.Account = true, release.OpsAccount
			default:
				markUnattributed(&row, who.host, u.Unit)
			}
			add(row)
		}
	}
	for _, fb := range fleetBoxes {
		for _, u := range fb.View.Units {
			// No region: the console's name map knows platform boxes, and
			// a fleet box's label may be a platform box's name too.
			row := statusRowBase(fb.View, u)
			row.Fleet = fb.Fleet
			if !printableName(u.Unit) {
				// The box names its units, and a name with control bytes
				// would draw rows of its own in a terminal (review round 1,
				// P2-3). Listed quoted, and nobody's.
				row.Unit = strconv.QuoteToASCII(u.Unit)
				markUnattributed(&row, "", row.Unit)
				add(row)
				continue
			}
			fleetStatusRow(&row, attrib.attribute(u.Unit, fb.View.latestOwner(u)), fb.Account, u.Unit, apps, localApps)
			add(row)
		}
	}
	// Sorted by fleet (platform boxes first), box, host, then unit: the
	// sweep's order is not stable between calls, and a listing that
	// reshuffles is one nobody can diff.
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Fleet != rows[j].Fleet {
			return rows[i].Fleet < rows[j].Fleet
		}
		if rows[i].Box != rows[j].Box {
			return rows[i].Box < rows[j].Box
		}
		if rows[i].Host != rows[j].Host {
			return rows[i].Host < rows[j].Host
		}
		return rows[i].Unit < rows[j].Unit
	})
	recorded := map[metrics.Owner]bool{}
	for _, o := range apps {
		recorded[o] = true
	}
	s.statusRequestRates(r.Context(), rows, time.Now(), recorded)
	out := map[string]any{"instances": rows}
	if len(fleetsUnread) > 0 {
		// Said rather than left out: a fleet whose readings could not be
		// read would otherwise look like a fleet with nothing awake.
		out["fleets_unread"] = fleetsUnread
	}
	if len(boxesRefused) > 0 {
		// A box past the strict fleet-chunk limits (fleetmetrics.go) has
		// hours left out; said, so a short row list is not read as the
		// box's whole load.
		out["fleet_boxes_refused"] = boxesRefused
	}
	writeJSON(w, http.StatusOK, out)
}

// statusRowBase is a row's box, unit, latest readings and 48h summary.
func statusRowBase(b BoxMetricsView, u UnitRow) apiStatusInstance {
	row := apiStatusInstance{Box: b.Box, Unit: u.Unit, CPU: u.CPUFrac, Mem: u.MemBytes}
	row.CPUMean, row.CPUPeak, row.MemMean, row.MemPeak = unitWindowStats(b, u)
	return row
}

// fillStatusApp names a tenant row's app, for display only, when the
// evidence did not: the host's record, else the console box's route, when
// either names the same account.
func fillStatusApp(row *apiStatusInstance, host string, apps map[string]metrics.Owner, localApps map[string]registry.Route) {
	if rec, ok := apps[host]; ok && row.App == "" && rec.Account == row.Account {
		row.App = rec.App
	}
	if rt, ok := localApps[host]; ok && row.App == "" && release.RouteAccount(rt) == row.Account {
		row.App = rt.App
	}
}

// markUnattributed is a row whose account cannot be established: named by
// its host, else its unit.
func markUnattributed(row *apiStatusInstance, host, unit string) {
	row.Unattributed, row.Host = true, host
	if row.Host == "" {
		row.Host = unit
	}
}

// fleetStatusRow attributes a fleet box's reading (see fleetmetrics.go's
// TRUST): a tenant's only when the evidence names the fleet's own account,
// the box's overhead to that account, anything else unattributed.
func fleetStatusRow(row *apiStatusInstance, who unitOwnership, fleetAccount, unit string, apps map[string]metrics.Owner, localApps map[string]registry.Route) {
	switch {
	case who.class == unitTenant && fleetAccount != "" && who.owner.Account == fleetAccount:
		row.Host, row.Account, row.App = who.host, who.owner.Account, who.owner.App
		fillStatusApp(row, who.host, apps, localApps)
	case who.class == unitPlatform && fleetAccount != "":
		row.Platform, row.Account = true, fleetAccount
	default:
		markUnattributed(row, who.host, unit)
	}
}

// printableName reports whether a name a box chose is fit to show: valid
// UTF-8, every rune printable, and no longer than any unit name needs.
func printableName(s string) bool {
	if len(s) > 512 || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// unitWindowStats is the mean and peak of u's swept readings, over the
// samples tagged with the same tenant as its latest (or, latest untagged,
// the untagged ones). Each figure is nil when no such sample has that
// reading.
//
// The readings may come from a fleet box, which publishes any number JSON
// allows (fleetmetrics.go's TRUST), and one figure the encoder cannot write
// fails the whole listing. So a CPU reading that is not finite in the
// compact float32 series (a float64 past its range) is skipped, and memory
// is summed in float64 so a sum past int64 cannot wrap: the mean of
// int64 readings is itself within int64, clamped against rounding.
func unitWindowStats(b BoxMetricsView, u UnitRow) (cpuMean, cpuPeak *float64, memMean, memPeak *int64) {
	n := len(u.cpu)
	if n == 0 || len(u.mem) != n {
		return nil, nil, nil, nil
	}
	tagged := len(u.owner) == n
	var latest int32 = -1
	if tagged {
		latest = u.owner[n-1]
	}
	var (
		cpuSum, cpuMax float64
		cpuN           int
		memSum         float64
		memMax         int64
		memN           int
	)
	for i := 0; i < n; i++ {
		if tagged && u.owner[i] != latest {
			continue
		}
		if c := float64(u.cpu[i]); !math.IsNaN(c) && !math.IsInf(c, 0) {
			cpuSum += c
			if cpuN == 0 || c > cpuMax {
				cpuMax = c
			}
			cpuN++
		}
		if m := u.mem[i]; m >= 0 {
			memSum += float64(m)
			if memN == 0 || m > memMax {
				memMax = m
			}
			memN++
		}
	}
	if cpuN > 0 {
		mean := cpuSum / float64(cpuN)
		if !math.IsInf(mean, 0) {
			cpuMean = &mean
		}
		cpuPeak = &cpuMax
	}
	if memN > 0 {
		mean := int64(math.MaxInt64)
		if f := memSum / float64(memN); f < math.MaxInt64 {
			mean = int64(f)
		}
		memMean, memPeak = &mean, &memMax
	}
	return cpuMean, cpuPeak, memMean, memPeak
}
