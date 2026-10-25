package instancectl

// A removal literal that is neither a proof argument nor bound: handed to
// another function.
func (s *Server) handleSweep(unit string) {
	s.later(func() { s.removeWorkerFiles(unit) })
}
