package instancectl

// A pre-start caller by name with no systemctl start in it.
func (s *Server) startRootfsCmd(ctx ctxT, hold *rootfsUnitHold, unit string) {
	files := func() { s.removeRootfsExe(unit, RoleCmd) }
	_ = s.removeRootfsUnitFilesOnce(ctx, hold, unit, unit, files)
}
