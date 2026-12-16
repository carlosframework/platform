package instancectl

// A new starter whose verb is not a literal: the guard cannot read it, so
// the call is an indirect use, refused outside jitForwardingSites (Astra
// re-review P2-4).
func (s *Server) restartSomething(ctx context.Context, unit string) error {
	verb := "start"
	_, err := s.Systemctl(ctx, verb, unit)
	return err
}
