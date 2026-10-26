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
// The other limit is by design rather than a defect: an instance that is
// ASLEEP has no cgroup and therefore no sample, so it is not here at all.
// That is the right shape for the question ("who is using what RIGHT NOW")
// and the CLI says so too, rather than letting a short list read as the
// whole tenancy.
package console

import (
	"log"
	"net/http"
	"sort"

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

	want := r.URL.Query().Get("account")
	rows := []apiStatusInstance{}
	for _, b := range boxes {
		for _, u := range b.Units {
			row := apiStatusInstance{Box: b.Box, Unit: u.Unit, CPU: u.CPUFrac, Mem: u.MemBytes}
			row.Region, row.RegionName = s.boxRegion(b.Box)
			who := attrib.attribute(u.Unit, b.latestOwner(u))
			switch who.class {
			case unitTenant:
				row.Host, row.Account, row.App = who.host, who.owner.Account, who.owner.App
				// The app, for display only: the host's record, else the
				// console box's route, when it names the same account.
				if rec, ok := apps[who.host]; ok && row.App == "" && rec.Account == row.Account {
					row.App = rec.App
				}
				if rt, ok := localApps[who.host]; ok && row.App == "" && release.RouteAccount(rt) == row.Account {
					row.App = rt.App
				}
			case unitPlatform:
				row.Platform, row.Account = true, release.OpsAccount
			default:
				row.Unattributed, row.Host = true, who.host
				if row.Host == "" {
					row.Host = u.Unit
				}
			}
			if want != "" && row.Account != want {
				continue
			}
			rows = append(rows, row)
		}
	}
	// Sorted by box then host then unit: the sweep's order is not stable
	// between calls, and a listing that reshuffles is one nobody can diff.
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Box != rows[j].Box {
			return rows[i].Box < rows[j].Box
		}
		if rows[i].Host != rows[j].Host {
			return rows[i].Host < rows[j].Host
		}
		return rows[i].Unit < rows[j].Unit
	})
	writeJSON(w, http.StatusOK, map[string]any{"instances": rows})
}
