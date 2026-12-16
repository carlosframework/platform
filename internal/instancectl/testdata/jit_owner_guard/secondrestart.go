package instancectl

// An egress restarter with one properly held try-restart, then a second
// one after release() in the same block: the second runs unregistered
// (Astra re-review P2-8).
func (e *EgressAsserter) restartRunning(ctx context.Context, host, slice string, rep *EgressReport) error {
	for _, unit := range []string{"u"} {
		release, err := e.restartGate(ctx, host, unit)
		if err != nil {
			continue
		}
		_, _ = e.Systemctl(ctx, "try-restart", unit)
		release()
		_, _ = e.Systemctl(ctx, "try-restart", unit)
	}
	return nil
}
