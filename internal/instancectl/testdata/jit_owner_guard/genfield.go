package instancectl

// A field of the claimed owner overwritten before the dispatch: startGen
// gets the claim's variable, but no longer the owner it registered
// (jitOwner is a mutable struct; Astra census check after R4).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	owner, _, release, err := s.claimHostOwner(req.host)
	if err != nil {
		return
	}
	defer release()
	if req.gen != 0 {
		owner.App = "other"
		s.startGen(w, r, req, owner, "", false, 0)
		return
	}
	unit := UnitName(req.role, req.host)
	if _, err := s.jitOwnerGate(r.Context(), req.host, unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
