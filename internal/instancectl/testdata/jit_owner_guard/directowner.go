package instancectl

// A gated starter that reads the owner directly: nothing registers it, so
// a different owner's start could overlap this one.
func (s *Server) handleSeed(w http.ResponseWriter, r *http.Request) {
	unit := UnitName(RoleSeed, "h")
	owner, _ := s.hostOwner("h")
	if _, err := s.jitOwnerGate(r.Context(), "h", unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
