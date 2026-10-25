package instancectl

// A go statement in an owner and inside a proof literal, and a proof call
// after the hold's release.
func (s *Server) stopRootfs(ctx ctxT, unit string) error {
	hold, _ := s.tryHoldRootfsUnit(unit)
	err := s.removeRootfsUnitFiles(ctx, hold, unit, unit, func() {
		go s.removeRootfsFiles(unit)
	})
	hold.release()
	return s.removeRootfsUnitFiles(ctx, hold, unit, unit, func() { s.removeJITDropIn(unit) })
}

func (s *Server) tidy(ctx ctxT, hold *rootfsUnitHold, unit string) error {
	return s.removeRootfsUnitFilesWith(ctx, ctx, hold, unit, unit, 0, func() {
		go func() { s.removeRootfsFiles(unit) }()
	})
}
