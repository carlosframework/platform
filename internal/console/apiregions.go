package console

import (
	"net/http"
	"sort"
)

// The armed-regions endpoint (issue #346): one authoritative answer to
// "which regions can serve right now", for consumer pickers — titogo's
// signup picker and move doors consume it through a 60s cache and hide
// themselves when it is unreachable, so it is never in a request path.
//
//	GET /api/cli/apps/{account}/{app}/regions
//	{"regions":[{"code":"ie","armed":true},{"code":"uk","armed":true}],
//	 "default":"ie"}
//
// Codes are CARLOS placement codes, never AWS region strings. armed is
// EXACTLY the create door's predicate (#329's armedPlacements — a picker
// built on this can never offer what create would refuse): a box publishes
// the code, has a dial address, and can host (#110 — see armedPlacements
// for why reachability alone advertised five regions that served 502).
// The home region appears under its NAME
// (Config.HomeRegion) with armed true — create accepts it by normalizing
// the name to the record's "" — and is also the default. A deployment with
// no named home and no placement-publishing boxes answers empty lists, and
// consumers hide their pickers.
//
// The instance family's gate, deliberately: the answer is deployment
// topology (which regions exist), the same information the create door's
// refusal message already hands the same bearer.
func (s *Server) handleAPIRegions(w http.ResponseWriter, r *http.Request) {
	_, _, _, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	type region struct {
		Code  string `json:"code"`
		Armed bool   `json:"armed"`
	}
	set, _ := armedPlacements(r.Context(), s.cfg.Releases)
	out := make([]region, 0, len(set)+1)
	if s.cfg.HomeRegion != "" {
		out = append(out, region{Code: s.cfg.HomeRegion, Armed: true})
		// A box that publishes the home's code explicitly (a future coded
		// home) must not appear twice.
		delete(set, s.cfg.HomeRegion)
	}
	for code, armed := range set {
		out = append(out, region{Code: code, Armed: armed})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	writeJSON(w, http.StatusOK, map[string]any{
		"regions": out, "default": s.cfg.HomeRegion,
	})
}
