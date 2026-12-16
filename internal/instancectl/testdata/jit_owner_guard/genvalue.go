package instancectl

// startGen taken as a value inside its holder: the value can be called
// anywhere, so the holder's registration no longer covers it (Astra branch
// review R3 P2-6).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	owner, _, release, err := s.claimHostOwner(req.host)
	if err != nil {
		return
	}
	defer release()
	start := s.startGen
	go start(w, r, req, owner, "", false, 0)
}
