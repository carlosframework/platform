package host

import (
	"context"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/registry"
)

// runAgent's managed fleet steps (2b-2), extracted from runAgent for the
// code-health ratchet: same calls, same order, nothing read that runAgent
// did not read.

// agentAdmissionAtStart is runAgent's managed/BYO decision (RunAgent's,
// when it made one), made before any fatal group preflight and before any
// admission is armed, and this box's tenant admission. A managed box takes
// tenant admission from root alone (managedJoin), never reads group
// configuration and never builds fixed group admission: it gets its join
// and a nil admission. An identity that fails its checks or any group
// configuration is a refused join (every admission predicate closed, the
// agent and edge running). BYO: the group configuration is read and
// validated, and the fixed admission built, exactly as on main, a failure
// fatal as before. ctx is runAgent's agentCtx.
func agentAdmissionAtStart(ctx context.Context) (*managedJoin, *fixedAdmission) {
	startup := armedAgentStartup.Load()
	if startup == nil {
		s, err := decideAgentStartup(ctx, "/", hostenv.GroupConfigPath, os.Getenv, instancectl.NewClient(controlsock.Path), log.Printf)
		if err != nil {
			log.Fatal(err)
		}
		startup = &s
		armedAgentStartup.Store(startup)
	}
	if startup.join != nil {
		return startup.join, nil
	}
	groupBoot, err := loadGroupConfiguration(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	admission := newFixedAdmission(os.Getenv, lbhealth.Default)
	if err = configureGroupAdmission(ctx, admission, groupBoot); err != nil {
		log.Fatal(err)
	}
	return nil, admission
}

// managedAdmissionOr is the edge's tenant admission option: on a managed
// box the join's, bound to s and b (managedJoin.bind); otherwise wired, the
// fixed admission's (wireAgentAdmission), returned as it is.
func managedAdmissionOr(j *managedJoin, s *activator.Service, b *activator.ExecBackend, wired edge.RunOption) edge.RunOption {
	if j == nil {
		return wired
	}
	return j.bind(s, b)
}

// agentBootPass is runAgent's worker boot pass. A managed box runs it
// exactly once, when root admits it (now, if it already has), never while
// joining; a BYO box after its fixed admission opens, as on main.
func agentBootPass(ctx context.Context, j *managedJoin, admission *fixedAdmission, list func() ([]registry.Route, error), wake func(registry.Route) error) {
	if j != nil {
		j.whenAdmitted(func() {
			go runWorkerBootPassAfterAdmission(ctx, nil, list, wake)
		})
		return
	}
	runWorkerBootPassAfterAdmission(ctx, admission, list, wake)
}

// appendManagedProbe adds a managed box's readiness probe responder
// (managedProbeOption) to opts; a box with none keeps opts as they are.
func appendManagedProbe(opts []edge.RunOption, j *managedJoin) []edge.RunOption {
	if probeOption := managedProbeOption(j); probeOption != nil {
		opts = append(opts, probeOption)
	}
	return opts
}
