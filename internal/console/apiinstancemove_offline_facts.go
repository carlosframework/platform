package console

import (
	"fmt"
	"net/http"
	"slices"
)

// offlineBoxFacts refuses a start or a stage over a live link the target
// box still holds for the host (#339), read from the box's status report
// (status.OfflineMoveFacts), which the box writes while the instance still
// serves. The landing fails its release item over any such link that does
// not name the sealed build, at flip, with the instance offline; the
// report names the link and not its build, so the door refuses any link,
// and a list the box could not report whole as well. A box whose report
// carries no facts says nothing, and the landing keeps its own check
// behind this one. offlineSelect has already required exactly one target
// box. Neither name in the sentences is a tenant's: host is the record's
// host, a validated hostname, and the box is named as every other door
// sentence names it, from its edges file, which only a box writes. The
// link names in the report are never printed, only compared with host.
func offlineBoxFacts(f offlineFleet, host, to string) *offlineRefusal {
	for _, b := range f.boxesAt(to) {
		m := f.metrics[b.Box]
		if m == nil || m.OfflineMove == nil {
			continue
		}
		if slices.Contains(m.OfflineMove.StaleLiveLinks, host) {
			return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s still holds a live link for %s from when it last ran there. stage and start refuse until it is cleared, since a mismatched link fails the move only after %s is offline. see the offline move runbook", b.Box, host, host)}
		}
		if m.OfflineMove.StaleLiveLinksOverflow {
			return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s holds more live links than it can report, so stage and start cannot tell whether one is for %s. see the offline move runbook", b.Box, host)}
		}
	}
	return nil
}
