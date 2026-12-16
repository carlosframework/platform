package instancectl

// The claimed owner's variable reassigned before the dispatch: startGen
// gets the claim's binding, but no longer the owner it registered (Astra
// branch review R4 P2).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	owner, _, release, err := s.claimHostOwner(req.host)
	if err != nil {
		return
	}
	defer release()
	if req.gen != 0 {
		owner = jitOwner{Acct: "a", App: "b"}
		s.startGen(w, r, req, owner, "", false, 0)
		return
	}
	unit := UnitName(req.role, req.host)
	if _, err := s.jitOwnerGate(r.Context(), req.host, unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
