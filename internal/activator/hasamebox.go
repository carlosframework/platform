package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA P1a, same-box recovery after expiry (r3.5, invariant I1: no
// second writer on the same box after an agent crash).
//
// When the agent dies with an HA host awake, the host's lock stops
// renewing. No other box takes an expired HA lock of a box that is not
// confirmed terminated (hafresh.ReasonOtherExpired, hatakeover.go), and
// this box is not, so the host comes back only on this box, once the lock
// has expired (up to one lease TTL, lease.LeaseTTL, 15 minutes, after the
// crash), and only on proof that nothing of the host still runs here:
// hafresh.Proofs.SameBoxEmpty, which is sameBoxEmpty.
//
// The exception is a generations lock under the switch's `fast` (storage
// generations slice 4): there the same proof (sameBoxEmptyLive, which also
// refuses a host a departure adoption of this process holds) takes the
// lock before it expires, and the other box's takeover needs only the
// termination proof. Without the proof such a lock is held until expiry.
//
// The proof is root's existing stop-and-prove for nested units; P1a adds
// none. sameBoxEmpty answers true only when all of these hold:
//
//  1. haContained: the row is nested, not unit-backed, on a box whose
//     nested gate passes. A flat row, a unit row, or a box that cannot run
//     nested (no control channel, NestedOK failing) is refused.
//  2. StartupSwept: this agent's startup /sweep stopped every instance
//     unit on the box, of every template (run, seed, sidecar, cmd,
//     generation and the rootfs ones), and proved each one gone: inactive
//     or failed, its cgroup under the host slice empty, and for a rootfs
//     unit also the group systemd reports for it, wherever that is
//     (instancectl's rootfsUnitProven). A sweep that failed, did not run
//     (claim control) or is not wired proves nothing.
//  3. The host is not in acquiredHere. Every unit of a host starts from
//     this activator, for a wake, or for a generation, run, seed or
//     sidecar of an awake entry, and so only after an Acquire of the host
//     by this process. A host this process never acquired has no unit this
//     process started, so the lock is a previous agent process's, and
//     every unit that process started was swept (2). A lock this process
//     wrote is settled by its own stop and marker, and is refused here
//     whatever its pid says (pids repeat across boots).
//  4. hostSliceEmpty: every slice of the host's copy, its own and each
//     capped worker's physically present, reads absent or unpopulated.
//     Every nested unit of the host runs under one of them.
//  5. The host's flat cgroup (under the agent's delegated subtree) reads
//     absent or unpopulated, which needs delegation.
//
// An absent host slice. It counts as empty, because 2 and 3 already place
// every unit of the host, wherever systemd put it: a unit a previous
// process started is proven gone by the sweep, a misplaced rootfs unit's
// reported group included, and this process started none. The one place a
// process of a nested host could live outside both is the flat layout's:
// a process from a flat past of the host, in the agent's own delegated
// subtree, which the sweep never reads. systemd kills the agent service's
// cgroup on a restart, but a process that survived its final SIGKILL
// stays in the cgroup the new agent inherits, so 5 reads it. A box without
// delegation has no subtree to read: nothing tells such a process apart
// from the agent, and the host is refused (cgroup.ErrNoDelegation).
//
// Every refusal is logged (sameBoxAlarm) and fails the wake with
// "same box without emptiness proof: <why>". The proof costs no S3
// request: every read is the box's own.
func (b *ExecBackend) sameBoxEmpty(ctx context.Context, rt registry.Route) func() (bool, error) {
	return func() (bool, error) {
		if err := b.sameBoxProven(rt); err != nil {
			b.sameBox.alarm(rt.Host, err)
			return false, err
		}
		log.Printf("activator: %s: same-box recovery: the startup sweep proved every unit stopped and the host's slice reads empty", rt.Host)
		return true, nil
	}
}

// sameBoxEmptyLive is the emptiness proof the `fast` rows ask about an
// unexpired generations lock of this box (hafresh.Proofs.LiveSameBoxEmpty):
// the same proof, but a refusal raises no alarm, since the lock is then
// held until its expiry as without the flag.
//
// It also refuses a host a departure adoption of this process holds
// (sameBoxState.adoptionHeld): that acquire never marks acquiredHere, and
// before the lock expires nothing else tells its lock from a previous
// process's.
func (b *ExecBackend) sameBoxEmptyLive(rt registry.Route) func() (bool, error) {
	return func() (bool, error) {
		if b.sameBox.isAdoptionHeld(rt.Host) {
			return false, errors.New("a departure adoption of this agent process holds the host")
		}
		if err := b.sameBoxProven(rt); err != nil {
			return false, err
		}
		log.Printf("activator: %s: same-box recovery before the lease expires (storage generations, fast): the startup sweep proved every unit stopped and the host's slice reads empty", rt.Host)
		return true, nil
	}
}

func (b *ExecBackend) sameBoxProven(rt registry.Route) error {
	if err := b.haContained(rt); err != nil {
		return fmt.Errorf("not contained: %w", err)
	}
	if b.StartupSwept == nil || !b.StartupSwept() {
		return errors.New("this agent's startup sweep did not prove every instance unit stopped")
	}
	if b.sameBox.acquiredHere(rt.Host) {
		return errors.New("this agent process acquired the host itself; its own stop and marker settle the lock")
	}
	empty, err := b.hostSliceEmpty(rt)
	if err != nil {
		return fmt.Errorf("the host's slice: %w", err)
	}
	if !empty {
		return errors.New("the host's slice is populated")
	}
	exists, populated, err := b.flatHostEvents(rt.Host)
	if err != nil {
		return fmt.Errorf("the host's flat cgroup: %w", err)
	}
	if exists && populated {
		return errors.New("the host's flat cgroup is populated")
	}
	return nil
}

// flatHostEvents reads host's flat cgroup, carlos-exec@<host> under the
// agent's delegated subtree: absent, or present and populated or not. No
// delegation is cgroup.ErrNoDelegation, never absent.
func (b *ExecBackend) flatHostEvents(host string) (exists, populated bool, err error) {
	if f := b.sameBox.flatEvents; f != nil {
		return f(host)
	}
	root := b.Cgroups.Root()
	if root == "" {
		return true, true, cgroup.ErrNoDelegation
	}
	return readCgroupEvents(filepath.Join(root, cgroup.ExecName(host), "cgroup.events"))
}

// sameBoxAlarmEvery is how often one host's refused same-box recovery is
// logged again while its wakes keep being refused.
const sameBoxAlarmEvery = time.Minute

// sameBoxState is ExecBackend's same-box recovery state: the hosts this
// process has acquired, when each host's refusal was last logged, and the
// flat cgroup read's test seam.
type sameBoxState struct {
	mu       sync.Mutex
	acquired map[string]bool
	// adoptionHeld is the hosts whose lock a departure adoption of this
	// process holds (haadopt.go): marked once its acquire succeeds,
	// cleared once its release succeeds. Only the `fast` same-box row
	// reads it (sameBoxEmptyLive): the adoption acquire never marks
	// acquiredHere, and an expired lock's recovery is left as it was.
	adoptionHeld map[string]bool
	alarmed      map[string]time.Time
	// flatEvents reads a host's flat cgroup. Nil: under Cgroups' root.
	flatEvents func(host string) (exists, populated bool, err error)
}

func (s *sameBoxState) markAdoptionHeld(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adoptionHeld == nil {
		s.adoptionHeld = map[string]bool{}
	}
	s.adoptionHeld[host] = true
}

func (s *sameBoxState) clearAdoptionHeld(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.adoptionHeld, host)
}

