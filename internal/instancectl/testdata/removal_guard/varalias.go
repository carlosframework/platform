package instancectl

// Astra's round-5 counterexample: the alias through a var declaration.
func (s *Server) stopRootfs(unit string) {
	files := func() { s.removeRootfsFiles(unit) }
	var run = files
	run()
}
