package instancectl

// The generation dispatch run in a go statement: the claim and its
// deferred release precede it, but startGen runs on its own goroutine,
// after handleStart may have returned and released the registration
// (Astra branch review R4 P2).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	owner, _, release, err := s.claimHostOwner(req.host)
	if err != nil {
		return
	}
	defer release()
	if req.gen != 0 {
		go s.startGen(w, r, req, owner, "", false, 0)
		return
	}
	unit := UnitName(req.role, req.host)
	if _, err := s.jitOwnerGate(r.Context(), req.host, unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
