package instancectl

// A remover called directly in an owner, outside any literal.
func (s *Server) stopRootfs(unit string) {
	s.removeRootfsExe(unit, RoleRun)
}
