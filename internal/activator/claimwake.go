package activator

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

var ErrAttemptOver = moves.ErrAttemptOver

type StartPolicy struct {
	MaxStarts int
	Window    time.Duration
	Deadline  time.Time
	Probe     bool
	Prepared  *moves.InstallManifest
	Inputs    *provision.MoveInputs
}
type startPolicy = StartPolicy

// ClaimRuntime is assembled by the host owner before Service.Start.
// Admit reserves the first serving attempt and binds its resulting cold session.
// Prepared probes instead consume the moves owner's single-use admission.
type ClaimRuntime struct {
	FailedAdmission func(context.Context, hostclaim.Observed, error) error
	Box             string
	Read            func(context.Context, string) (hostclaim.Observed, error)
	StopForeign     func(context.Context, string) error
	Prerequisites   func(context.Context, registry.Route, hostclaim.Observed, startPolicy) error
	Admit           func(context.Context, registry.Route, hostclaim.Observed, startPolicy) (hostclaim.Observed, error)
	Prepare         func(context.Context, registry.Route, hostclaim.Observed, startPolicy) (ClaimStart, error)
}

// ClaimStart is one admitted session. Its closures retain the admission tuple.
// Only Restore may purge data. Process retries reuse it and the live replication.
type ClaimStart struct {
	Live           context.Context
	PrepareLaunch  func(context.Context) (*RoleLaunch, error)
	CurrentAttempt func() hostclaim.WakeRetryAttempt
	RoleLauncher   *RoleLaunch
	// OpenProbe journals the first app-start time before execution and returns
	// that same time on retries, including after controller restart. Its
	// provider binds the moves attempt and admission, never resets Opened.
	OpenProbe   func(context.Context, time.Time) (time.Time, error)
	Work        hostwrite.Work
	Identity    hostwrite.Identity
	Manager     *cgroup.Manager
	Host        string
	Limit       cgroup.Limit
	Restore     func(context.Context) error
	Materialize func(context.Context) error
	Build       func() *exec.Cmd
	Ready       func(context.Context, *exec.Cmd) error
	// Reserve(0) validates the already reserved first attempt. Later calls CAS.
	Reserve   func(context.Context, int) error
	Failed    func(context.Context, int) error
	Healthy   func(context.Context, int, *exec.Cmd) error
	Replicate func(context.Context, string) (Rep, error)
	Publish   func(context.Context, hostclaim.Observed) (hostclaim.Observed, error)
	// Retain owns uncertain process or replica cleanup until it can be proved.
	Retain  func(Proc, Rep, error)
	Version string
}

func (s ClaimStart) valid() bool {
	return s.Work != nil && s.Identity.Config != "" && s.Identity.Release != "" && s.Host != "" &&
		s.Restore != nil && s.Materialize != nil && s.Build != nil && s.Ready != nil && s.Reserve != nil &&
		(s.RoleLauncher != nil || s.PrepareLaunch != nil) && s.CurrentAttempt != nil && s.Failed != nil && s.Healthy != nil && s.Replicate != nil && s.Publish != nil && s.Retain != nil
}

func (a *Service) doClaimWake(ctx context.Context, e *actEntry) (*wokenInstance, error) {
	r := a.cfg.Claims
	if r == nil || r.Box == "" || r.Read == nil || r.StopForeign == nil {
		return nil, hostwrite.ErrUnavailable
	}
	observed, err := r.Read(ctx, e.host)
	if err != nil {
		return nil, err
	}
	// K6 precedes registry reads, lease acquisition, materialization and policy checks.
	executor := ""
	if observed.Claim != nil {
		executor = observed.Claim.Op.Exec
		if observed.Claim.Op.Kind == hostclaim.KindServing && observed.Claim.Holder != nil {
			executor = observed.Claim.Holder.WriterBox
		}
	}
	if observed.Claim == nil || executor != r.Box {
		stopErr := r.StopForeign(ctx, e.host)
		return nil, errors.Join(hostbox.ErrChanged, stopErr)
	}
	if e.route.WakeIncarnation != "" && (observed.Claim == nil || observed.Claim.Holder == nil || observed.Claim.Holder.Incarnation != e.route.WakeIncarnation) {
		return nil, hostbox.ErrChanged
	}
	if err := hostbox.WakePhase(observed.Claim, r.Box, false); err != nil {
		return nil, err
	}
	if r.Prerequisites == nil || r.Admit == nil || r.Prepare == nil || r.FailedAdmission == nil {
		return nil, hostwrite.ErrUnavailable
	}
	rt := e.route
	if a.Routes != nil {
		fresh, err := a.Routes.Get(e.host)
		if err != nil {
			return nil, err
		}
		if fresh == nil {
			return nil, hostbox.ErrChanged
		}
		rt = *fresh
	}
	policy := startPolicy{MaxStarts: 5, Window: 30 * time.Second}
	if err := r.Prerequisites(ctx, rt, observed, policy); err != nil {
		return nil, err
	}
	admitted, err := r.Admit(ctx, rt, observed, policy)
	if err != nil {
		return nil, err
	}
	if admitted.Claim == nil || admitted.Claim.Holder == nil || observed.Claim.Holder == nil || admitted.Claim.Holder.Incarnation != observed.Claim.Holder.Incarnation || admitted.Claim.Holder.Session <= observed.Claim.Holder.Session || admitted.Claim.Holder.Generation == observed.Claim.Holder.Generation {
		return nil, hostbox.ErrChanged
	}
	e.route = rt
	if err := a.startAdmitted(ctx, e, admitted, policy); err != nil {
		recoveryCtx, cancelRecovery := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelRecovery()
		return nil, errors.Join(err, r.FailedAdmission(recoveryCtx, admitted, err))
	}
	return e.claimResult, nil
}

