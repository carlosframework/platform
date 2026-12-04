package host

import (
	"crypto/ed25519"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// rootPassSetup is what the root adoption pass builds for its release pass:
// D3's proof root (proofroot.go), the root history it opened, and the
// pass's options. Each release pass builds its own, at its own start, and
// closes it after: the stage pass's early pass over new exec instances
// (#1582, stageNewFirst) and the full pass, which builds it where it always
// has, after the capability converge. Nothing built for one is used by the
// other, so each decides its root history requirement when it starts.
type rootPassSetup struct {
	pr      proofRoot
	history *release.RootHistoryPass
	// historyErr is configureRootProof's error (the root census unreadable,
	// or root history that would not open): logged, as the full pass has
	// always logged it before going on. The early pass refuses a setup
	// that has one (stageNewFirst).
	historyErr error
	opts       []release.PassOption
}

// close closes the root history the setup opened, if any.
func (s *rootPassSetup) close() {
	if s != nil && s.history != nil {
		s.history.History.Store.Close()
	}
}

// rootPassParts are the root pass's own pieces the setup is built from.
type rootPassParts struct {
	observer proofObserver
	reg      *registry.Registry
	store    release.Store
	pub      ed25519.PublicKey
	hourly   bool // carlos-adopt.service: the canary nag, and proofRoot.hourly
	checks   rootRestartChecks
	pins     release.PinSource
	settled  func(registry.Route) error
	gate     func() error
	writes   hostwrite.Config
	updates  []release.RootUpdateOpener
}

// buildRootPass is RunAdopt's setup, moved here unchanged from its body
// (#1582) so the stage pass's early pass builds the very options and gates
// the full pass does. An error is the root adoption options' (the root
// census unreadable), which ends the full pass, as it always has.
func buildRootPass(p rootPassParts) (*rootPassSetup, error) {
	s := &rootPassSetup{pr: proofRoot{
		obs: p.observer, reg: p.reg, store: p.store, bakeDir: dataDir(),
		healthyDir: release.RootHealthyDir, policyPath: release.ProofPolicyPath,
		readKey: readProvingKey, hourly: p.hourly, logf: log.Printf,
	}}
	history, err := configureRootProof(&s.pr, p.checks, func() (*release.RootHistoryPass, error) {
		return openRootHistory(p.store, release.OptDir())
	})
	if err != nil {
		log.Printf("adopt: %v", err)
		s.historyErr = err
	} else if history != nil {
		s.history = history
		linkRootHistory(history, p.checks, release.OptDir(), os.Getenv)
	}
	recovery := productionNamedUnitRecovery(p.store, p.pub, release.OptDir(), p.writes)
	recovery.gate = p.gate
	opts := []release.PassOption{release.WithRootGenerationPins(p.pins), release.WithCapabilities(productionClaimCapsOps(caps.Ops{}, p.checks.allowLegacy)), release.BakeDir(dataDir()), release.WithRestartAttemptSettled(p.checks.finish),
		release.WithRunningVersion(p.checks.runningVersion),
		release.WithSelectedRestarts(
			managedGateCallback(p.gate, rootSelectedRestart(p.reg, systemdUnits{}, release.OptDir(), os.Getenv, p.settled, p.checks, false)),
			managedGateCallback(p.gate, rootSelectedRestart(p.reg, systemdUnits{}, release.OptDir(), os.Getenv, nil, p.checks, true))),
		release.WithStartUnit(managedGateErr(p.gate, rootStartRoute(p.reg, release.OptDir(), p.checks))), release.WithHostWrites(p.writes),
		release.WithDigestRatchet(pointerRatchet(true, release.OptDir(), dataDir(), os.Getenv)),
		release.WithRollbackRestart(managedGateErr(p.gate, rollbackUnitRestart(p.reg, systemdUnits{}, release.OptDir(), os.Getenv, p.checks))),
		// D3's gate: a fresh gate per root pass, so the policy file is read
		// at the start of this pass (BeginPass) like every other. Healthy
		// history is root-owned; diagnostic refusals still use BakeDir.
		release.WithProofGate(release.NewRootProofGate(release.ProofPolicyPath, dataDir())),
		// Settings spec §4.3: root alone resolves install requests and
		// writes /opt/carlos/consumed/<host>, before it stages.
		updatesPassOption(dataDir(), true, p.updates...)}
	opts, err = rootAdoptionOptions(opts, p.checks, history, func() release.PassOption { return recovery.passOption(p.reg, p.checks, os.Getenv) })
	if err != nil {
		s.close()
		return nil, err
	}
	if p.hourly {
		opts = append(opts, release.NagExpiredCanaries(os.Stdout))
	}
	s.opts = opts
	return s, nil
}
