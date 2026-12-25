package console

import "context"

func (s *Server) registerClaimWorkers() {
	s.claimWorkers = map[string]func(context.Context){}
	for name, h := range map[string]func(context.Context){
		"StartHostReports":              s.StartHostReports,
		"StartAlertEngine":              s.StartAlertEngine,
		"StartGeoipJobs":                s.StartGeoipJobs,
		"StartClaimRecoveryPass":        s.StartClaimRecoveryPass,
		"StartEconomicsPass":            s.StartEconomicsPass,
		"StartInfraPass":                s.StartInfraPass,
		"StartScanPass":                 s.StartScanPass,
		"StartScanDrain":                s.StartScanDrain,
		"StartMediaPass":                s.StartMediaPass,
		"StartExpiryPass":               s.StartExpiryPass,
		"StartPlanLimitsPass":           s.StartPlanLimitsPass,
		"StartPlanGracePass":            s.StartPlanGracePass,
		"StartOperatorEmails":           s.StartOperatorEmails,
		"StartDomainPurchasePass":       s.StartDomainPurchasePass,
		"StartBillingSyncPass":          s.StartBillingSyncPass,
		"PublishPlansMarker":            s.PublishPlansMarker,
		"StartRunSweep":                 s.StartRunSweep,
		"StartSeedsPass":                s.StartSeedsPass,
		"StartLifetimesCutoverWatch":    s.StartLifetimesCutoverWatch,
		"StartLifetimeRecoveryPass":     s.StartLifetimeRecoveryPass,
		"StartIncarnationMigrationPass": s.StartIncarnationMigrationPass,
		"StartRelay":                    s.StartRelay,
		"StartMailEventPush":            s.StartMailEventPush,
		"StartDoorKeyResign":            s.StartDoorKeyResign,
		"StartInferencePublisher":       s.StartInferencePublisher,
		"StartEgressReport":             s.StartEgressReport,
		"ReportApexSquats":              s.ReportApexSquats,
		"LogPlacementDiscrepancies":     s.LogPlacementDiscrepancies,
		"PublishMovesConsole":           s.publishMovesConsoleWorker,
		"FleetRelabel":                  s.StartFleetRelabel,
		"ManagedFleets":                 s.StartManagedFleets,
		"ManagedOrphanSweep":            s.StartManagedOrphanSweep,
		"LinkSync":                      s.linkSyncLoop,
		"SigninAttemptSweep":            s.StartSigninAttemptSweep,
		"SigninRevocationSweep":         s.StartSigninRevocationSweep,
		"SigninDrain":                   s.StartSigninDrain,
		"SigninRenew":                   s.StartSigninRenew,
		"SigninFinish":                  s.StartSigninFinish,
		"IconFinder":                    s.StartIconFinder,
	} {
		s.jobs.declare(name)
		e := claimEntry{Kind: "worker", Pattern: name, Handler: claimHandlerName(h)}
		s.claimEntries.add(e)
		if !s.cfg.HostClaim {
			s.claimWorkers[name] = h
			continue
		}
		s.claimWorkers[name] = func(ctx context.Context) { h(context.WithValue(ctx, claimEntryKey{}, e)) }
	}
	// The request jobs are Not run yet until a request runs them.
	for _, name := range requestJobs {
		if requestJobOn(s.cfg, name) {
			s.jobs.declare(name)
		}
	}
}

// publishMovesConsoleWorker is PublishMovesConsole as a recorded worker. The
// method logs its own failure (it is best-effort and the console serves
// regardless), so the worker drops the returned error. It is a no-op with the
// moves switch off and no secrets key, and then records no run, so the job
// drops off the operator pages' list (RunClaimWorker).
func (s *Server) publishMovesConsoleWorker(ctx context.Context) {
	if !s.publishesConsoleRecord() {
		return
	}
	_ = s.jobs.Run(ctx, "PublishMovesConsole", s.PublishMovesConsole)
}

func (s *Server) RunClaimWorker(ctx context.Context, name string) {
	h, ok := s.claimWorkers[name]
	if !ok {
		panic("unregistered console worker: " + name)
	}
	h(ctx)
	// A worker that returns without ever running (nothing to do on this
	// deployment) drops off the operator pages' job list.
	s.jobs.exited(name)
}