func (a *Service) startAdmitted(ctx context.Context, e *actEntry, admitted hostclaim.Observed, policy startPolicy) (result error) {
	r := a.cfg.Claims
	if !a.cfg.HostWrites.Enabled || r == nil || r.Read == nil || r.Prepare == nil || e == nil || admitted.Host != e.host || policy.MaxStarts < 1 || policy.MaxStarts > 5 || policy.Window <= 0 || policy.Window > 30*time.Second {
		return hostwrite.ErrUnavailable
	}
	budget := &probeWindow{policy: policy, now: time.Now}
	defer func() { result = budget.result(result) }()
	if !policy.Deadline.IsZero() {
		bounded, cancel := context.WithDeadline(ctx, policy.Deadline)
		defer cancel()
		ctx = bounded
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := hostbox.WakePhase(admitted.Claim, r.Box, policy.Probe); err != nil {
		return err
	}
	fresh, err := r.Read(ctx, e.host)
	if err != nil {
		return err
	}
	if fresh.ETag != admitted.ETag {
		return hostbox.ErrChanged
	}
	s, err := r.Prepare(ctx, e.route, admitted, policy)
	if err != nil {
		return err
	}
	if !s.valid() || s.Host != e.host || (policy.Probe && s.OpenProbe == nil) {
		return hostwrite.ErrUnavailable
	}
	if s.Live != nil {
		if err := s.Live.Err(); err != nil {
			return err
		}
		joined, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(s.Live, cancel)
		defer stop()
		ctx = joined
	}
	prefix, err := hostbox.GenerationPrefix(*admitted.Claim.Holder)
	if err != nil {
		return err
	}
	if err := s.Restore(ctx); err != nil {
		return err
	}
	var rep Rep
	var retained bool
	defer func() {
		if result == nil || rep == nil || retained {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rep.Close(cleanup); err != nil {
			s.Retain(nil, rep, err)
			result = errors.Join(result, err)
		}
	}()
	var last error
	for attempt := 0; attempt < policy.MaxStarts; attempt++ {
		if err := budget.result(ctx.Err()); err != nil {
			return err
		}
		if err := s.Reserve(ctx, attempt); err != nil {
			return err
		}
		if err := s.Materialize(ctx); err != nil {
			return errors.Join(err, s.Failed(ctx, attempt))
		}
		if s.RoleLauncher == nil {
			s.RoleLauncher, err = s.PrepareLaunch(ctx)
			if err != nil {
				return errors.Join(err, s.Failed(ctx, attempt))
			}
			if s.RoleLauncher == nil {
				return errors.Join(hostwrite.ErrUnavailable, s.Failed(ctx, attempt))
			}
		}
		// This hook runs after strict preparation and immediately before Start.
		// Restore and materialization consume only the separate cut deadline.
		beforeStart := func() error { return budget.start(ctx, s.OpenProbe) }
		cmd, prepared, settled, producer, startErr := s.RoleLauncher.Start(ctx, "main", s.CurrentAttempt(), s.Build, beforeStart)

		p := newClaimProcess(cmd, prepared)
		p.settle = settled
		p.bindProducer(producer)
		if startErr == nil {
			deadline := time.Now().Add(policy.Window)
			if policy.Probe {
				deadline = budget.opened.Add(policy.Window)
			}
			readyCtx, cancelReady := context.WithDeadline(ctx, deadline)
			startErr = s.Ready(readyCtx, cmd)
			cancelReady()
			startErr = budget.result(startErr)
		}
		ready := startErr == nil
		budget.ready = ready
		if ready {
			rep, startErr = s.Replicate(ctx, prefix)
			if startErr == nil && rep == nil {
				startErr = hostwrite.ErrUnavailable
			}
		}
		if startErr == nil {
			current, err := r.Read(ctx, e.host)
			if err != nil {
				startErr = err
			} else if !sameAdmission(current, admitted) {
				startErr = hostbox.ErrChanged
			} else {
				_, startErr = s.Publish(ctx, current)
			}
		}
		if startErr == nil {
			startErr = s.Healthy(ctx, attempt, cmd)
		}
		if startErr == nil {
			e.claimResult = &wokenInstance{proc: p, rep: rep, spawnVersion: s.Version, stopOutcome: &stopObservation{}}
			return nil
		}
		cleanup, cancelCleanup := context.WithTimeout(context.Background(), 10*time.Second)
		cleanErr := p.Stop(cleanup)
		cancelCleanup()
		if cleanErr != nil {
			s.Retain(p, rep, errors.Join(startErr, cleanErr))
			retained = true
			return errors.Join(startErr, cleanErr)
		}
		if err := s.Failed(ctx, attempt); err != nil {
			return errors.Join(startErr, err)
		}
		last = startErr
		// A replication/publication failure has an uncertain remote outcome.
		// The next process start cannot reuse that opening as another attempt.
		if ready {
			return last
		}
		if errors.Is(startErr, ErrAttemptOver) {
			return startErr
		}
		if attempt+1 < policy.MaxStarts {
			waitCtx := ctx
			cancelWait := func() {}
			if policy.Probe && !budget.opened.IsZero() {
				waitCtx, cancelWait = context.WithDeadline(ctx, budget.opened.Add(policy.Window))
			}
			timer := time.NewTimer(time.Second << attempt)
			select {
			case <-waitCtx.Done():
				timer.Stop()
				cancelWait()
				return budget.result(waitCtx.Err())
			case <-timer.C:
				cancelWait()
			}
		}
	}
	return last
}

type claimContainment interface {
	KillAndEmpty(context.Context) error
	Close() error
}

type claimProcess struct {
	cmd             *exec.Cmd
	prepared        claimContainment
	done            chan struct{}
	mu              sync.Mutex
	drained, closed bool
	settle          func(context.Context) error
	producerFinish  func(error)
}

func newClaimProcess(cmd *exec.Cmd, p *cgroup.Prepared) *claimProcess {
	c := &claimProcess{cmd: cmd, done: make(chan struct{})}
	if p != nil {
		c.prepared = p
	}
	if cmd == nil || cmd.Process == nil {
		close(c.done)
	} else {
		go func() { _ = cmd.Wait(); close(c.done) }()
	}
	return c
}
func (p *claimProcess) Exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}
func (p *claimProcess) Stop(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	if p.prepared == nil {
		if p.cmd != nil && p.cmd.Process != nil {
			return hostwrite.ErrUnavailable
		}
		p.closed = true
		if p.producerFinish != nil {
			p.producerFinish(nil)
		}
		return nil
	}
	if !p.drained {
		if err := p.prepared.KillAndEmpty(ctx); err != nil {
			return err
		}
		p.drained = true
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.done:
	}
	if p.settle != nil {
		if err := p.settle(ctx); err != nil {
			return err
		}
	}
	if err := p.prepared.Close(); err != nil {
		return err
	}
	p.closed = true
	if p.producerFinish != nil {
		p.producerFinish(nil)
	}
	return nil
}

func sameAdmission(a, b hostclaim.Observed) bool {
	if a.Absent || b.Absent || a.Host != b.Host || a.Claim == nil || b.Claim == nil || a.Claim.Holder == nil || b.Claim.Holder == nil {
		return false
	}
	x, y := a.Claim, b.Claim
	return x.Holder.Incarnation == y.Holder.Incarnation && x.Holder.Stamp == y.Holder.Stamp && x.Holder.Session == y.Holder.Session && x.Holder.Generation == y.Holder.Generation && x.Op.ID == y.Op.ID && x.Op.Kind == y.Op.Kind && x.Op.Phase == y.Op.Phase && x.Op.Exec == y.Op.Exec
}

func (p *claimProcess) bindProducer(producer RoleProducer) {
	if producer.Context == nil || producer.Finish == nil {
		return
	}
	p.producerFinish = producer.Finish
	go func() {
		select {
		case <-producer.Context.Done():
		case <-p.done:
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = p.Stop(cleanup)
	}()
}
