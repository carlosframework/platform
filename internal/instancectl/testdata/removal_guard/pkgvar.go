package instancectl

// A package-level func literal is a body too.
var sweepAll = func(s *Server, unit string) {
	s.removeRootfsFiles(unit)
}
