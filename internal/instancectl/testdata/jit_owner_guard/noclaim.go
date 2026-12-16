package instancectl

// A gated starter that passes the gate with an owner it never claimed.
func (s *Server) startOneShot(w http.ResponseWriter, r *http.Request, role Role) {
	unit := UnitName(role, "h")
	if _, err := s.jitOwnerGate(r.Context(), "h", unit, jitOwner{}, wantNone, false); err != nil {
		return
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
