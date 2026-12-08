package activator

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// unknownSizes holds each host and size value SizedLimit has already
// logged, so a name this box does not know is said once, not on every
// spawn.
var unknownSizes sync.Map

// SizedLimit is the limit rt runs at (#329, spec §5): the size column's row
// when rt.Size names one, else fallback, the build's tier. An empty column
// is fallback exactly, so a box with no policy runs as it did before. A
// non-empty name this box does not know (a newer console's size) logs once
// per host and value and falls back too.
func SizedLimit(rt registry.Route, fallback cgroup.Limit) cgroup.Limit {
	if rt.IsDemo() {
		small, _ := cgroup.SizeByName("small")
		return small.Limit
	}
	if rt.Size == "" {
		return fallback
	}
	if s, ok := cgroup.SizeByName(rt.Size); ok {
		return s.Limit
	}
	if _, seen := unknownSizes.LoadOrStore(rt.Host+"\x00"+rt.Size, struct{}{}); !seen {
		log.Printf("activator: %s: size %q is not one this box knows; using the build's tier", rt.Host, rt.Size)
	}
	return fallback
}

// EffectiveSize is the size row rt's build runs at on this box:
// SizeOf(gb.GenTier(rt, build)), standard when the tier is no row. gb is
// the backend the activator already spawns through: production's
// *SplitBackend (which answers TierDefault for a unit-backed row) or an
// *ExecBackend.
func EffectiveSize(gb interface {
	GenTier(registry.Route, string) cgroup.Limit
}, rt registry.Route, build string) cgroup.Size {
	if s, ok := cgroup.SizeOf(gb.GenTier(rt, build)); ok {
		return s
	}
	s, _ := cgroup.SizeByName("standard")
	return s
}

// SizeBackend is the optional Backend capability behind a live size change
// (#329, spec §5.4 rev 10): root's /size verb for a nested host.
// ResizeLive sets rt's slice to size's CPU and IO shares and answers the
// slice's read-back; memory never changes while the instance runs. A host
// with no live change (another layout, a channel without the verb, a
// unit-backed row) answers errSizeNotLive.
type SizeBackend interface {
	ResizeLive(ctx context.Context, rt registry.Route, size cgroup.Size) (instancectl.SizeReadBack, error)
}

var (
	_ SizeBackend = (*ExecBackend)(nil)
	_ SizeBackend = (*SplitBackend)(nil)
)

// sizeBackstop is how often an awake entry compares its size column with
// what it last acted on when no NoteSize has said it moved: the backstop
// for a missed note. It reads only the local registry, never the store
// (spec §3a). Each entry's clock starts at its wake, so entries do not
// compare together.
const sizeBackstop = 5 * time.Minute

// genTierer is the tier source EffectiveSize reads.
type genTierer interface {
	GenTier(registry.Route, string) cgroup.Limit
}

// sizedDefault is the tier source of a backend with no GenTier: the size
// column over the default tier.
type sizedDefault struct{}

func (sizedDefault) GenTier(rt registry.Route, _ string) cgroup.Limit {
	return SizedLimit(rt, cgroup.TierDefault)
}

// tierSource is the Service's backend as EffectiveSize's tier source:
// production's *SplitBackend (Ruling C1), which answers TierDefault for a
// unit-backed row.
func (a *Service) tierSource() genTierer {
	if gt, ok := a.backend.(genTierer); ok {
		return gt
	}
	return sizedDefault{}
}

// genUnitOf is the generation unit g serves from: g.N when the entry runs
// in a generation unit of its own (not a worker, and the generation bound
// a socket of its own, so startRole started it through GenControl), else 0,
// the run template's slice alone. A canonical handle is numbered with
// generations off too, but no unit has that number (Astra plan R1-8). The
// size controller uses this generation number for live resizing.
func genUnitOf(rt registry.Route, g Gen) uint64 {
	if !g.Worker && linksCanonical(rt, g) {
		return g.N
	}
	return 0
}

// SizeState is an awake instance's size (#329): Unit is the observed unit,
// Sandbox its family, and Gen is the generation unit
// it serves from (0: the slice alone), Raised that a swap holds the parent,
// and Want the size its route and build run at now. Memory reaches Want at
// the next start or swap (spec §5.4 rev 10); until then the status shows
// the change pending.
type SizeState struct {
	// Unit and Sandbox come from the retained handle, never from box policy.
	Unit    string
	Sandbox execsandbox.Family
	Gen     uint64
	Raised  bool
	Want    cgroup.Size
}

// SizeState answers for an awake instance that is not a worker.
func (a *Service) SizeState(host string) (SizeState, bool) {
	a.mu.Lock()
	e := a.entries[host]
	if e == nil || e.state != actAwake || e.worker {
		a.mu.Unlock()
		return SizeState{}, false
	}
	st := SizeState{Gen: genUnitOf(e.route, e.gen), Raised: e.ops.raised}
	if p, ok := e.proc.(interface {
		UnitIdentity() (string, execsandbox.Family)
	}); ok {
		st.Unit, st.Sandbox = p.UnitIdentity()
	}
	rt, build := a.sizedRouteLocked(e), e.gen.Build
	a.mu.Unlock()
	st.Want = EffectiveSize(a.tierSource(), rt, build)
	return st, true
}

