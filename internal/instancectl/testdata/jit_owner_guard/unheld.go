package instancectl

// An egress restarter whose gate holds no registration across the
// try-restart: another owner's start can rewrite the drop-in in between.
func (e *EgressAsserter) restartRunning(ctx context.Context, host, slice string, rep *EgressReport) error {
	for _, unit := range []string{"u"} {
		if err := e.restartGate(ctx, host, unit); err != nil {
			continue
		}
		_, _ = e.Systemctl(ctx, "try-restart", unit)
	}
	return nil
}
