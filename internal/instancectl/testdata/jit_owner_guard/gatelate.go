package instancectl

// A gated starter that passes the gate only after systemctl start.
func (s *Server) startOneShot(w http.ResponseWriter, r *http.Request, role Role) {
	unit := UnitName(role, "shop.example.com")
	_, _ = s.Systemctl(r.Context(), "start", "--no-block", unit)
	_, _ = s.jitOwnerGate(r.Context(), "shop.example.com", unit, jitOwner{}, wantNone, false)
}
