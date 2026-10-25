package instancectl

// The one-look proof outside the start paths, and in one after its start.
func (s *Server) abandonUnit(ctx ctxT, hold *rootfsUnitHold, unit string, files func()) {
	_ = s.removeRootfsUnitFilesOnce(ctx, hold, unit, unit, files)
}

func (s *Server) startRootfs(ctx ctxT, unit string) {
	files := func() { s.removeRootfsExe(unit, RoleRun) }
	hold := s.holdRootfsUnit(unit)
	removeOnce := func() { _ = s.removeRootfsUnitFilesOnce(ctx, hold, unit, unit, files) }
	fail := func(msg string) { removeOnce() }
	if _, err := s.Systemctl(ctx, "start", unit); err != nil {
		fail("start")
		return
	}
	_ = s.removeRootfsUnitFilesOnce(ctx, hold, unit, unit, files)
}
