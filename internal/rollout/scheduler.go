package rollout

import (
	"context"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
)

// scheduler is one app's goroutine (spec §6.1). It runs off the agent's
// tick, so a slow rollout never delays the tick or another app.
type scheduler struct {
	m    *Manager
	key  appKey
	mu   sync.Mutex
	q    *appQueue
	kick chan struct{}
}

func (s *scheduler) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// newest is handed to Swap for its re-checks (spec §6.3).
func (s *scheduler) newest(host string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.q.newest(host)
}

func (s *scheduler) loop(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-timer.C:
		}
		view, pendingConfig := s.view()
		for host, rev := range pendingConfig {
			if serving, seen := view[host]; seen && serving == "" {
				s.m.configSlept(host, rev)
			}
		}
		now := s.m.d.Now()
		s.mu.Lock()
		ds := s.q.admit(view, now)
		next := s.q.nextDue(now)
		s.mu.Unlock()
		for _, d := range ds {
			go s.execute(ctx, d)
		}
		wait := time.Hour
		if !next.IsZero() {
			wait = max(next.Sub(now), time.Millisecond)
		}
		timer.Reset(wait)
	}
}

// view asks the activator, with no lock held, what each queued host serves:
// a build when awake, "" when asleep, absent while waking or stopping. It
// also returns each host's pending config revision as it stood BEFORE the
// activator was asked: a host then reported asleep stopped with that file
// already delivered, so its next wake runs it (configSlept).
func (s *scheduler) view() (map[string]string, map[string]string) {
	s.mu.Lock()
	hosts := make([]string, 0, len(s.q.hosts))
	pendingConfig := map[string]string{}
	for name, h := range s.q.hosts {
		hosts = append(hosts, name)
		if h.wantConfig != "" {
			pendingConfig[name] = h.wantConfig
		}
	}
	s.mu.Unlock()
	out := make(map[string]string, len(hosts))
	for _, h := range hosts {
		if g, ok := s.m.d.Act.Current(h); ok && g.Build != "" {
			out[h] = g.Build
		} else if !s.m.d.Act.Owns(h) {
			out[h] = ""
		}
	}
	return out, pendingConfig
}

// execute runs one attempt to its outcome.
func (s *scheduler) execute(ctx context.Context, d dispatch) {
	m := s.m
	rt, err := m.d.Routes.Get(d.ID.Host)
	if err != nil || rt == nil {
		m.d.Logf("rollout: %s: route not readable for its %s attempt onto %s: %v", d.ID.Host, d.ID.Cause, d.ID.Build, err)
		s.done(d, activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: "route not readable"}, "")
		return
	}
	a, err := m.resolve(ctx, d, *rt)
	if err != nil {
		m.stagingRefused(*rt, d.ID.Build, err)
		s.mu.Lock()
		s.q.deferHost(d.ID.Host, m.d.Now().Add(stagingDeferral))
		s.mu.Unlock()
		s.done(d, activator.SwapResult{Outcome: activator.SwapAbandoned, Reason: err.Error()}, "")
		return
	}
	// The failing pointer's PromotedAt, read now, while nothing is at stake:
	// done() publishes a failure without a blocking read (spec §8.1).
	if d.Class == classAdopt {
		d.FailedUnder = m.failedUnder(*rt, d.ID.Build)
	}
	if rt.IsSidecar() {
		// Workers and native sidecar members keep stop-then-start on the
		// same entry (spec §7.9). done() runs the cohort-failure transition
		// synchronously; only then may a fallback's identity be published
		// (spec §8.1), which the activator held back for this call.
		s.done(d, s.executeWorker(ctx, *rt, a), a.Mode)
		m.d.Act.PublishHeldServing(rt.Host)
		return
	}
	m.emit(*rt, EvSwapping, "info", textSwapping(a.Build, a.Cause))
	s.done(d, m.d.Act.Swap(ctx, a, s.newest), a.Mode)
}

