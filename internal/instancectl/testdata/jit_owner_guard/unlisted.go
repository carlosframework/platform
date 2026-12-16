package instancectl

// A new start site on no list, gate or no gate: a restart of the run unit.
func (s *Server) restartRun(ctx context.Context, host string) error {
	unit := UnitName(RoleRun, host)
	if _, err := s.jitOwnerGate(ctx, host, unit, jitOwner{}, wantNone, false); err != nil {
		return err
	}
	_, err := s.Systemctl(ctx, "restart", unit)
	return err
}
