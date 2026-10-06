package console

import (
	"net/http"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/release"
)

// The layout door (isolated-exec design §8.2, plan 5): `carlos system
// layout migrate|revert|status`. POST records the fleet's intent in
// control/layout.json and bumps the serial; every box in scope converges
// on its next serial move. The console moves no file itself: the pass on
// each box does, with the box's own registry as the authority on what is
// eligible, so this door is a request, never an instruction about paths.
//
// GATE: apiSystemRoller, the same as the update and rollback doors. The
// intent moves every tenant's files on the boxes in scope, which is the
// blast radius of a platform update, so it is the same people: an owner of
// the ops account or an address on CARLOS_SYSTEM_OPERATORS. Anyone else
// gets the bare 404 those doors give. Registered through cliRoute with an
// EMPTY role set: no service credential of any role reaches it.

// apiSystemLayoutResponse is both doors' answer. Mode is "none" when no
// request has ever been recorded; Box is "" for the fleet.
type apiSystemLayoutResponse struct {
	Mode        string `json:"mode"`
	Box         string `json:"box"`
	ID          string `json:"id"`
	RequestedAt string `json:"requested_at"`
	Force       bool   `json:"force"`
	// Requests is how many requests the log holds. Additive; the CLI
	// ignores it today.
	Requests int `json:"requests"`
}

func (s *Server) handleAPISystemLayoutGet(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	log, found, err := release.LoadLayoutIntents(r.Context(), s.cfg.Releases)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "could not read the layout intent: "+err.Error())
		return
	}
	out := apiSystemLayoutResponse{Mode: "none"}
	if found && len(log.Requests) > 0 {
		in := log.Requests[len(log.Requests)-1]
		out = apiSystemLayoutResponse{Mode: in.Mode, Box: in.Scope.Box, ID: in.ID, RequestedAt: in.RequestedAt, Force: in.Force, Requests: len(log.Requests)}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAPISystemLayoutSet(w http.ResponseWriter, r *http.Request) {
	addr, _, ok := s.apiSystemRoller(w, r)
	if !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	var in struct {
		Mode  string `json:"mode"`
		Box   string `json:"box"`
		Force bool   `json:"force"`
	}
	if !readJSONStrictLimit(w, r, &in, 1<<10) {
		return
	}
	if !release.ValidLayoutMode(in.Mode) {
		jsonError(w, http.StatusBadRequest, "mode must be nested or flat")
		return
	}
	// The label becomes a scope every box compares its own label against;
	// the same shape the fleets doors accept for a box label.
	if in.Box != "" && !controlname.ValidLabel(in.Box) {
		jsonError(w, http.StatusBadRequest, "box must be a box label")
		return
	}
	// A revert is refused while a maintenance worker is attached to a box
	// in scope (#132's interlock): flat tenants would read the worker's
	// credential and its private input through /proc the moment they ran
	// flat again.
	if in.Mode == release.LayoutModeFlat {
		if reason := s.layoutRevertBlocked(r.Context(), in.Box); reason != "" {
			jsonError(w, http.StatusConflict, reason)
			return
		}
	}
	// A migrate is refused while any box in scope runs below the floor
	// release (layoutguard.go): a nested row there would never wake.
	if in.Mode == release.LayoutModeNested {
		if reason := s.layoutMigrateBlocked(r.Context(), in.Box); reason != "" {
			jsonError(w, http.StatusConflict, reason)
			return
		}
	}
	rec, err := release.RecordLayoutIntent(r.Context(), s.cfg.Releases, in.Mode, in.Box, in.Force)
	if err != nil {
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	scope := "the fleet"
	if in.Box != "" {
		scope = "box " + in.Box
	}
	detail := "recorded layout " + in.Mode + " for " + scope
	if in.Force {
		detail += " (force: awake instances are stopped for the move at once)"
	}
	s.auditSystem(addr, "system-layout", detail)
	s.bumpSerial(r.Context())
	writeJSON(w, http.StatusOK, apiSystemLayoutResponse{Mode: rec.Mode, Box: rec.Scope.Box, ID: rec.ID, RequestedAt: rec.RequestedAt, Force: rec.Force})
}
