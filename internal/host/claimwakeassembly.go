package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// ClaimLaunchInputs is an in-process adapter result, never a new persisted
// held-input format. The moves adapter retains its MoveInputs and manifest.
type ClaimLaunchInputs struct {
	Roles            []string
	Identity         hostwrite.Identity
	Baseline         *genselect.Plan
	Admission        hostclaim.Admission
	Executable       string
	ExecutableSHA256 string
	Args, Env        []string
	DBPath, Version  string
	Limit            cgroup.Limit
	Empty            bool
	Prepared         bool
}

type ClaimWakeInputs interface {
	// Select is read-only. It verifies the exact ordinary or held input set.
	Select(context.Context, registry.Route, hostclaim.Observed, activator.StartPolicy) (ClaimLaunchInputs, error)
	// Materialize invokes captured RenderHeld/MaterializeHeld when held and
	// establishes the origin-qualified files manifest before execution.
	Materialize(context.Context, hostclaim.Observed, ClaimLaunchInputs, hostwrite.Work) error
	EmptyAuthority(context.Context, hostclaim.Observed, ClaimLaunchInputs) error
	Publish(context.Context, hostclaim.Observed, ClaimLaunchInputs) error
}

// ClaimWakeAssembly owns cold restore, lease transfer and failure cleanup.
// Root supplies Stop and Launch; moves supplies only its input/publication API.
type ClaimWakeAssembly struct {
	retained        []*retainedClaimWork
	AfterAdmission  func(context.Context, hostclaim.Observed, hostclaim.Observed) error
	Roles           *ClaimRoleAssembly
	LeaseRegion     string
	Producers       func(context.Context, hostclaim.Observed) (*ClaimProducers, error)
	Inputs          ClaimWakeInputs
	Manager         *cgroup.Manager
	Retries         activator.ServingRetries
	Stop            func(context.Context, hostclaim.Observed) error
	RetireArtifacts func(context.Context, hostclaim.Observed, string) error
	// Prelaunch journals the admitted session's recoverable record before
	// restore or materialization; Launch later completes that same record.
	PrepareState func(context.Context, hostclaim.Observed, hostwrite.Work, ClaimLaunchInputs) error
	Prelaunch    func(context.Context, hostclaim.Observed, hostwrite.Work, ClaimLaunchInputs) (*activator.RoleLaunch, error)
	Launch       func(context.Context, hostclaim.Observed, hostwrite.Work, ClaimLaunchInputs, *activator.RoleLaunch) (*activator.RoleLaunch, error)
	Ready        func(context.Context, *exec.Cmd, registry.Route, ClaimLaunchInputs) error
	Retain       func(hostclaim.Observed, activator.Proc, activator.Rep, error)
	ObserveLoss  func(hostclaim.Observed, error)
	mu           sync.Mutex
	pending      map[string]*claimWakeAttempt
}
type claimWakeAttempt struct {
	releaseMu sync.Mutex
	prelaunch *activator.RoleLaunch
	launch    *activator.RoleLaunch
	repDone   chan struct{}
	repErr    error
	released  bool
	observed  hostclaim.Observed
	inputs    ClaimLaunchInputs
	held      claimHeldLease
	rep       *lease.Replicator
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	mu        sync.Mutex
}

