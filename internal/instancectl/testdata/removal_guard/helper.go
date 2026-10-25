package instancectl

// The raw removal handed to a helper that is not a proof function.
func (s *Server) startRootfs(ctx ctxT, unit string) {
	files := func() { s.removeWorkerFiles(unit) }
	s.Systemctl(ctx, "start", unit)
	s.rootfsPlaced(ctx, nil, unit, unit, false, true, files)
}
