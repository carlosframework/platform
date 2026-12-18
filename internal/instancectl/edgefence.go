package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/edgefence"
)

// The edge fence (#990, plan 2026-11-13-same-box-calls-edge-fence): a
// nested instance reaches the box's own global addresses on TCP 80 and
// 443, the edge, and on nothing else, so an app can call another app on
// its own box by hostname as it can call one on any other box.
//
// The invariant, kept here and nowhere else:
//
//	An instance reaches an address of its own box only on TCP 80 or 443,
//	or the full #367 deny is in place.
//
// An address leaves the slice's IPAddressDeny= only while
// edgefence.Verify passes for it, checked under denyMu after the fence
// was (re)loaded. Every failure applies the full deny. Because nft names
// the slice by the cgroup id it had when the table loaded, a recreated
// slice leaves the rules matching nothing; guardStarts therefore runs the
// readback before every unit start the service asks for, and the slice
// is recreated only by a start (every instance template is Restart=no).
// denyLoop re-reads the fence every tick while it exempts, which bounds
// the one gap left, an nft flush while instances run, to one tick while
// this service is up; Run checks the fence before it serves, because the
// runtime deny drop-in outlives this process.
//
// Group-mode boxes never load the fence: the region HA hairpin owns their
// box-address exemption (internal/hairpin).

// EdgeFenceEnv is the host.env switch: "off" keeps the full #367 deny on
// this box (the operator's rollback without a release).
const EdgeFenceEnv = "CARLOS_EDGE_FENCE"

// edgeFenceGroupBox reports a group-mode box; a var so tests can say.
var edgeFenceGroupBox = groupHairpinMarker

// fenceInternalKey marks the fence's own systemctl calls, which
// guardStarts lets through: checking the fence before the slice start the
// fence itself asks for would wait on denyMu, which the caller holds.
type fenceInternalKey struct{}

// Reasons the fence is not exempting, as the box reports them.
const (
	fenceOffSwitch  = "turned off with " + EdgeFenceEnv + "=off"
	fenceOffGroup   = "a region group box: the group hairpin decides"
	fenceOffNoAddr  = "no public address on this box"
	fenceOffUnwired = "not wired"
	fenceOffClaims  = "host claims mode"
)

// EdgeFenceState is what the box reports: whether same-box calls are on,
// for which addresses, and why not when they are off.
type EdgeFenceState struct {
	On        bool
	Addresses []netip.Addr
	Reason    string
}

// EdgeFence is the fence's state as last applied.
func (s *Server) EdgeFence() EdgeFenceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return EdgeFenceState{On: len(s.fenceAddrs) > 0, Addresses: slices.Clone(s.fenceAddrs), Reason: s.fenceReason}
}

// edgeFenceDeny is the deny for local and the addresses it exempts. The
// exemption is non-empty only when the fence for exactly those addresses
// has just read back as loaded; otherwise deny is local, whole, and
// reason says why. The caller holds denyMu.
func (s *Server) edgeFenceDeny(ctx context.Context, local []netip.Prefix) (deny []netip.Prefix, exempt []netip.Addr, reason string) {
	switch {
	case edgeFenceGroupBox():
		return local, nil, fenceOffGroup
	case s.EdgeFenceOff:
		return local, nil, fenceOffSwitch
	case s.NFT == nil:
		return local, nil, fenceOffUnwired
	case s.ClaimStop != nil:
		// Claim launches start their units with their own systemctl
		// (ClaimUnits), which guardStarts does not see. Host claims are
		// shelved (2026-10-25); until a claim start checks the fence, a
		// claims-mode box keeps the whole deny.
		return local, nil, fenceOffClaims
	}
	addrs := edgefence.Addresses(local)
	if len(addrs) == 0 {
		return local, nil, fenceOffNoAddr
	}
	// nft resolves the slice's path when the table loads, and an empty
	// slice may not exist: start it (a no-op when it runs) so the path
	// names the cgroup the next instance will join.
	internal := context.WithValue(ctx, fenceInternalKey{}, true)
	if out, err := s.Systemctl(internal, "start", InstancesSlice); err != nil {
		return local, nil, fmt.Sprintf("start %s: %s", InstancesSlice, strings.TrimSpace(out+" "+err.Error()))
	}
	if err := edgefence.Verify(ctx, s.NFT, addrs); err != nil {
		if !s.fenceWasLoaded(addrs) {
			err = nil // the first load, or a new address set: nothing to report
		}
		if ierr := edgefence.Install(ctx, s.NFT, addrs); ierr != nil {
			return local, nil, ierr.Error()
		}
		if verr := edgefence.Verify(ctx, s.NFT, addrs); verr != nil {
			return local, nil, verr.Error()
		}
		if err != nil {
			s.logf("instance-control: edge fence: %v; reloaded", err)
		}
	}
	deny = make([]netip.Prefix, 0, len(local))
	for _, p := range local {
		if p.IsSingleIP() && slices.Contains(addrs, p.Addr()) {
			continue
		}
		deny = append(deny, p)
	}
	return deny, addrs, ""
}