// done records an attempt's outcome and acts on it. mode is the attempt's
// swap mode, "" when no Swap ran.
func (s *scheduler) done(d dispatch, res activator.SwapResult, mode activator.SwapMode) {
	m := s.m
	if res.Mode != "" {
		// The mode the attempt actually ran in: an overlap attempt on a
		// foreign-layout row runs as a hold (spec §2.9), and a failed hold
		// is held down (§6.4, §8.3).
		mode = res.Mode
	}
	failed := res.Outcome == activator.SwapFailed || res.Outcome == activator.SwapDown
	// A failure is published with no blocking read before it (spec §8.1):
	// the failing pointer's PromotedAt was read before the attempt ran
	// (d.FailedUnder), and the record is written in the same critical
	// section that frees the slot and halts the cohort. No admission, no
	// newest re-check and no wake plan (which reads the book) sees the slot
	// free before the record. The record's build and host are the
	// dispatch's, never res.Gen's: a failed hold returns no generation.
	var rec *FailureRecord
	if failed {
		r := FailureRecord{Account: s.key.acct, App: s.key.app, Build: d.ID.Build, Host: d.ID.Host,
			Cause: string(d.ID.Cause), Mode: string(mode), Reason: res.Reason, PromotedAt: d.FailedUnder, At: m.d.Now()}
		if r.PromotedAt.IsZero() {
			// No pointer named the build when the attempt started: the
			// failure's own time, so only a pointer signed after it clears
			// the record.
			r.PromotedAt = r.At
		}
		if res.Outcome == activator.SwapDown && mode == activator.ModeHold {
			// A hold build executed against this instance's database:
			// nothing falls back on it automatically (spec §6.4, §8.3).
			// Held down in the same step that frees the slot, so no wake
			// planned in between can boot the failed hold build.
			r.HeldDown = []string{d.ID.Host}
		}
		rec = &r
	}
	// A failed attempt that carried a config revision leaves it delivered and
	// not active (spec §8.1). Its backoff is counted here, before the slot
	// frees, and set on the queue in the same step that frees it, so the
	// loop cannot re-admit the attempt in between. A failed adoption goes
	// through the cohort-failure transition instead, and the next attempt
	// for the host is its recovery onto the serving build with the config.
	var (
		cfgWait    time.Duration
		cfgCounted bool
	)
	if failed && d.Class == classRecover && d.ID.ConfigRev != "" {
		cfgWait, cfgCounted = m.configFailure(d.ID.Host, d.ID.ConfigRev, res.Reason)
	}
	if res.Outcome == activator.SwapDone {
		// The config the attempt started with is active, published under the
		// same rule as the serving state (spec §8.1): before the slot frees,
		// so a newer config attempt cannot complete first and be overwritten
		// here, and with no registry read in front of it, so an unreadable
		// row loses nothing.
		m.configActivated(d.ID.Host, d.ID.ConfigRev)
		// Published BEFORE the slot is freed (spec §8.5): while the attempt
		// still holds its host's slot no newer attempt can be admitted and
		// complete first, so this write can never land on top of a newer
		// one. writeGood also requires the generation to be the one the
		// activator serves (acknowledged).
		m.served(d.ID.Host, res.Gen)
	}
	now := m.d.Now()
	s.mu.Lock()
	transition := s.q.finish(d, res.Outcome)
	var (
		added      bool
		superseded []string
		recErr     error
		markErr    error
	)
	// A hold build that ran here and neither passed nor was held down (an
	// attempt superseded or stopped after its exec) leaves the instance's
	// hold-ran marker (final review wave 2, N2; spec §6.4): the build may
	// have migrated the database, so no later wake may boot the good build
	// in its place. Only an adoption sets it: a restart or config attempt
	// re-runs a build the instance has already served. Set in the step that
	// frees the slot, with the failure record when there is one (one save),
	// so no wake planned after the slot frees misses it.
	heldDown := transition && rec != nil && len(rec.HeldDown) > 0
	mark := mode == activator.ModeHold && d.Class == classAdopt && res.Executed &&
		res.Outcome != activator.SwapDone && !heldDown
	if transition && rec != nil {
		// The whole cohort-failure transition (spec §8.1 steps 1 and 2): the
		// record (in memory at once, on disk as it can) and the halt.
		r := *rec
		r.MarkHoldRan = mark
		added, superseded, recErr = failCohort(m.d.Book, s.q, r)
	} else if mark {
		markErr = m.d.Book.MarkHoldRan(d.ID.Host, HoldRan{Account: s.key.acct, App: s.key.app, Build: d.ID.Build})
	}
	if res.Outcome == activator.SwapAbandoned && !res.Executed {
		// It is proven that nothing of the build ran (a refusal before its
		// exec, a staging refusal, an unreadable row): a retried host's
		// allowance is not spent, and its promised canary still runs after
		// the deferral (final review F8). Executed true means the build ran
		// or may have (final review wave 2, N4: an uncertain start, a respawn
		// whose end the attempt could not learn), and that spends it.
		s.q.rearmRetry(d)
	}
	h := s.q.hosts[d.ID.Host]
	if cfgCounted && h != nil && h.wantConfig == d.ID.ConfigRev {
		s.q.configFailed(d.ID.Host, now.Add(cfgWait))
	}
	if res.Outcome == activator.SwapAbandoned && h != nil && h.buildRev == d.SchedRev && h.notBefore.Before(now.Add(abandonDeferral)) {
		// Abandoned while still the host's newest: the same attempt would be
		// derived again at once (plan 3's deferral). A staging refusal has
		// already deferred the host by as long.
		s.q.deferHost(d.ID.Host, now.Add(abandonDeferral))
	}
	serving := ""
	if h != nil {
		serving = h.serving
	}
	s.mu.Unlock()
	defer s.poke()
	defer m.changed() // runs first: the slot is free and the record is written
	if recErr != nil {
		m.d.Logf("rollout: write failure record %s/%s %s: %v (held in memory)", rec.Account, rec.App, rec.Build, recErr)
	}
	if markErr != nil {
		m.d.Logf("rollout: %s: write hold-ran marker for %s: %v (held in memory)", d.ID.Host, d.ID.Build, markErr)
	}
	if len(superseded) > 0 {
		m.d.Logf("rollout: %s/%s build %s failed: superseding attempts past spawn on %v", rec.Account, rec.App, rec.Build, superseded)
	}
	if failed {
		// The raw reason is for the operator; members get the reason word.
		m.d.Logf("rollout: %s: %s attempt onto %s %s (%s mode): %s", d.ID.Host, d.ID.Cause, d.ID.Build, res.Outcome, mode, res.Reason)
	}
	rt := s.route(d.ID.Host)
	if added {
		m.emit(rt, EvCohortHalted, "warn", textCohortHalted(rec.Build, m.d.Box, reasonWord(rec.Reason)))
	}
	switch res.Outcome {
	case activator.SwapDone:
		m.mu.Lock()
		if m.retried[d.ID.Host] == d.ID.Build {
			delete(m.retried, d.ID.Host)
		}
		m.mu.Unlock()
		m.emit(rt, EvSwapped, "info", textSwapped(d.ID.Build, res.Drain))
	case activator.SwapFailed, activator.SwapDown:
		if res.Outcome == activator.SwapDown {
			m.emit(rt, EvSwapDown, "error", textSwapDown(d.ID.Build))
		} else {
			m.emit(rt, EvSwapFailed, "warn", textSwapFailed(d.ID.Build, serving, reasonWord(res.Reason)))
		}
		if cfgCounted {
			m.emit(rt, EvConfigPending, "warn", textConfigPending(reasonWord(res.Reason), cfgWait))
		}
	case activator.SwapAbandoned:
		m.d.Logf("rollout: %s: %s attempt onto %s abandoned: %s", d.ID.Host, d.ID.Cause, d.ID.Build, res.Reason)
	}
}

// route is host's row for an event. A row that cannot be read still gets its
// events, addressed by what the scheduler knows: its app and the host.
func (s *scheduler) route(host string) registry.Route {
	if rt, err := s.m.d.Routes.Get(host); err == nil && rt != nil {
		return *rt
	}
	return registry.Route{Host: host, Account: s.key.acct, App: s.key.app}
}
