package instancectl

// A removal literal, handed to the proof, but in a function that is not a
// removal owner.
func (s *Server) tidy(ctx ctxT, hold *rootfsUnitHold, unit string) error {
	return s.removeRootfsUnitFiles(ctx, hold, unit, unit, func() { s.removeRootfsFiles(unit) })
}