// sizedRouteLocked is e's route with the size column the size pass last
// read (pendingSize), or e.route as it woke when no pass has read one: the
// route a swap's successor starts from and SizeState's Want. It is a copy;
// e.route is not changed. The caller holds a.mu.
func (a *Service) sizedRouteLocked(e *actEntry) registry.Route {
	rt := e.route
	if e.pendingSizeSet {
		rt.Size = e.pendingSize
	}
	return rt
}

// workerRouteLocked is e's route with the process_sizes column the size
// pass last read (pendingProcessSizes) and the signed policy's expiry read
// with it (pendingPolicyExpiresAt), or e.route as it woke when no pass has
// read one: the route a worker start reads its size from (#1743), and
// judges that size's expiry by (workerSizingFor). Only those two are
// overlaid, always together: Size stays the wake's, as for every other
// spawn on the running host (see pendingSize), and sizedRouteLocked's
// swap of it is the successor's alone. It is a copy; e.route is not
// changed. The caller holds a.mu.
func (a *Service) workerRouteLocked(e *actEntry) registry.Route {
	rt := e.route
	if e.pendingProcessSizesSet {
		rt.ProcessSizes, rt.PolicyExpiresAt = e.pendingProcessSizes, e.pendingPolicyExpiresAt
	}
	return rt
}

// NoteSize says host's size column may have moved (the agent's
// PolicyChanged): the next sweep compares it at once rather than at the
// backstop. It never blocks on anything but a.mu.
func (a *Service) NoteSize(host string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.entries[host]; e != nil {
		e.sizeDirty = true
	}
}

// sizeEligibleLocked reports whether e may start a live size change now: it
// is the host's awake instance entry, not a worker, and nothing else holds
// its parent (no member, no raised parent, no restore or resize in
// flight). The caller holds a.mu.
func (a *Service) sizeEligibleLocked(e *actEntry) bool {
	return !a.shuttingDown && a.entries[e.host] == e && e.state == actAwake && !e.worker &&
		e.route.Kind == "instance" && len(e.ops.members) == 0 &&
		!e.ops.raised && !e.ops.restoring && !e.ops.resizing
}

// sizeSnap is what a size pass took from its entry under a.mu.
type sizeSnap struct {
	sb    SizeBackend
	gt    genTierer
	rt    registry.Route
	g     Gen
	seen  string
	dirty bool
	owed  bool
	// procSeen is the process_sizes column the entry last acted on, and
	// expSeen the policy_expires_at column read with it.
	procSeen string
	expSeen  string
}

// retrySizeLocked starts a live size pass for e when one is due (#329,
// spec §5.4): NoteSize marked the column moved, a previous CPU and IO write
// is owed, or the slow backstop compare is due. Otherwise it does nothing
// at all. The pass first compares the column off a.mu, holding nothing
// back (preflight C6), and only a change takes the resizing mark, after
// the eligibility checks again. The caller holds a.mu; called from the
// sweep (finishPendingStops), patterned on retryParentRestoreLocked.
func (a *Service) retrySizeLocked(e *actEntry) {
	if e.sizeChecking || !a.sizeEligibleLocked(e) {
		return
	}
	sb, ok := a.backend.(SizeBackend)
	if !ok {
		return
	}
	now := a.now()
	if !e.sizeSeenSet {
		// The wake's fresh row: the size the entry was started at.
		e.sizeSeen, e.sizeSeenSet, e.sizeCheckedAt = e.route.Size, true, now
		e.processSizesSeen, e.policyExpirySeen = e.route.ProcessSizes, e.route.PolicyExpiresAt
	}
	dirty, owed := e.sizeDirty, e.sizeOwed
	if !dirty && !owed && now.Sub(e.sizeCheckedAt) < sizeBackstop {
		return
	}
	e.sizeChecking, e.sizeDirty, e.sizeCheckedAt = true, false, now
	go a.sizePass(e, sizeSnap{sb: sb, gt: a.tierSource(), rt: e.route, g: e.gen,
		seen: e.sizeSeen, dirty: dirty, owed: owed, procSeen: e.processSizesSeen, expSeen: e.policyExpirySeen})
}

// endSizeCheck ends a pass that wrote nothing. redo keeps the change marked
// for the next sweep.
func (a *Service) endSizeCheck(e *actEntry, redo bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e.sizeChecking = false
	if redo {
		e.sizeDirty = true
	}
}

