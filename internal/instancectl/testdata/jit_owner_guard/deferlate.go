package instancectl

// A gated starter whose deferred release does not dominate its start: the
// defer runs only on one branch, so the release on the other path is
// never registered to run.
func (s *Server) handleSeed(w http.ResponseWriter, r *http.Request) {
	unit := UnitName(RoleSeed, "h")
	owner, _, release, err := s.claimHostOwner("h")
	if err != nil {
		return
	}
	if r.Method == "POST" {
		defer release()
	}
	if _, err := s.jitOwnerGate(r.Context(), "h", unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
