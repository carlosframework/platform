package instancectl

// A gated starter whose gate runs only under a condition, followed by an
// unconditional start.
func (s *Server) startGen(w http.ResponseWriter, r *http.Request, req request, owner jitOwner, ownerErr error, jit bool) {
	unit := GenUnitName(req.host, req.gen)
	if jit {
		if _, err := s.jitOwnerGate(r.Context(), req.host, unit, owner, wantJIT, false); err != nil {
			return
		}
	}
	_, _ = s.Systemctl(r.Context(), "start", unit)
}
