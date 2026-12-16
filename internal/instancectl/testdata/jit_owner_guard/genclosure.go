package instancectl

// The generation dispatch inside a function literal, with its own claim
// and deferred release so that both dominate it inside the literal: the
// literal runs when it is called (here on another goroutine), not where
// it stands, so nothing ties the dispatch to handleStart's lifetime
// (Astra branch review R4 P2).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	if req.gen != 0 {
		run := func() {
			owner, _, release, err := s.claimHostOwner(req.host)
			if err != nil {
				return
			}
			defer release()
			s.startGen(w, r, req, owner, "", false, 0)
		}
		go run()
		return
	}
	owner, _, release, err := s.claimHostOwner(req.host)
	if err != nil {
		return
	}
	defer release()
	unit := UnitName(req.role, req.host)
	if _, err := s.jitOwnerGate(r.Context(), req.host, unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
