package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/termfence"
)

// Region HA P1b-1, the takeover of a terminated holder's host.
//
// An HA lock that expired while another box held it is taken only when
// that box's instance is confirmed terminated: hafresh.DecideAcquire asks
// hafresh.Proofs.OwnerTerminated, which is ownerTerminated, only for an
// expired lock of another box's non-empty instance id, so an unexpired
// lock is held without asking (N-HA9). The answer is EC2's, in this box's
// own account and region (termfence.Confirmer): a stopped, running or
// unknown instance, another account or region, or a describe that failed,
// refuses the wake and nothing is written. The host then stays down until
// the holder comes back and releases it, or EC2 confirms it terminated.

// ownerTerminated is the takeover proof for rt's acquire: nil (no
// takeover) when OwnerTerminated is not wired. A confirmed termination is
// logged; a refused proof is logged at most once a minute per host.
func (b *ExecBackend) ownerTerminated(ctx context.Context, rt registry.Route) func(iid string) (bool, error) {
	if b.OwnerTerminated == nil {
		return nil
	}
	return func(iid string) (bool, error) {
		gone, err := b.OwnerTerminated(ctx, iid)
		b.reportTakeover(ctx, rt, iid, gone, err)
		return gone, err
	}
}

func (b *ExecBackend) reportTakeover(ctx context.Context, rt registry.Route, iid string, gone bool, err error) {
	cause := "visitor"
	ref, finalizer := ctx.Value(adoptionCauseKey{}).(string)
	if finalizer {
		cause = "departure-finalize"
	}
	if !gone || err != nil {
		b.takeover.alarm(rt.Host, iid, cause, err)
		if finalizer && b.Page != nil && b.takeover.claimPage(rt.Host, time.Now()) {
			if ref == "" {
				ref = iid
			}
			// A fresh, bounded context: the scan's own may already be spent
			// (the refusal can be its timeout), and the send must not eat
			// the scan's budget for later hosts.
			pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if perr := b.Page(pctx, alerting.LevelWarning, fmt.Sprintf(takeoverPageSubject, ref), fmt.Sprintf(takeoverPageBody, ref, rt.Host, "termination_unproven")); perr != nil {
				log.Printf("ha_takeover host=%s page failed: %v", rt.Host, perr)
			}
			cancel()
		}
		return
	}
	b.suspectHolders.clear(rt.Host)
	if cause == "departure-finalize" {
		log.Printf("ha_takeover host=%s iid=%s cause=departure-finalize confirmed=%t error=%t", rt.Host, iid, gone, err != nil)
		return
	}
	log.Printf("activator: %s: the holder %s is terminated (EC2) and its lease expired; taking the host over", rt.Host, iid)
}

// takeoverAlarmEvery is how often one host's failed takeover proof is
// logged again while its wakes keep failing.
const takeoverAlarmEvery = sameBoxAlarmEvery

// takeoverState is when each host's failed takeover proof was last logged.
type takeoverState struct {
	mu      sync.Mutex
	alarmed map[string]time.Time
	paged   map[string]time.Time
}

// alarm logs a takeover whose termination proof was refused, at most
// once a minute per host (the twin of sameBoxState.alarm).
func (s *takeoverState) alarm(host, iid, cause string, why error) {
	s.mu.Lock()
	now := time.Now()
	last, seen := s.alarmed[host]
	if seen && now.Sub(last) < takeoverAlarmEvery {
		s.mu.Unlock()
		return
	}
	if s.alarmed == nil {
		s.alarmed = map[string]time.Time{}
	}
	s.alarmed[host] = now
	s.mu.Unlock()
	diagnostic := fmt.Sprintf("termination could not be proven: %v", why)
	switch {
	case why == nil:
		diagnostic = fmt.Sprintf("owner %s is not terminated", iid)
	case errors.Is(why, termfence.ErrOwnerNotTerminated):
		diagnostic = why.Error()
	}
	log.Printf("ha_takeover host=%s iid=%s cause=%s confirmed=false error=%t", host, iid, cause, why != nil)
	log.Printf("activator: ALERT %s: the takeover of %s's expired HA lock is refused: %s (the host stays down until EC2 confirms the holder terminated)", host, iid, diagnostic)
}

// Operator page copy (approved by delegation, one Luna pass, 2026-11-03).
const takeoverPageSubject = "Box %s's duties cannot be recovered"
const takeoverPageBody = "The departed box %s still holds the lock for %s. This box could not prove that the departed box was terminated: %s. The host stays on that box until the proof can be read or the box comes back."

func (s *takeoverState) claimPage(host string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, seen := s.paged[host]; seen && now.Sub(last) < time.Hour {
		return false
	}
	if s.paged == nil {
		s.paged = map[string]time.Time{}
	}
	s.paged[host] = now
	return true
}