func (w *ClaimWakeAssembly) Build(ctx context.Context, source hostbox.WorkSource, writer hostbox.Writer) (*activator.ClaimRuntime, error) {
	if w == nil || w.LeaseRegion == "" || w.AfterAdmission == nil || w.Inputs == nil || w.Manager == nil || w.Stop == nil || w.RetireArtifacts == nil || w.Retain == nil || w.ObserveLoss == nil || w.Producers == nil {
		return nil, hostwrite.ErrUnavailable
	}
	if w.Launch == nil || w.Prelaunch == nil || w.PrepareState == nil {
		if w.Roles == nil {
			return nil, hostwrite.ErrUnavailable
		}
		if w.PrepareState == nil {
			w.PrepareState = w.Roles.PrepareState
		}
		if w.Launch == nil {
			w.Launch = w.Roles.Launch
		}
		if w.Prelaunch == nil {
			w.Prelaunch = w.Roles.Prelaunch
		}
	}
	if w.Retries.ExactHealth == nil {
		w.Retries.ExactHealth = w.exactHealth
	}
	w.mu.Lock()
	if w.pending != nil {
		w.mu.Unlock()
		return nil, hostwrite.ErrUnavailable
	}
	w.pending = map[string]*claimWakeAttempt{}
	w.mu.Unlock()
	if w.Ready == nil {
		w.Ready = claimSocketReady
	}
	read := func(ctx context.Context, h string) (hostclaim.Observed, error) {
		return hostclaim.Read(ctx, writer.Claims, h)
	}
	runtime := &activator.ClaimRuntime{Box: writer.Box, Read: read}
	runtime.StopForeign = func(ctx context.Context, h string) error {
		o, err := read(ctx, h)
		if err != nil {
			return err
		}
		return w.Stop(ctx, o)
	}
	runtime.Prerequisites = func(call context.Context, rt registry.Route, o hostclaim.Observed, p activator.StartPolicy) error {
		if err := w.Roles.Preflight(call, ClaimLaunchInputs{}); err != nil {
			return err
		}
		if p.Probe || (o.Claim != nil && o.Claim.Op.Kind != hostclaim.KindServing) {
			return &ClaimDependencyError{Contracts: []string{"moves C1 operation attempt journal and prepared-open adapter"}}
		}
		if rt.Backing != "" || rt.Unit != "" || rt.IsSidecar() || rt.Tunnel != "" {
			return hostbox.ErrUnsupported
		}
		in, err := w.Inputs.Select(call, rt, o, p)
		if err != nil {
			return err
		}
		if len(in.Roles) != 1 || in.Roles[0] != "main" || in.Executable == "" || len(in.ExecutableSHA256) != 64 || in.DBPath == "" || in.Identity.Config == "" || in.Identity.Release == "" || in.Admission.Mode != "cold" || (in.Baseline == nil && !in.Empty) {
			return hostbox.ErrUnsupported
		}
		if o.Claim == nil || o.Claim.Holder == nil {
			return hostbox.ErrChanged
		}
		// The predecessor must be stopped before another lease or session opens.
		if err := w.Stop(call, o); err != nil {
			return err
		}
		bounded, cancel := context.WithTimeout(call, hostbox.RequestLimit)
		held, err := lease.Acquire(bounded, writer.Bucket, o.Claim.Holder.Location, w.LeaseRegion)
		cancel()
		if err != nil {
			return err
		}
		live, stop := context.WithCancel(ctx)
		a := &claimWakeAttempt{observed: o, inputs: in, held: held, ctx: live, cancel: stop, done: make(chan struct{})}
		w.mu.Lock()
		previous := w.pending[rt.Host]
		if previous == nil {
			w.pending[rt.Host] = a
		}
		w.mu.Unlock()
		if previous != nil {
			stop()
			return errors.Join(hostbox.ErrChanged, held.Release(call))
		}
		go func() {
			select {
			case <-held.Lost():
				stop()
				a.mu.Lock()
				current := a.observed
				a.mu.Unlock()
				close(a.done)
				cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				err := w.Stop(cleanup, current)
				cancel()
				w.ObserveLoss(current, errors.Join(a.leaseErr(), err))
			case <-live.Done():
				close(a.done)
			}
		}()
		return nil
	}
	runtime.Admit = func(call context.Context, rt registry.Route, o hostclaim.Observed, p activator.StartPolicy) (hostclaim.Observed, error) {
		a := w.get(rt.Host)
		if a == nil {
			return hostclaim.Observed{}, hostwrite.ErrUnavailable
		}
		if err := a.leaseErr(); err != nil {
			return hostclaim.Observed{}, err
		}
		// The retry reservation changed the ETag. Re-select the typed provider
		// against that observation; never re-use authorization from the old read.
		in, err := w.Inputs.Select(call, rt, o, p)
		if err != nil {
			return hostclaim.Observed{}, err
		}
		admitted, err := writer.Admit(call, o, in.Admission, in.Baseline)
		if err != nil {
			return admitted, err
		}
		a.mu.Lock()
		a.observed, a.inputs = admitted, in
		a.mu.Unlock()
		if err := w.AfterAdmission(call, o, admitted); err != nil {
			return admitted, err
		}
		if err := source.Guard.Activate(call, rt.Host, writer.Box, nil); err != nil {
			return admitted, err
		}
		// The launch record precedes the retry bind, restore and materialization.
		// Any later failure or crash leaves the exact tuple root stops and settles.
		if err := w.persistPrelaunch(call, a, source, admitted, in); err != nil {
			return admitted, err
		}
		return admitted, nil
	}
	runtime.Prepare = func(call context.Context, rt registry.Route, o hostclaim.Observed, p activator.StartPolicy) (activator.ClaimStart, error) {
		a := w.get(rt.Host)
		if a == nil {
			return activator.ClaimStart{}, hostbox.ErrChanged
		}
		current, _ := a.snapshot()
		if !claimSameWriter(current, o) {
			return activator.ClaimStart{}, hostbox.ErrChanged
		}
		a.mu.Lock()
		a.observed = o
		pre := a.prelaunch
		a.mu.Unlock()
		// No restore or materialization runs without the pre-launch record.
		if pre == nil || pre.Target.Host != o.Host || pre.Target.Incarnation != o.Claim.Holder.Incarnation || pre.Target.Stamp != o.Claim.Holder.Stamp || pre.Target.Session != o.Claim.Holder.Session {
			return activator.ClaimStart{}, hostbox.ErrChanged
		}
		selected, err := source.SelectAt(call, rt.Host, "spawn", hostguard.Captured{Incarnation: o.Claim.Holder.Incarnation, Stamp: o.Claim.Holder.Stamp})
		if err != nil {
			return activator.ClaimStart{}, err
		}
		_, in := a.snapshot()
		selected = claimLeaseWork{Work: selected, Alive: a.ctx, Check: a.leaseErr}
		restore := hostbox.ColdRestore{Reader: writer.Data, Bucket: writer.Bucket, Generation: o.Claim.Holder.Generation, Work: selected, Identity: in.Identity, RetireArtifacts: func(ctx context.Context, g string) error { return w.RetireArtifacts(ctx, o, g) }}
		s := activator.ClaimStart{Live: a.ctx, Work: selected, Identity: in.Identity, Manager: w.Manager, Host: rt.Host, Limit: in.Limit, Version: in.Version}
		s.Restore = func(call context.Context) error {
			if err := w.PrepareState(call, o, selected, in); err != nil {
				return err
			}
			if err := a.leaseErr(); err != nil {
				return err
			}
			if in.Empty {
				return restore.InstallEmpty(call, in.DBPath, func(ctx context.Context) error { return w.Inputs.EmptyAuthority(ctx, o, in) })
			}
			return restore.Install(call, in.DBPath, in.Baseline)
		}
		s.Materialize = func(ctx context.Context) error { return w.Inputs.Materialize(ctx, o, in, selected) }
		s.Build = func() *exec.Cmd {
			cmd := exec.Command(in.Executable, in.Args...)
			cmd.Env = append([]string(nil), in.Env...)
			return cmd
		}
		s.Ready = func(ctx context.Context, cmd *exec.Cmd) error { return w.Ready(ctx, cmd, rt, in) }
		s.PrepareLaunch = func(ctx context.Context) (*activator.RoleLaunch, error) {
			launch, err := w.Launch(ctx, o, selected, in, pre)
			if err != nil {
				return nil, err
			}
			if launch == nil {
				return nil, hostwrite.ErrUnavailable
			}
			producers, err := w.Producers(ctx, o)
			if err != nil {
				return nil, err
			}
			launch.RegisterProducer = func(call context.Context, id string) (activator.RoleProducer, error) {
				if err := call.Err(); err != nil {
					return activator.RoleProducer{}, err
				}
				producerCtx, finish, err := producers.Register(a.ctx, launch.Target, id)
				return activator.RoleProducer{Context: producerCtx, Finish: finish}, err
			}
			a.mu.Lock()
			a.launch = launch
			a.mu.Unlock()
			return launch, nil
		}
		s.Replicate = func(call context.Context, prefix string) (activator.Rep, error) {
			// Prepared generation markers precede replication; ordinary markers
			// follow the first durable root through s.Publish below.
			if in.Prepared {
				if err := w.Inputs.Publish(call, o, in); err != nil {
					return nil, err
				}
			}
			check := func(ctx context.Context) error { return selected.With(ctx, in.Identity, func() error { return nil }) }
			if err := a.held.BindGeneration(prefix, check); err != nil {
				return nil, err
			}
			producers, err := w.Producers(call, o)
			if err != nil {
				return nil, err
			}
			producerCtx, finished, err := producers.Register(a.ctx, a.launch.Target, "replicator")
			if err != nil {
				return nil, err
			}
			rep, err := a.held.Replicate(producerCtx, in.DBPath, 0)
			if err != nil {
				finished(err)
				return nil, err
			}
			a.mu.Lock()
			a.rep = rep
			a.repDone = make(chan struct{})
			a.mu.Unlock()
			go func() {
				<-producerCtx.Done()
				cleanup, cancel := context.WithTimeout(context.Background(), hostbox.RequestLimit)
				err := rep.Close(cleanup)
				cancel()
				a.mu.Lock()
				a.repErr = err
				a.mu.Unlock()
				finished(err)
				close(a.repDone)
			}()
			return &claimOwnedRep{attempt: a, owner: w, host: rt.Host, rep: rep}, nil
		}
		s.Publish = func(ctx context.Context, current hostclaim.Observed) (hostclaim.Observed, error) {
			if !in.Prepared {
				if err := w.Inputs.Publish(ctx, current, in); err != nil {
					return hostclaim.Observed{}, err
				}
			}
			return writer.Published(ctx, current)
		}
		s.Retain = func(p activator.Proc, r activator.Rep, err error) { w.Retain(o, p, r, err) }
		return s, nil
	}
	runtime.FailedAdmission = func(ctx context.Context, o hostclaim.Observed, cause error) error {
		a := w.get(o.Host)
		if a == nil {
			return nil
		}
		current, _ := a.snapshot()
		if err := w.Stop(ctx, current); err != nil {
			return err
		}
		return w.release(ctx, o.Host, a)
	}
	return w.Retries.Wrap(runtime)
}

