package instancectl

// The generation dispatch moved ahead of the deferred release: the claim
// dominates startGen, but the defer that ends the registration only after
// it returns does not, so an early return between them would leak it, and
// a release before it would end it (Astra branch review R3 P2-6).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	owner, _, release, err := s.claimHostOwner(req.host)
	if err != nil {
		return
	}
	if req.gen != 0 {
		s.startGen(w, r, req, owner, "", false, 0)
		return
	}
	defer release()
	unit := UnitName(req.role, req.host)
	if _, err := s.jitOwnerGate(r.Context(), req.host, unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
