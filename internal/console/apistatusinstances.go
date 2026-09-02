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
// handleAPIEconomicsBackhaul and handleAPIEmailPause use. A non-operator must
// not be able to tell this route from one that does not exist, because the
// answer names other people's accounts. Registered through cliRoute with an
// EMPTY role set, which closes it to every service credential outright: this
// is an operator's view of the whole box, and no app-scoped machine token has
// any business holding it.
//
// SCOPE: the console reads the metrics its own deployment publishes, which is
// fleet-wide (every box writes metrics/boxes/<box>/), so unlike `carlos
// routes` this answer is not box-local. What it CANNOT see is an instance
// that is asleep — a hibernating instance has no cgroup and therefore no
// sample. That is the right shape for the question ("who is using what RIGHT
// NOW") and the CLI says so rather than letting a short list read as the
// whole tenancy.
package console

import (
	"log"
	"net/http"
	"sort"
)

// apiStatusInstance is one awake instance. Account and app are joined on from
// the registry through routeForUnit — the same matching rule the economics
// pass attributes cost with, deliberately shared rather than reimplemented.
type apiStatusInstance struct {
	Box     string `json:"box"`
	Unit    string `json:"unit"`
	Host    string `json:"host,omitempty"`
	Account string `json:"account"`
	App     string `json:"app,omitempty"`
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
	defer reg.Close()
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: api status instances: registry list: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the route registry — try again")
		return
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
			if rt, ok := routeForUnit(routes, u.Unit); ok {
				row.Host, row.App = rt.Host, rt.App
			} else {
				row.Platform = true
			}
			row.Account, _, _ = unitOwner(routes, u.Unit)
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
