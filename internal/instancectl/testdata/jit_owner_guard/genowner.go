package instancectl

// startGen handed an owner other than the one the holder registered
// (Astra branch review R3 P2-6).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	owner, _, release, err := s.claimHostOwner(req.host)
	if err != nil {
		return
	}
	defer release()
	other := jitOwner{Acct: "a", App: "b"}
	if owner == other {
		return
	}
	s.startGen(w, r, req, other, "", false, 0)
}