func (s *sameBoxState) isAdoptionHeld(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.adoptionHeld[host]
}

func (s *sameBoxState) markAcquired(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acquired == nil {
		s.acquired = map[string]bool{}
	}
	s.acquired[host] = true
}

func (s *sameBoxState) acquiredHere(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acquired[host]
}

// alarm logs a refused same-box recovery, at most once a minute per host.
// The host stays down until the proof holds: no other box takes its lock.
func (s *sameBoxState) alarm(host string, why error) {
	s.mu.Lock()
	now := time.Now()
	last, seen := s.alarmed[host]
	if seen && now.Sub(last) < sameBoxAlarmEvery {
		s.mu.Unlock()
		return
	}
	if s.alarmed == nil {
		s.alarmed = map[string]time.Time{}
	}
	s.alarmed[host] = now
	s.mu.Unlock()
	log.Printf("activator: ALERT %s: same-box recovery refused: %v (the HA lock expired on this box; no other box takes it, so the host stays down until this proof holds)", host, why)
}

// markAcquiredHere records that this process acquired host (any acquire,
// HA or legacy). Nothing removes it: see sameBoxEmpty, 3.
func markAcquiredHere(b *ExecBackend, host string) {
	b.sameBox.markAcquired(host)
	b.suspectHolders.clear(host)
}
