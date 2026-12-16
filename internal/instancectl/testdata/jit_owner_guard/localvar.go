package instancectl

// A systemctl bound to a local variable and called through it: the
// literal verb is not at a Systemctl call, so the binding is refused.
func (s *Server) restartQuietly(ctx context.Context, unit string) error {
	run := s.Systemctl
	_, err := run(ctx, "restart", unit)
	return err
}
