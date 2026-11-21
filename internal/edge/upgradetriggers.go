package edge

// Re-checking open upgrades when what they were admitted under moves (#186
// whole-branch review R1 P2-3; Paul, rule 2, 2026-11-21: connect the
// triggers). An admitted upgrade is kept only while upgradeSelection still
// answers it ownerLocal with its tenancy, and that answer reads three
// inputs, each with its own trigger for sweepUpgrades
// (TestUpgradeInputsHaveSweepTriggers pins the table):
//
//   - the routing table (Edge.upstreams), published only by Reload, which
//     sweeps right after its swap;
//   - the home map's snapshot (homeMap.snap: the fold, whether it was read,
//     this box's own admission posture), published by refreshHosts, which
//     wakes the sweep when one of those changed (ownershipInputsChanged);
//   - the mirrored mesh keys (homeMap.keyCurrent, keyNext), replaced by
//     refreshKeys, which wakes the sweep when the pair changed.
//
// The home map itself (Edge.homes) is installed once, by ArmHomeMap before
// serving, which sweeps after installing it.
//
// Lock order. The home map's wake runs under homeMap.refreshMu (refreshHosts
// and refreshKeys run under it), after homeMap.mu and homeMap.keyMu are
// released; sweepUpgrades then takes Edge.open.mu, and under it the
// re-check reads the snapshot and the keys (homeMap.mu and keyMu, read
// locks). So: refreshMu -> open.mu -> homeMap.mu / keyMu. Reload's sweep is
// reloadMu -> open.mu -> homeMap.mu / keyMu. Nothing holding open.mu,
// homeMap.mu or keyMu takes refreshMu or reloadMu (the sweep never
// refreshes or reloads, and releases streams on their own goroutines), and
// neither path takes the other's outer lock, so there is no cycle.

import (
	"bytes"
	"reflect"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// ownAdmissionAware reports whether this box's own edges file, as s read
// it, carries any admission state (box role, admitted, drained). resolveName
// marks this box's local claims admission-aware by it.
func (s *homeSnapshot) ownAdmissionAware(self string) bool {
	own := s.files[edgesfile.Key(self)]
	return len(own.BoxRole) > 0 || len(own.Admitted) > 0 || len(own.Drained) > 0
}

// ownershipInputsChanged reports whether next differs from prev in anything
// the ownership verdict and the path selection read from a snapshot
// (resolveName, exactPathRoute): the fold, whether a read landed, and this
// box's own admission posture. A difference elsewhere in the fold (an asset
// view, an address) also counts: a needless sweep only re-checks.
func ownershipInputsChanged(prev, next *homeSnapshot, self string) bool {
	return prev.read != next.read || prev.ownAdmissionAware(self) != next.ownAdmissionAware(self) ||
		!reflect.DeepEqual(prev.hosts, next.hosts)
}

// meshKeysChanged reports whether a key pair moved.
func meshKeysChanged(current, next, newCurrent, newNext []byte) bool {
	return !bytes.Equal(current, newCurrent) || !bytes.Equal(next, newNext)
}

// wakeUpgrades runs the map's upgrade wake (Edge.sweepUpgrades on the
// edge's own map, newHomeMap; nil elsewhere). Called with refreshMu held and
// mu and keyMu released (see the lock order above).
func (m *homeMap) wakeUpgrades() {
	if m.upgradeWake != nil {
		m.upgradeWake()
	}
}
