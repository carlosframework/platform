package instancectl

// A second caller of startGen, which holds no registration for the owner
// it hands on (Astra branch review R3 P2-6).
func (s *Server) handleSwap(w http.ResponseWriter, r *http.Request) {
	req, _ := s.parseTierRequest(r, startVerb)
	s.startGen(w, r, req, jitOwner{Acct: "a", App: "b"}, "", false, 0)
}
