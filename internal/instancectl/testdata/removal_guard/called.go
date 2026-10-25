package instancectl

// The raw removal called directly, by a variable not named files.
func (s *Server) sweepGenLeftover(unit string) {
	cleanup := func() { s.removeRootfsGenFiles(unit) }
	if s.quiet(unit) {
		cleanup()
	}
}
