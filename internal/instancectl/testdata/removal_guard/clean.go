package instancectl

import "os"

// A well-formed owner: the raw removal bound to a variable, used only as a
// proof argument; the one-look proof before systemctl start, directly and
// through fail; a removal literal handed straight to a proof call.
func (s *Server) startRootfs(ctx ctxT, unit string) {
	var files func()
	files = func() { s.removeRootfsExe(unit, RoleRun) }
	hold := s.holdRootfsUnit(unit)
	defer hold.release()
	remove := func(extra ...string) error { return s.removeRootfsUnitFiles(ctx, hold, unit, unit, files, extra...) }
	removeOnce := func() { _ = s.removeRootfsUnitFilesOnce(ctx, hold, unit, unit, files) }
	fail := func(msg string) { removeOnce() }
	if err := s.ensure(); err != nil {
		fail("exe")
		return
	}
	if _, err := s.Systemctl(ctx, "start", unit); err != nil {
		s.abandonUnit(ctx, nil, unit, unit, "start", remove)
		return
	}
	s.rootfsPlaced(ctx, nil, unit, unit, false, true, remove)
}

func (s *Server) stopRootfs(ctx ctxT, unit string) error {
	hold, ok := s.tryHoldRootfsUnit(unit)
	if !ok {
		return errRootfsUnitInFlight(unit)
	}
	defer hold.release()
	return s.removeRootfsUnitFiles(ctx, hold, unit, unit, func() { s.removeRootfsFiles(unit) })
}

func (s *Server) removeRootfsExe(key string, role Role) {
	_ = os.RemoveAll(key)
}

func removeEntry(p string) (bool, error) {
	return true, os.Remove(p)
}
