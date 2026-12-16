package instancectl

// A gated starter that claims the owner but releases it only on the
// success path: a refusal in between leaves the registration held.
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	unit := UnitName(RoleRun, "h")
	owner, _, release, err := s.claimHostOwner("h")
	if err != nil {
		return
	}
	if _, err := s.jitOwnerGate(r.Context(), "h", unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
	release()
}
