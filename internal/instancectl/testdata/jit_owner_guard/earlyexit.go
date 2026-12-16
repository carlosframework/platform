package instancectl

// An egress restarter that holds the registration but can leave the loop
// iteration between its gate and its release.
func (e *EgressAsserter) restartRunning(ctx context.Context, host, slice string, rep *EgressReport) error {
	for _, unit := range []string{"u"} {
		release, err := e.restartGate(ctx, host, unit)
		if err != nil {
			continue
		}
		if e.RestartAllowed != nil {
			continue
		}
		_, _ = e.Systemctl(ctx, "try-restart", unit)
		release()
	}
	return nil
}
