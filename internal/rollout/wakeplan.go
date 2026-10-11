package rollout

import (
	"context"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// wakeBook is the failure book's read half the planner needs.
type wakeBook interface {
	Blocks(acct, app, build, host string, served bool) bool
	HeldDown(acct, app, build, host string) bool
	HoldRanOn(host string) (HoldRan, bool)
}

// holdRanFor is host's hold-ran marker when it is one of (acct, app)'s: a
// marker left by another app's route under the same host name says nothing
// about this one's database.
func holdRanFor(b wakeBook, acct, app, host string) (HoldRan, bool) {
	h, ok := b.HoldRanOn(host)
	if !ok || h.Account != acct || h.App != app {
		return HoldRan{}, false
	}
	return h, true
}

type wakeInputs struct {
	Route  registry.Route
	OptDir string
	Policy AppPolicy
	Book   wakeBook
	// Demand is the canonical check for an adoption (spec §4.2), returning a
	// digest always. An error is a staging refusal: the staged file is
	// missing or is not the release's artifact.
	Demand func(version, stagedPath string) (demand, digest string, err error)
}

// HeldDownRefusal is the wake refusal for an instance where build failed in
// hold mode (spec §6.4, §8.3). It reaches the member's "wake failed" event,
// so it names the build only. A box that declined CARLOS_SWAP=overlap but
// honours the failure records refuses with the same words (internal/host).
func HeldDownRefusal(build string) string {
	return fmt.Sprintf("build %s failed in hold mode on this instance, so it stays down until you roll back or retry the build", build)
}

// decideWake is spec §8.2's "when the wake picks a build", as a pure
// function. The installed build (root's stamp) boots unless a failure record
// holds it for this instance, in which case the good build boots from its
// staged path with its retained identity, and nothing is repointed. A build
// this instance has never served is a first wake; in overlap mode it carries
// the good build as its fallback. A build that failed in hold mode on this
// instance refuses the wake: nothing falls back automatically once a hold
// build has run against the database (spec §6.4, §8.3). An instance with no
// good build is never refused by a record alone (spec §8.5). An error is a
// staging refusal for the caller to report.
func decideWake(in wakeInputs) (activator.WakePlan, error) {
	rt := in.Route
	acct, app, host := release.RouteAccount(rt), rt.App, rt.Host
	installed := rt.Version
	if installed == "" {
		// Plan installs a cold host first; a plan for a host with nothing
		// installed refuses rather than let the live link run unplanned.
		return activator.WakePlan{Refuse: "no build is installed for this instance yet"}, nil
	}
	hasGood := rt.GoodVersion != "" && rt.GoodDigest != ""
	good := release.StagedIdentity{Version: rt.GoodVersion, StagedPath: release.VersionPath(in.OptDir, acct, rt.GoodVersion, app),
		Digest: rt.GoodDigest, Demand: rt.GoodDemand}
	recovery := activator.WakePlan{Boot: good, Mode: RecoveryMode(in.Policy, good.Demand)}
	if in.Book.HeldDown(acct, app, installed, host) {
		return activator.WakePlan{Refuse: HeldDownRefusal(installed)}, nil
	}
	if mark, ok := holdRanFor(in.Book, acct, app, host); ok {
		return decideHoldRan(in, mark, hasGood, recovery)
	}
	if hasGood && installed == rt.GoodVersion {
		return recovery, nil
	}
	// A record holds the installed build for this instance: boot the good
	// build instead. With no good build (every instance, until it first
	// serves after the upgrade) there is nothing to fall back to, which is
	// today's behaviour and not a regression (spec §8.5, §8.2): the wake
	// plans the installed build as a first wake with no fallback, as it
	// would had no record been written. Refusing it would turn one
	// sibling's failure into an outage for every sleeping sibling. A
	// hold-down was refused above and stays refused (spec §6.4).
	if hasGood && in.Book.Blocks(acct, app, installed, host, false) { // rolloutsim:M5
		return recovery, nil
	}
	path := release.VersionPath(in.OptDir, acct, installed, app)
	demand, digest, err := in.Demand(installed, path)
	if err != nil {
		if hasGood {
			return recovery, err
		}
		return activator.WakePlan{Refuse: fmt.Sprintf("build %s is not staged correctly on this box", installed)}, err
	}
	mode := AttemptMode(in.Policy, demand)
	plan := activator.WakePlan{Boot: release.StagedIdentity{Version: installed, StagedPath: path, Digest: digest, Demand: demand},
		Mode: mode, FirstWake: true}
	if hasGood && mode == activator.ModeOverlap {
		plan.Fallback = &good // rolloutsim:M6
	}
	return plan, nil
}

// decideHoldRan is decideWake for an instance with a hold-ran marker (final
// review wave 2, N2; spec §6.4: once a hold build has executed against an
// instance's database, nothing falls back automatically on that instance).
// The good build never boots in place of the installed build, as a
// recovery or as a fallback:
//   - the installed build is the marked build: it boots, in hold mode with
//     no fallback, even when a sibling's failure record blocks it for the
//     instance's siblings, and its failure here is a hold-down;
//   - the installed build is the good build (an explicit rollback): it is
//     what was installed, not a fallback, so it boots as an ordinary wake;
//   - the installed build is another build held for the instance (a record
//     that would send the wake to the good build): the wake is refused, and
//     the instance stays down until a retry or a newer build;
//   - any other installed build boots as a first wake with no fallback.
//
// The hold-down refusal above this call still comes first. The refusal
// words are HeldDownRefusal's for the marked build: no new member text.
func decideHoldRan(in wakeInputs, mark HoldRan, hasGood bool, recovery activator.WakePlan) (activator.WakePlan, error) {
	rt := in.Route
	acct, app, host := release.RouteAccount(rt), rt.App, rt.Host
	installed := rt.Version
	switch {
	case installed == mark.Build:
		// Planned below, whatever record blocks it for the siblings.
	case hasGood && installed == rt.GoodVersion:
		return recovery, nil
	case hasGood && in.Book.Blocks(acct, app, installed, host, false):
		return activator.WakePlan{Refuse: HeldDownRefusal(mark.Build)}, nil
	}
	path := release.VersionPath(in.OptDir, acct, installed, app)
	demand, digest, err := in.Demand(installed, path)
	if err != nil {
		// A staging refusal cannot boot the good build instead here, as it
		// does for an instance with no marker: that would be the fallback.
		return activator.WakePlan{Refuse: fmt.Sprintf("build %s is not staged correctly on this box", installed)}, err
	}
	mode := AttemptMode(in.Policy, demand)
	if installed == mark.Build {
		mode = activator.ModeHold
	}
	return activator.WakePlan{Boot: release.StagedIdentity{Version: installed, StagedPath: path, Digest: digest, Demand: demand},
		Mode: mode, FirstWake: true}, nil
}

// Plan is the activator's Planner (spec §8.2). It is called without
// activator.Service.mu held, before the wake's lease. It also snapshots the
// instance's delivered config revision into the plan (WakePlan.ConfigRev).
// The wake's spawn reads the config file after this moment, so activating
// that revision when the wake is healthy (OnGen, from the revision its
// event carries) can only under-claim, which costs one more config attempt,
// never a missed one.
//
// Every plan gets a token of its own (WakePlan.Token, final review F4),
// taken before anything is registered for it. The activator carries it
// onto every event of the wake, and OnGen acts on a host's wake state
// (Manager.planned, observing, the config activation) only for the token
// that state belongs to, so a late event of an older wake never touches a
// newer one's.
//
// A Refuse text reaches the member's "wake failed" event (the activator's
// wake error), so it names builds only, never an error's text.
//
// Every plan for a managed host, refused or not, replaces the host's entry
// in Manager.planned, so prune keeps the failure record of a first wake's
// build until that wake is over. The installed build is registered there
// before the planner's slow reads (planRow), so a Pass that runs while they
// do keeps a record they could no longer see.
//
// The row is read again after those reads. A Pass whose snapshot preceded
// the registration could have pruned the build's record only if no route
// installed the build when that Pass listed them, so this host's row had
// already moved off it, and the read after the registration sees that. Such
// a plan is made once more against the fresh row. A row that moves again
// during the replan refuses the wake rather than chase the row: two installs
// inside one plan are installs still landing, and the activator's next wake
// plans against whatever settled.
func (m *Manager) Plan(ctx context.Context, rt registry.Route) (plan activator.WakePlan) {
	if !Managed(rt) {
		return activator.WakePlan{}
	}
	tok := m.newWakeToken(rt.Host)
	defer func() {
		plan.Token = tok
		m.notePlanned(rt, plan, tok)
	}()
	if m.attemptRunning(rt.Host) {
		// The instance's attempt has not reported yet (spec §6.4, §8.1): a
		// hold that went down, or a swap whose entry stopped under it, is
		// recorded by done() before anything wakes the instance, so no wake
		// can boot the good build ahead of a hold-down record.
		return activator.WakePlan{Refuse: "this instance is still moving to another build"}
	}
	if rt.Version == "" {
		// A cold managed host (spec §6.4, §8.4): its build is installed and
		// stamped first, and the wake is planned against that installed
		// identity, with its failure records and its first-wake canary.
		// Nothing managed ever runs through an empty plan: the live-link
		// wake would materialize the channel head and exec it unplanned.
		if m.d.Materialize == nil {
			return activator.WakePlan{Refuse: "no build is installed for this instance yet"}
		}
		if err := m.d.Materialize(ctx, rt.Host); err != nil {
			m.d.Logf("rollout: %s: install before its wake: %v", rt.Host, err)
			return activator.WakePlan{Refuse: "its build could not be installed"}
		}
		fresh, err := m.d.Routes.Get(rt.Host)
		if err != nil || fresh == nil || fresh.Version == "" {
			if err != nil {
				m.d.Logf("rollout: %s: read the row after its install: %v", rt.Host, err)
			}
			return activator.WakePlan{Refuse: "no build is installed for this instance yet"}
		}
		rt = *fresh
	}
	for again := false; ; again = true {
		plan = m.planRow(ctx, rt, tok)
		fresh, err := m.d.Routes.Get(rt.Host)
		if err != nil || fresh == nil {
			// Nothing confirms the row the plan was made against, so nothing
			// may boot from it: the same answer as an unreadable row after a
			// cold install.
			if err != nil {
				m.d.Logf("rollout: %s: read the row after its plan: %v", rt.Host, err)
			}
			return activator.WakePlan{Refuse: "no build is installed for this instance yet"}
		}
		if fresh.Version == rt.Version {
			return plan
		}
		if again {
			m.d.Logf("rollout: %s: its installed build moved twice while its wake was planned (%s, now %s); refusing the wake", rt.Host, rt.Version, fresh.Version)
			return activator.WakePlan{Refuse: "no build is installed for this instance yet"}
		}
		m.d.Logf("rollout: %s: its installed build moved from %s to %s while its wake was planned; planning again", rt.Host, rt.Version, fresh.Version)
		rt = *fresh
	}
}

// planRow is one plan against rt (Plan's body, after the cold install), for
// the plan whose token is tok. It registers rt's installed build as the
// host's in-flight planned build before any slow read (the policy, the
// book's reading in decideWake, the canonical demand, the failing pointer);
// Plan's deferred notePlanned replaces or clears that entry with what the
// plan finally boots.
func (m *Manager) planRow(ctx context.Context, rt registry.Route, tok uint64) activator.WakePlan {
	m.notePlanning(rt, tok)
	acct, app := release.RouteAccount(rt), rt.App
	in := wakeInputs{Route: rt, OptDir: m.d.OptDir, Policy: m.policies.get(ctx, acct, app), Book: m.d.Book,
		Demand: func(ver, path string) (string, string, error) {
			// The same reading an adoption attempt gets (resolve): only a
			// staging fault is an error, and anything unverifiable is hold.
			return m.stagedDemand(ctx, rt, ver, path)
		}}
	// The delivered revision now, before the wake's spawn reads the file.
	// It travels with the plan and comes back on the wake's events, so no
	// later plan for the host can change what this wake activates.
	m.mu.Lock()
	rev := m.track(rt.Host).delivered
	m.mu.Unlock()
	plan, err := decideWake(in)
	plan.ConfigRev = rev
	if err != nil {
		m.stagingRefused(rt, rt.Version, err)
	}
	if plan.FirstWake && plan.Boot.Version != "" {
		// Read now, before the wake runs, so a failure of the build is
		// published with no blocking read (buildFailed, spec §8.1).
		plan.FailedUnder = m.failedUnder(rt, plan.Boot.Version)
	}
	if plan.Boot.StagedPath != "" {
		plan.Check = m.planCheck(rt, plan)
	}
	return plan
}

// planCheck is a plan's selection gate (WakePlan.Check), asked by the
// activator at each planned exec, after the lease and the restore (spec
// §7.4, §8.1–8.4): a first wake's build that a failure record now holds for
// this instance (a sibling's failure since the plan, or a hold-down) may not
// boot. The good build always may: it is what a held build falls back to.
// An instance with no good build is refused only by a hold-down: a record
// alone would not move it onto anything, and it has no fallback by design
// until it first serves (spec §8.5), so refusing it would be an outage.
//
// A hold-ran marker (final review wave 2, N2), set since the plan or
// before it, applies decideHoldRan's rule at the exec: the marked build may
// boot unless it is held down there, whatever record blocks it for the
// siblings, and the good build may not boot in place of another installed
// build, as a recovery, a fallback or an untried first wake's stand-in.
// The book is in memory; nothing here blocks.
func (m *Manager) planCheck(rt registry.Route, plan activator.WakePlan) func(build string) error {
	acct, app, host := release.RouteAccount(rt), rt.App, rt.Host
	boot := plan.Boot.Version
	hasGood := rt.GoodVersion != "" && rt.GoodDigest != ""
	// The texts reach the member's "wake failed" event (memberSafeWakeReason
	// passes a planned wake's error through).
	held := func(build string) error {
		return fmt.Errorf("build %s failed on this box while this instance was starting, so it was not started", build)
	}
	return func(build string) error {
		if mark, ok := holdRanFor(m.d.Book, acct, app, host); ok {
			switch {
			case build == mark.Build:
				if m.d.Book.HeldDown(acct, app, build, host) {
					return held(build)
				}
				return nil
			case hasGood && build == rt.GoodVersion && rt.Version != rt.GoodVersion:
				return errors.New(HeldDownRefusal(mark.Build))
			}
		}
		if !plan.FirstWake || build != boot {
			return nil
		}
		if m.d.Book.HeldDown(acct, app, build, host) || (hasGood && m.d.Book.Blocks(acct, app, build, host, false)) {
			return held(build)
		}
		return nil
	}
}

// attemptRunning reports whether host has an attempt in flight: admitted
// and not yet finished by done().
func (m *Manager) attemptRunning(host string) bool {
	s := m.schedulerOf(host)
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.q.hosts[host]
	return h != nil && h.running != nil
}

// OnGen is the activator's OnGen: a planned wake's outcome (spec §6.4, §8.2,
// §8.5). A healthy wake records the serving build and activates the config
// it started with; a first wake becomes the good build only once it has
// survived its 10 s; a failed one goes through the cohort-failure
// transition, held down when it was a hold build. It is never called with
// activator.Service.mu held (emitGen), which served and publishServing need:
// they take goodMu and call back into Current.
//
// The host's wake state is the event's only when the token matches (final
// review F4): the planned entry and the observation each end only by an
// event carrying their own token, and only the host's newest wake (the
// token of its last plan) opens an observation or activates a config
// revision, the one its event carries. A late event of an older wake (an
// observer's delayed GenCancelled, say) leaves a newer wake's registration,
// observation and config alone. What an event says about its build is
// still acted on whoever's it is: a failure is recorded, and a serving or
// good build is published only while its generation is the one the
// activator serves (acknowledged). A token of zero matches nothing.
func (m *Manager) OnGen(ev activator.GenEvent) {
	rt := ev.Route
	m.mu.Lock()
	newest := ev.Token != 0 && m.wakeTok[rt.Host] == ev.Token
	// The wake has an outcome: its build is no longer only planned, so its
	// failure record need not outlive the install for its sake.
	if w, ok := m.planned[rt.Host]; ok && ev.Token != 0 && w.token == ev.Token {
		delete(m.planned, rt.Host)
	}
	switch {
	case ev.Kind == activator.GenHealthy && ev.FirstWake:
		if newest {
			m.observing[rt.Host] = ev.Token
		}
	case ev.Kind != activator.GenHealthy:
		// GenSettled, GenFailed, GenFellBack and GenCancelled (an
		// intentional stop ended the observation with no verdict) all close
		// the observation their wake opened. The switch below has no
		// recording arm for GenCancelled, so a cancelled observation records
		// nothing (spec §6.4).
		if tok, ok := m.observing[rt.Host]; ok && ev.Token != 0 && tok == ev.Token {
			delete(m.observing, rt.Host)
		}
	}
	m.mu.Unlock()
	defer m.changed() // after the event's own work, with no lock held
	switch ev.Kind {
	case activator.GenHealthy:
		// A wake that is not a first wake includes the good build booted
		// untried under Task 9's verdict floor: an ordinary wake of the good
		// build, recorded as served, with nothing against the build it skipped.
		if !ev.FirstWake {
			m.served(rt.Host, ev.Gen)
		}
		// A first wake is published when it settles: until then the
		// activator hides it (Current), so it is not yet acknowledged.
		m.wakeConfigActivated(rt.Host, ev.Token, ev.ConfigRev)
	case activator.GenSettled:
		m.served(rt.Host, ev.Gen)
	case activator.GenFellBack:
		// The failure hold first (spec §8.1): nothing that reads the
		// serving build or the active config may see the fallback before the
		// failed build is held.
		m.buildFailed(rt, ev)
		m.publishServing(rt.Host, ev.Gen)
		m.wakeConfigActivated(rt.Host, ev.Token, ev.ConfigRev)
		m.emit(rt, EvFallbackServed, "warn", textFallback(ev.Failed.Version, ev.Gen.Build))
	case activator.GenFailed:
		m.buildFailed(rt, ev)
	case activator.GenCancelled:
		// An intentional stop ended the first wake's observation, or the
		// wake's lifecycle ended it after its build ran (spec §6.4): no
		// verdict on the build, so nothing is recorded or published. A hold
		// build that ran leaves the instance's hold-ran marker (final review
		// wave 2, N2): its database may be the build's now, so the next wake
		// must not boot the good build. A fact about the instance, like a
		// failure, so it is not token-scoped.
		if ev.Executed && ev.FirstWake && ev.Mode == activator.ModeHold && ev.Gen.Build != "" {
			mark := HoldRan{Account: release.RouteAccount(rt), App: rt.App, Build: ev.Gen.Build}
			if err := m.d.Book.MarkHoldRan(rt.Host, mark); err != nil {
				m.d.Logf("rollout: %s: write hold-ran marker for %s: %v (held in memory)", rt.Host, mark.Build, err)
			}
		}
	}
}

// wakeConfigActivated is configActivated for a planned wake's event (final
// review wave 2, N3): the revision activates only while tok is still the
// host's newest wake token, and that check and the activation are one
// critical section of m.mu. A check made earlier (OnGen's newest) can go
// stale while the event does its other work (served's registry write): a
// newer wake could plan and activate its own revision meanwhile, and this
// older one would then put its revision back. The held ack is written, and
// the queue's pending config attempt cleared, after the lock is released.
func (m *Manager) wakeConfigActivated(host string, tok uint64, rev string) {
	if rev == "" || tok == 0 {
		return
	}
	m.mu.Lock()
	if m.wakeTok[host] != tok {
		m.mu.Unlock()
		return
	}
	write, _ := m.track(host).activate(rev)
	m.mu.Unlock()
	m.activationDone(host, rev, write)
}

// buildFailed is a failed first wake's cohort-failure transition (spec
// §8.1, §8.2 step 4).
func (m *Manager) buildFailed(rt registry.Route, ev activator.GenEvent) {
	// No blocking read before the record (spec §8.1): the failing pointer's
	// PromotedAt was read when the wake was planned (WakePlan.FailedUnder).
	rec := FailureRecord{Account: release.RouteAccount(rt), App: rt.App, Build: ev.Failed.Version, Host: rt.Host,
		Cause: string(activator.CauseRelease), Mode: string(ev.Mode), Reason: ev.Reason,
		PromotedAt: ev.FailedUnder, At: m.d.Now()}
	if rec.PromotedAt.IsZero() {
		// No pointer named the build when the wake was planned: the
		// failure's own time, so only a pointer signed after it clears the
		// record (as done() does for an attempt).
		rec.PromotedAt = rec.At
	}
	if ev.Mode == activator.ModeHold {
		// A hold build executed against this instance's database: nothing
		// falls back on it automatically (spec §6.4, §8.3).
		rec.HeldDown = []string{rt.Host}
	}
	s := m.schedulerOf(rt.Host)
	if s == nil {
		if _, err := m.d.Book.Record(rec); err != nil {
			m.d.Logf("rollout: write failure record %s: %v (held in memory)", rec.Build, err)
		}
		return
	}
	m.cohortFailed(s, rt, rec)
}
