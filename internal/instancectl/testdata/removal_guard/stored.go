package instancectl

// The raw removal stored: into a field, into a struct, into a map.
func (s *Server) stopRootfs(unit string) {
	files := func() { s.removeRootfsFiles(unit) }
	s.cleanup = files
	cleanup := func() { s.removeJITDropIn(unit) }
	pending := struct{ f func() }{f: cleanup}
	_ = pending
}