// claimHeldLease is the part of lease.Held one admitted attempt uses.
type claimHeldLease interface {
	Err() error
	Lost() <-chan struct{}
	Release(context.Context) error
	BindGeneration(string, func(context.Context) error) error
	Replicate(context.Context, string, time.Duration) (*lease.Replicator, error)
}

// persistPrelaunch records the admitted session under the captured guard. It
// runs once per attempt and binds exactly the admitted writer session.
func (w *ClaimWakeAssembly) persistPrelaunch(ctx context.Context, a *claimWakeAttempt, source hostbox.WorkSource, admitted hostclaim.Observed, in ClaimLaunchInputs) error {
	if w.Prelaunch == nil || admitted.Claim == nil || admitted.Claim.Holder == nil {
		return hostwrite.ErrUnavailable
	}
	a.mu.Lock()
	existing := a.prelaunch
	a.mu.Unlock()
	if existing != nil {
		return hostbox.ErrChanged
	}
	h := admitted.Claim.Holder
	selected, err := source.SelectAt(ctx, admitted.Host, "spawn", hostguard.Captured{Incarnation: h.Incarnation, Stamp: h.Stamp})
	if err != nil {
		return err
	}
	pre, err := w.Prelaunch(ctx, admitted, claimLeaseWork{Work: selected, Alive: a.ctx, Check: a.leaseErr}, in)
	if err != nil {
		return err
	}
	if pre == nil || pre.Journal == nil || pre.Target.Host != admitted.Host || pre.Target.Incarnation != h.Incarnation || pre.Target.Stamp != h.Stamp || pre.Target.Session != h.Session {
		if pre != nil && pre.Parent != nil {
			return errors.Join(hostbox.ErrChanged, pre.Parent.Close())
		}
		return hostbox.ErrChanged
	}
	a.mu.Lock()
	a.prelaunch = pre
	a.mu.Unlock()
	return nil
}
func (w *ClaimWakeAssembly) get(host string) *claimWakeAttempt {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pending[host]
}
func (w *ClaimWakeAssembly) release(ctx context.Context, host string, a *claimWakeAttempt) error {
	a.releaseMu.Lock()
	defer a.releaseMu.Unlock()
	a.cancel()
	select {
	case <-a.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	a.mu.Lock()
	done := a.repDone
	released := a.released
	previous := a.repErr
	a.mu.Unlock()
	if released {
		return previous
	}
	var err error
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
		a.mu.Lock()
		err = a.repErr
		a.mu.Unlock()
	} else {
		err = a.held.Release(ctx)
	}
	if err == nil {
		a.mu.Lock()
		parent := (*cgroup.Prepared)(nil)
		if a.launch != nil {
			parent = a.launch.Parent
		} else if a.prelaunch != nil {
			parent = a.prelaunch.Parent
		}
		a.mu.Unlock()
		if parent != nil {
			err = parent.Close()
		}
	}
	a.mu.Lock()
	a.released = true
	a.repErr = err
	a.mu.Unlock()
	if err == nil {
		w.mu.Lock()
		if w.pending[host] == a {
			delete(w.pending, host)
		}
		w.mu.Unlock()
	}
	return err
}
func (w *ClaimWakeAssembly) Close(ctx context.Context) error {
	w.mu.Lock()
	pending := make(map[string]*claimWakeAttempt, len(w.pending))
	for h, a := range w.pending {
		pending[h] = a
	}
	w.mu.Unlock()
	var errs []error
	for h, a := range pending {
		current, _ := a.snapshot()
		if err := w.Stop(ctx, current); err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, w.release(ctx, h, a))
	}
	return errors.Join(errs...)
}