// fenceWasLoaded reports whether the fence last applied was for addrs, so
// a readback failure means it went away rather than was never there.
func (s *Server) fenceWasLoaded(addrs []netip.Addr) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Equal(s.fenceAddrs, addrs)
}

// recordFence remembers what the deny just applied exempts. The caller
// holds denyMu and has applied the deny.
func (s *Server) recordFence(exempt []netip.Addr, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.fenceAddrs) > 0 && len(exempt) == 0 {
		s.logf("instance-control: edge fence: off, the full box-address deny applies: %s", reason)
	}
	if len(s.fenceAddrs) == 0 && len(exempt) > 0 {
		s.logf("instance-control: edge fence: on for %v", exempt)
	}
	s.fenceAddrs = slices.Clone(exempt)
	s.fenceReason = reason
	s.fenceRetry = len(exempt) == 0 && !fenceOffSettled(reason)
	s.denyApplied = true
}

// fenceOffSettled reports a reason the fence stays off for until the box
// itself changes: the switch, a group box, claims mode, no public address,
// no nft wired. Any other reason is a failure (a load, a readback, the
// slice's start), which denyLoop retries every tick: the deny is whole
// meanwhile, and same-box calls come back without waiting for a probe.
// (Drill 2026-11-13: a refresh racing `systemctl stop carlos.slice` found
// no slice to load against and stayed off until the next probe.)
func fenceOffSettled(reason string) bool {
	switch reason {
	case fenceOffSwitch, fenceOffGroup, fenceOffNoAddr, fenceOffUnwired, fenceOffClaims:
		return true
	}
	return false
}

// errFenceUnknown refuses a start before this service has applied any
// deny: a deny drop-in left by an earlier process may exempt an address
// whose fence nobody has checked.
var errFenceUnknown = errors.New("edge fence: the box-address deny has not been applied since this service started; refusing the start")

// fenceBeforeStart is guardStarts' check: when the applied deny exempts
// an address, the fence must still read back as loaded, or the deny is
// worked out again (reloading the fence, or the full deny) before the
// start goes ahead. A service with no NFT, and a group box, never exempt
// here and check nothing; a group box's starts stay off the hairpin lock.
// Elsewhere hairpinLocked takes no lock (no group config), so denyMu is
// what serialises this with the deny refresh.
func (s *Server) fenceBeforeStart(ctx context.Context) error {
	if s.NFT == nil || edgeFenceGroupBox() {
		return nil
	}
	s.denyMu.Lock()
	defer s.denyMu.Unlock()
	s.mu.Lock()
	addrs, applied := slices.Clone(s.fenceAddrs), s.denyApplied
	s.mu.Unlock()
	if !applied {
		return errFenceUnknown
	}
	if len(addrs) == 0 {
		return nil
	}
	err := edgefence.Verify(ctx, s.NFT, addrs)
	if err == nil {
		return nil
	}
	s.logf("instance-control: edge fence before a start: %v", err)
	return s.denyLocalAddrsLocked(ctx, false)
}

// startVerbs are the systemctl verbs that can start a unit.
var startVerbs = map[string]bool{"start": true, "restart": true, "try-restart": true, "reload-or-restart": true, "try-reload-or-restart": true}

