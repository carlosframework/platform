package instancectl

// A start whose verb travels in an argument slice: the guard cannot read
// it, so the forwarding itself is refused outside jitForwardingSites.
func (s *Server) wakeUnit(ctx context.Context, unit string) error {
	args := []string{"start", unit}
	_, err := s.Systemctl(ctx, args...)
	return err
}
