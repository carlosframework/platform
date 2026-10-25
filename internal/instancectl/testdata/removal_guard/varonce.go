package instancectl

// The one-look proof reached after systemctl start through a var-bound
// closure, an alias of a tainted closure, and a method value.
func (s *Server) startRootfs(ctx ctxT, unit string) {
	files := func() { s.removeRootfsExe(unit, RoleRun) }
	hold, _ := s.holdRootfsUnit(ctx, unit)
	removeOnce := func() { _ = s.removeRootfsUnitFilesOnce(ctx, hold, unit, unit, files) }
	var fail = func(msg string) { removeOnce() }
	later := s.removeRootfsUnitFilesOnce
	if _, err := s.Systemctl(ctx, "start", unit); err != nil {
		fail("start")
		cleanup := removeOnce
		cleanup()
		_ = later(ctx, hold, unit, unit, files)
	}
}
