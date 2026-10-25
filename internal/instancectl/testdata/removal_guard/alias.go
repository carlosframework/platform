package instancectl

// Astra's counterexample: the removal literal escapes through an alias.
func (s *Server) stopRootfs(unit string) {
	files := func() { s.removeRootfsFiles(unit) }
	run := files
	run()
}
