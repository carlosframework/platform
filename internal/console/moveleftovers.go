package console

import (
	"context"
	"fmt"
	"net/http"

	"github.com/carlosframework/platform/internal/provision"
)

// The move doors' use of the shared admission rule (datatransfer.go, hunt
// H3-M6). A move lands an instance on the target region's copy of its
// host's prefix. When the source has nothing to stage (an instance that
// never woke), the legacy target's first wake promotes nothing and restores
// the target's own prefix, which may hold a deleted record's replica,
// whoever's it was (activator
// TestH3M6MoveOfANeverWokenHostLandsOnTheTargetsLeftover). Every door that
// starts a move asks the rule before its first write: the legacy request,
// the Phase 1 request, and the offline start and stage
// (offlineBeginChecks).
//
// A destination in sight gets the bucket check, as a create does: an
// instance created out of sight before the rule existed was never checked
// there. A move back to a region whose prefix still holds this instance's
// own lineage from an earlier stay is refused with it, until an operator
// removes that copy (the staged copy would have replaced it). Fleet and
// pooled records never reach here (moveGate refuses both).

// moveTransferRefusal is nil when a move of rec to the region code to may
// start, else the shared rule's refusal, worded here whole for the moves
// copy record (approved_moves_copy_test.go reads these sentences).
//
// An offline move already staged to this destination (start, restage)
// finds its own pre-copy at moves/<host>/ in the target bucket
// (internal/host movesoffline_stage.go). That one prefix is exempt only
// for a move the stage door stamped after the rule passed with it empty
// (MoveState.StageChecked). An unstamped staged move into this console's
// sight was staged by an older console, maybe over a deleted record's
// staging: it is refused, and staged again from scratch.
func (s *Server) moveTransferRefusal(ctx context.Context, logTag string, rec *provision.Record, to string) *offlineRefusal {
	if !rec.DataKind() {
		return nil
	}
	host := rec.Host
	mv, staged := offlineStaged(rec)
	own := staged && mv.To == to
	stamped := own && mv.StageChecked == provision.StageCheckedFor(to)
	if own && !stamped && s.leftoverCheckApplies(to, rec.Pool) {
		place := s.offlinePlace(to)
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s was staged for %s before this console checked %s for data left under it. Abort the move and stage it again.", host, place, place)}
	}
	o := s.dataTransferVerdict(ctx, dataTransfer{
		logTag:     logTag,
		recs:       []transferRec{{host, rec.Pool}},
		to:         to,
		ownStaging: stamped,
	})
	p := o.place
	switch o.verdict {
	case transferAdmitted:
		return nil
	case transferHeld:
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s can't move to %s: %s already has data in %s. An operator has to look at it before this can go ahead.", host, p, host, p)}
	case transferUnsure:
		return &offlineRefusal{status: http.StatusServiceUnavailable, msg: fmt.Sprintf("%s can't move to %s: the data in %s could not be checked. Try again.", host, p, p)}
	case transferUnchecked:
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s can't move to %s: this console can't check %s for data a deleted record left under %s. An operator can allow it by completing the hostname history (console hosts-used) with %s scanned.", host, p, p, host, p)}
	case transferNeverChecked:
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s can't move to %s: this console can't check %s for data a deleted record left under %s, and its hostname history can't be completed while host claims or Phase 1 moves are on.", host, p, p, host)}
	case transferReleased:
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s can't move to %s. The hostname was released for import in the home region only.", host, p)}
	case transferUncovered:
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s can't move to %s: %s was not scanned when the hostname history was completed, or the boxes or data bucket there have changed since. An operator can allow it by completing the history again with %s scanned.", host, p, p, p)}
	default:
		return &offlineRefusal{status: http.StatusServiceUnavailable, msg: fmt.Sprintf("%s can't move to %s: the hostname history, or the boxes or data bucket in %s, could not be read. Try again.", host, p, p)}
	}
}
