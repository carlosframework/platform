package instancectl

// A gated starter that starts its unit without passing the gate.
func (s *Server) handleSeed(w http.ResponseWriter, r *http.Request) {
	unit := UnitName(RoleSeed, "shop.example.com")
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