// guardStarts wraps systemctl so that every start the service asks for
// runs fenceBeforeStart first, whatever the unit: one choke point rather
// than a check at each start site, so a new start site is covered too.
// The fence's own calls (fenceInternalKey) pass straight through.
func (s *Server) guardStarts(raw func(context.Context, ...string) (string, error)) func(context.Context, ...string) (string, error) {
	return func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && startVerbs[args[0]] && ctx.Value(fenceInternalKey{}) == nil {
			if err := s.fenceBeforeStart(ctx); err != nil {
				return "", err
			}
		}
		// #1981: a bound instance unit starts only when marked (startmarks.go).
		if err := markStarts(s.StartMarks, args); err != nil {
			return "", err
		}
		return raw(ctx, args...)
	}
}

// bindEgressFence puts fenceBeforeStart in front of the egress asserter's
// restarts (#328): it restarts instance units with a systemctl of its own,
// which guardStarts does not wrap, after asking RestartAllowed. It also
// hands the asserter restartGate (RestartGate), the jit owner gate for a
// restart.
func (s *Server) bindEgressFence() {
	if s.Egress == nil {
		return
	}
	// Its try-restarts start units too, so they are marked like any other
	// start (#1981, startmarks.go).
	if raw := s.Egress.Systemctl; raw != nil {
		s.Egress.Systemctl = MarkingSystemctl(s.StartMarks, raw)
	}
	// Each restart of a binary unit passes the jit owner gate first (#405
	// rule 4): a drop-in stamped for anyone but the host's current owner
	// is removed and systemd reloaded before the try-restart.
	s.Egress.RestartGate = s.mintRestartGate
	previous := s.Egress.RestartAllowed
	s.Egress.RestartAllowed = func(ctx context.Context) error {
		if err := s.fenceBeforeStart(ctx); err != nil {
			return err
		}
		if previous != nil {
			return previous(ctx)
		}
		return nil
	}
}

// edgeFenceReport is the fence's state for /ready, or nil before this
// service has applied any deny (nothing to report yet).
func (s *Server) edgeFenceReport() *EdgeFenceReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.denyApplied {
		return nil
	}
	if len(s.fenceAddrs) > 0 {
		return &EdgeFenceReport{State: EdgeFenceOn}
	}
	return &EdgeFenceReport{State: EdgeFenceOff, Reason: s.fenceReason}
}

// fenceOffUnread is the reason when the box's addresses could not be read
// and the remembered fence did not read back or reload.
const fenceOffUnread = "the box's addresses could not be read and the fence did not read back"

// fenceWithoutAddresses keeps the invariant when the box's addresses
// cannot be read while the applied deny exempts some for the edge fence
// (review round 1, P1): the fence for the remembered addresses must read
// back, or reload, or the whole deny is rebuilt from what was last
// applied plus those addresses and applied. whole reports that last case.
// The caller holds denyMu.
func (s *Server) fenceWithoutAddresses(ctx context.Context) (whole bool, err error) {
	s.mu.Lock()
	addrs, last := slices.Clone(s.fenceAddrs), slices.Clone(s.lastDeny)
	s.mu.Unlock()
	if len(addrs) == 0 || s.NFT == nil {
		return false, nil
	}
	verr := edgefence.Verify(ctx, s.NFT, addrs)
	if verr == nil {
		return false, nil
	}
	internal := context.WithValue(ctx, fenceInternalKey{}, true)
	if _, serr := s.Systemctl(internal, "start", InstancesSlice); serr == nil {
		if edgefence.Install(ctx, s.NFT, addrs) == nil && edgefence.Verify(ctx, s.NFT, addrs) == nil {
			s.logf("instance-control: edge fence: %v; reloaded (the box's addresses could not be read)", verr)
			return false, nil
		}
	}
	rebuilt := last
	for _, a := range addrs {
		rebuilt = append(rebuilt, netip.PrefixFrom(a, a.BitLen()))
	}
	if err := s.applyLocalDeny(ctx, rebuilt, true); err != nil {
		return false, fmt.Errorf("edge fence: %v; the whole deny could not be applied: %w", verr, err)
	}
	s.recordFence(nil, fenceOffUnread)
	return true, verr
}
