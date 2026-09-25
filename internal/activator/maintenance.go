package activator

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/edge"
)

var (
	ErrFenceNotInstalled = errors.New("activator: maintenance fence not installed")
	ErrFenced            = errors.New("activator: maintenance fence active")
	ErrFenceGeneration   = errors.New("activator: maintenance generation refused")
	ErrStopUnproven      = errors.New("activator: stop evidence unavailable")
)

// StopEvidence records local process and replica closure. It grants no lease,
// cgroup, database or resume authority.
type StopEvidence struct {
	host        string
	generation  uint64
	observation *stopObservation
}

func (e *StopEvidence) Matches(host string, generation uint64) bool {
	return e != nil && e.host == host && e.generation == generation && e.observation != nil && e.observation.complete()
}

type stopObservation struct {
	leaseReleased              bool
	mainStop, mainExited       bool
	sidecarStop, sidecarExited bool
	replicaClosed              bool
	uncertain                  bool
}

func (o *stopObservation) complete() bool {
	return o != nil && !o.uncertain && o.mainStop && o.mainExited && o.sidecarStop && o.sidecarExited && o.replicaClosed
}

// FenceAndStop installs a local fence before collecting stop evidence. Once this
// call installs its fence, cancellation or failure leaves admission closed.
// ErrFenceNotInstalled means this call could not install or confirm its fence;
// it makes no claim about admission, including a fence from an earlier call.
// ErrStopUnproven guarantees this call installed a fence, but proves no stop.
// A missing entry is not evidence that a prior process or replica stopped.
func (a *Service) FenceAndStop(ctx context.Context, host string, generation uint64) (*StopEvidence, error) {
	if a == nil || !controlname.ValidHostShape(host) || generation == 0 {
		return nil, ErrFenceGeneration
	}
	if ctx == nil {
		return nil, ErrFenceNotInstalled
	}
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil || !time.Now().Before(deadline) {
		return nil, ErrFenceNotInstalled
	}
	installed := false
	for {
		if err := a.lockFence(ctx); err != nil {
			if installed {
				return nil, ErrStopUnproven
			}
			return nil, ErrFenceNotInstalled
		}
		if preparation := a.tokenPreparations[host]; preparation != nil {
			a.mu.Unlock()
			select {
			case <-ctx.Done():
				if installed {
					return nil, ErrStopUnproven
				}
				return nil, ErrFenceNotInstalled
			case <-preparation:
				continue
			}
		}
		if a.fences == nil {
			a.fences = make(map[string]uint64)
		}
		if prior := a.fences[host]; prior > generation {
			a.mu.Unlock()
			return nil, ErrFenceGeneration
		}
		a.fences[host] = generation
		installed = true
		e := a.entries[host]
		if e == nil {
			outcome := a.stopHistory[host]
			a.mu.Unlock()
			if ctx.Err() != nil || !time.Now().Before(deadline) {
				return nil, ErrStopUnproven
			}
			if !outcome.complete() {
				return nil, ErrStopUnproven
			}
			return &StopEvidence{host: host, generation: generation, observation: outcome}, nil
		}
		var wait <-chan struct{}
		switch e.state {
		case actWaking:
			if e.wakeCancel != nil {
				e.wakeCancel()
			}
			wait = e.ready
		case actAwake:
			a.beginStopLocked(e)
			wait = e.stopped
		case actStopping:
			wait = e.stopped
		default:
			a.mu.Unlock()
			return nil, ErrStopUnproven
		}
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ErrStopUnproven
		case <-wait:
		}
	}
}

// LiftFence removes the fence FenceAndStop installed at generation, and only
// that one: a fence at any other generation stays, so a caller holding a stale
// generation cannot reopen admission somebody else closed. It reports whether
// it lifted anything. The caller owns the proof that nothing on the far side
// of the fence still needs it closed; the move worker lifts only once this
// box no longer holds the host's route (instance-moves design §6.1, G12).
func (a *Service) LiftFence(host string, generation uint64) bool {
	if a == nil || generation == 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fences[host] != generation {
		return false
	}
	delete(a.fences, host)
	return true
}

func (a *Service) lockFence(ctx context.Context) error {
	timer := time.NewTicker(time.Millisecond)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return ErrStopUnproven
		}
		if a.mu.TryLock() {
			if ctx.Err() != nil {
				a.mu.Unlock()
				return ErrStopUnproven
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ErrStopUnproven
		case <-timer.C:
		}
	}
}
func (a *Service) wakeAllowed(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fences[host] == 0
}
func (a *Service) rememberStopLocked(host string, observation *stopObservation) {
	if a.stopHistory == nil {
		a.stopHistory = make(map[string]*stopObservation)
	}
	if prior := a.stopHistory[host]; prior != nil && prior.uncertain {
		retained := *observation
		retained.uncertain = true
		observation = &retained
	}
	a.stopHistory[host] = observation
}
func maintenanceResponse(w http.ResponseWriter, r *http.Request) {
	edge.MarkAnswered(r)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "5")
	http.Error(w, "instance failed to wake", http.StatusServiceUnavailable)
}

func (a *Service) cleanupFailedWake(ctx context.Context, w *wokenInstance, lease Lease) {
	stopCtx, cancel := context.WithTimeout(context.Background(), actStopTimeout)
	defer cancel()
	if w.proc != nil {
		err := w.proc.Stop(stopCtx)
		w.stopOutcome.mainStop, w.stopOutcome.mainExited = err == nil, w.proc.Exited()
	}
	// A backend failure may conceal resources beyond the returned handle.
	// Successful cleanup of that handle does not erase the uncertainty.
	if w.rep != nil {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer closeCancel()
		w.stopOutcome.replicaClosed = w.rep.Close(closeCtx) == nil
		w.stopOutcome.leaseReleased = w.stopOutcome.replicaClosed
		return
	}
	w.stopOutcome.leaseReleased = lease.Release(ctx) == nil
}