// sizePass is one live size pass, off a.mu. It reads only snapshots of the
// entry; every entry field is read and written under a.mu.
//
// With no operator change (the size and process_sizes columns are what the
// entry last acted on) and no write owed it ends after the registry read,
// with no root call. A change of process_sizes is recorded for the
// workers' next starts and is never a root call either (#1743); so is a
// row with process sizes whose policy expiry alone moved (a re-sign that
// kept the sizes), so a renewed grant is not judged by the old expiry. A
// row with no process sizes never records an expiry: the plain pass is
// today's.
// Otherwise it sends the effective size once: root sets the slice's CPU
// and IO shares and never memory (spec §5.4 rev 10). Before the call the
// size is recorded as pending, whatever the call's outcome: the next swap's
// successor sizes its memory from it, and the next wake reads the column
// afresh (Astra plan R6-1). The awake entry's route, which a sidecar start
// on the running host spawns from, is never changed. The call is applied when the read-back shows the size's
// shares; anything else leaves the CPU and IO write owed, and the next
// sweep sends it again. A refusal (root under host claims, a host with no
// live change) is not retried.
func (a *Service) sizePass(e *actEntry, s sizeSnap) {
	host := s.rt.Host
	fresh := s.rt
	if a.Routes != nil {
		r, err := a.Routes.Get(host)
		if err != nil {
			// The compare did not happen. A backstop pass started clean and
			// has already moved the backstop clock, so the entry is marked
			// for the next sweep whatever started this pass.
			log.Printf("activator: %s: size check: route lookup: %v (retried next sweep)", host, err)
			a.endSizeCheck(e, true)
			return
		}
		if r == nil {
			a.endSizeCheck(e, s.dirty)
			return
		}
		fresh = *r
	}
	sizesMoved := fresh.ProcessSizes != s.procSeen
	workersMoved := sizesMoved || (fresh.ProcessSizes != "" && fresh.PolicyExpiresAt != s.expSeen)
	if !s.owed && fresh.Size == s.seen && !workersMoved {
		a.endSizeCheck(e, false)
		return
	}

	a.mu.Lock()
	if workersMoved && a.entries[e.host] == e && e.state == actAwake {
		// The workers' column, or its policy's expiry, moved (#1743). It
		// is recorded first, and whatever else this pass does: it is no
		// write to the copy's parent, so it waits for no swap, restore or
		// resize, and a web write that fails below is retried without it.
		// Each worker takes its size at its own next start
		// (workerRouteLocked), judged by the expiry read with it; nothing
		// is asked of root here, and e.route is never written.
		e.processSizesSeen, e.policyExpirySeen = fresh.ProcessSizes, fresh.PolicyExpiresAt
		e.pendingProcessSizes, e.pendingPolicyExpiresAt, e.pendingProcessSizesSet = fresh.ProcessSizes, fresh.PolicyExpiresAt, true
		if sizesMoved {
			log.Printf("activator: %s: process sizes %q: each worker takes its size at its next start", host, fresh.ProcessSizes) // PZ-R33
		}
	}
	if !s.owed && fresh.Size == s.seen {
		// A workers-only change: no web resize is owed, so the pass ends
		// here, before the resize mark and with no size call.
		e.sizeChecking = false
		a.mu.Unlock()
		return
	}
	if !a.sizeEligibleLocked(e) || e.gen.N != s.g.N {
		// A swap, a restore or a stop began since the snapshot: the change
		// stays marked, and the next sweep that finds the entry eligible
		// sends it.
		e.sizeChecking, e.sizeDirty = false, true
		a.mu.Unlock()
		return
	}
	// The column is read and the entry is the one the snapshot was taken
	// from: it is recorded as pending now, whatever the CPU and IO write
	// below does, so the next swap sizes its memory from it. Only the CPU
	// and IO write can be owed. e.route is never written: see pendingSize.
	e.sizeSeen, e.pendingSize, e.pendingSizeSet = fresh.Size, fresh.Size, true
	done := make(chan struct{})
	e.ops.resizing, e.ops.resizeDone = true, done
	a.mu.Unlock()

	want := EffectiveSize(s.gt, fresh, s.g.Build)
	ctx, cancel := context.WithTimeout(context.Background(), instancectl.DeadlineControl)
	rb, err := s.sb.ResizeLive(ctx, fresh, want)
	cancel()
	refused := errors.Is(err, instancectl.ErrSizeRefused) || errors.Is(err, errSizeNotLive)
	sh := want.Shares
	applied := err == nil && rb.CPUQuotaPercent == sh.CPUQuotaPercent && rb.CPUWeight == sh.CPUWeight && rb.IOWeight == sh.IOWeight

	a.mu.Lock()
	e.sizeOwed = !applied && !refused
	e.ops.resizing, e.ops.resizeDone, e.sizeChecking = false, nil, false
	a.mu.Unlock()
	close(done)

	switch {
	case applied:
		log.Printf("activator: %s: size %s: cpu and io applied live; memory changes at the next start", host, want.Name)
	case refused:
		log.Printf("activator: %s: size %s not applied live: %v; it takes effect at the next start", host, want.Name, err)
	case err == nil:
		log.Printf("activator: %s: size %s: the slice reads back cpu quota %d%%, cpu weight %d, io weight %d (retried next sweep)", host, want.Name, rb.CPUQuotaPercent, rb.CPUWeight, rb.IOWeight)
	default:
		log.Printf("activator: %s: size %s: %v (retried next sweep)", host, want.Name, err)
	}
}