type claimOwnedRep struct {
	attempt *claimWakeAttempt
	owner   *ClaimWakeAssembly
	host    string
	rep     *lease.Replicator
}

func (r *claimOwnedRep) Err() error { return r.rep.Err() }
func (r *claimOwnedRep) Close(ctx context.Context) error {
	return r.owner.release(ctx, r.host, r.attempt)
}
func claimSameWriter(a, b hostclaim.Observed) bool {
	if a.Claim == nil || b.Claim == nil || a.Claim.Holder == nil || b.Claim.Holder == nil {
		return false
	}
	x, y := a.Claim, b.Claim
	return a.Host == b.Host && x.Holder.Incarnation == y.Holder.Incarnation && x.Holder.Stamp == y.Holder.Stamp && x.Holder.Session == y.Holder.Session && x.Holder.Generation == y.Holder.Generation && x.Op.ID == y.Op.ID && x.Op.Phase == y.Op.Phase && x.Op.Kind == y.Op.Kind && x.Op.Exec == y.Op.Exec
}

func (a *claimWakeAttempt) snapshot() (hostclaim.Observed, ClaimLaunchInputs) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.observed, a.inputs
}
func (a *claimWakeAttempt) leaseErr() error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	rep := a.rep
	a.mu.Unlock()
	if rep != nil {
		return rep.Err()
	}
	return a.held.Err()
}

