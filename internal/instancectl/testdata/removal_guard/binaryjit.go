package instancectl

// A binary start's gate removing the jit drop-in through the rootfs
// remover: removeJITDropIn is best-effort and the rootfs proof's, so a
// binary path must use clearBinaryJITDropIn (strict) instead.
func (s *Server) jitOwnerGate(ctx ctxT, host, unit string, o jitOwner, want jitWant, stale bool) (bool, error) {
	changed := s.removeJITDropIn(unit)
	return changed, nil
}
