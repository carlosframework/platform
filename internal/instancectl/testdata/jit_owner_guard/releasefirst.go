package instancectl

// A gated starter that defers its release but also calls it before the
// start: release is idempotent, so the start runs unregistered (Astra
// re-review P2-8).
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	unit := UnitName(RoleRun, "h")
	owner, _, release, err := s.claimHostOwner("h")
	if err != nil {
		return
	}
	defer release()
	release()
	if _, err := s.jitOwnerGate(r.Context(), "h", unit, owner, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