type claimLeaseWork struct {
	Work  hostwrite.Work
	Alive context.Context
	Check func() error
}

func (w claimLeaseWork) With(ctx context.Context, id hostwrite.Identity, fn func() error) error {
	if w.Work == nil || w.Alive == nil || w.Check == nil || fn == nil {
		return hostwrite.ErrUnavailable
	}
	joined, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(w.Alive, cancel)
	defer stop()
	return w.Work.With(joined, id, func() error {
		if err := w.Alive.Err(); err != nil {
			return err
		}
		if err := joined.Err(); err != nil {
			return err
		}
		if err := w.Check(); err != nil {
			return err
		}
		return fn()
	})
}
func claimSocketReady(ctx context.Context, cmd *exec.Cmd, rt registry.Route, _ ClaimLaunchInputs) error {
	if cmd == nil || cmd.Process == nil || rt.Socket == "" {
		return hostwrite.ErrUnavailable
	}
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", rt.Socket)
		if err != nil {
			return nil, err
		}
		if err = claimReadyPeer(conn, cmd.Process.Pid); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	timer := time.NewTicker(150 * time.Millisecond)
	defer timer.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://carlos/", nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
			err = fmt.Errorf("readiness HTTP %d", resp.StatusCode)
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-timer.C:
		}
	}
}

func (w *ClaimWakeAssembly) exactHealth(ctx context.Context, cmd *exec.Cmd, attempt hostclaim.WakeRetryAttempt) error {
	w.mu.Lock()
	pending := make([]*claimWakeAttempt, 0, len(w.pending))
	for _, a := range w.pending {
		pending = append(pending, a)
	}
	w.mu.Unlock()
	for _, a := range pending {
		a.mu.Lock()
		launch := a.launch
		a.mu.Unlock()
		if launch != nil {
			if err := launch.ExactHealth(ctx, cmd, attempt); err == nil {
				return nil
			}
		}
	}
	return hostbox.ErrChanged
}
