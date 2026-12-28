package console

import (
	"context"
	"log"
	"net/http"

	"github.com/carlosframework/platform/internal/provision"
)

// The one admission rule for binding data-kind records to storage (hunt
// H3-M6, Paul's ruling 2026-11-30: refuse up front, one shared rule).
//
// A box keeps a record's database under its HOST alone, and a deleted
// record's data stays where it was. Any door that puts a data-kind record
// on storage it was not on (a create, a move's start or stage, an app's
// placement onto a fleet or back home) can hand that record another
// owner's data unless the destination is proved free of it. Every such
// door calls the rule (dataTransferVerdict) before its first write;
// TestEveryDataTransferDoorAsksTheSharedRule fails a door that does not.
//
// The rule, per record, by where the destination's data lives:
//   - In sight (a data bucket here, unpooled, the console's own region):
//     the bucket's replica and staging prefixes are checked for each host
//     (hostHoldsReplicaData). Held is 409, unreadable is 503.
//   - Out of sight (another region's bucket, a fleet): admitted only when
//     the hostname history is active AND the destination was examined and
//     is still covered: hostsTargetRefusal (examined, not closed) and
//     hostsCoverageRefusal (no box or bucket added since), the facts a
//     create already meets. Every host that ever held data in an examined
//     target was marked. New names and retries of their own imports
//     have no earlier owner. An operator release proves only home storage
//     clean, so a released name cannot move out of sight (#2002).
//     A record created before activation is not proved clean:
//     marks are first-wins and pass while incomplete, and activation marks
//     a host once whether a live record, a leftover, or both named it. Such
//     a never-woken record moved to a target holding another owner's
//     leftover is the residual this rule does not close; each console
//     needs a one-time audit at activation (its live data records older
//     than activation, against the other targets' buckets). Anything else
//     is 409, telling an operator what to run; an unreadable history is
//     503.
//   - Neither (a pooled record, a console with no data bucket): the data a
//     deleted record left is on a box's disk, which the console cannot
//     read. Not proved safe; it is the box owner binding's to refuse
//     (docs/superpowers/notes/2026-11-30-h3-m6-box-owner-binding.md).
//
// A transfer with no data-kind record admits at once.

// transferRec is one data-kind record the door binds: its host and pool.
type transferRec struct{ host, pool string }

// dataTransfer is one door's request, as the rule needs it.
type dataTransfer struct {
	logTag string
	// recs are the data-kind records the door binds at to. A create
	// passes the record it would write.
	recs []transferRec
	// A create still has to win its mark. Moves and placement bind
	// existing records whose history must already be readable.
	creating bool
	// files: leftover published files count as data too (hostHoldsFiles).
	// Never for a move or a placement: the instance may have published
	// them itself.
	files bool
	// seeded: with files, a high availability lock counts as well.
	seeded bool
	// to is the destination in the record's Region form ("" home,
	// "fleet/<name>").
	to string
	// ownStaging is the id of the offline move the record carries, staged to
	// this destination by a stage door that passed this rule
	// (MoveState.StageChecked): its own pre-copy (moves.OfflineReplicaPrefix)
	// is not a leftover, so that one prefix is not counted. Another move's
	// is, and so are the replica prefix, its generations and moves/<host>/.
	// "" for none.
	ownStaging string
	// what opens every refusal dataTransferRefusal words: "acme can't be
	// created in ie", given the destination's label. The move doors word
	// their own (moveTransferRefusal).
	what func(place string) string
	// taken and unsure, when set, replace the in-sight answers (the create
	// doors' approved sentences).
	taken  func(host string) string
	unsure string
	// unchecked, when set, replaces the out-of-sight refusal for a history
	// that is not active (the place door: completing the history would not
	// admit a place, which an active history refuses outright).
	unchecked func(place, host string) string
}

// transferVerdict is the rule's answer.
type transferVerdict int

const (
	transferAdmitted     transferVerdict = iota
	transferHeld                         // 409: in sight, data at the host's prefixes
	transferUnsure                       // 503: in sight, the bucket could not be read
	transferUnchecked                    // 409: out of sight, history not active
	transferNeverChecked                 // 409: out of sight, claims or Phase 1 on
	transferReleased                     // 409: import release only checked home storage
	transferUncovered                    // 409: out of sight, not examined or not covered
	transferUnreadable                   // 503: out of sight, history or roster unreadable, or the history's check still running
)

// transferOutcome is the verdict, the host it is about, and the
// destination's label.
type transferOutcome struct {
	verdict     transferVerdict
	host, place string
}

// dataTransferVerdict is the rule itself. Every door reaches it, through
// dataTransferRefusal or moveTransferRefusal.
func (s *Server) dataTransferVerdict(ctx context.Context, t dataTransfer) transferOutcome {
	if len(t.recs) == 0 {
		return transferOutcome{}
	}
	place := s.offlinePlace(t.to)
	outOfSight := ""
	for _, rec := range t.recs {
		switch {
		case s.leftoverCheckApplies(t.to, rec.pool):
			held, err := s.hostHoldsReplicaDataBeside(ctx, rec.host, t.ownStaging)
			if err != nil {
				log.Printf("console: %s: leftover replica check for %s: %v", t.logTag, rec.host, err)
				return transferOutcome{transferUnsure, rec.host, place}
			}
			if held {
				log.Printf("console: %s: refused: %s still holds replica data (H3-M6)", t.logTag, rec.host)
				return transferOutcome{transferHeld, rec.host, place}
			}
			if t.files {
				held, err := s.hostHoldsFiles(ctx, rec.host, t.seeded)
				if err != nil {
					log.Printf("console: %s: leftover files check for %s: %v", t.logTag, rec.host, err)
					return transferOutcome{transferUnsure, rec.host, place}
				}
				if held {
					log.Printf("console: %s: refused: %s still holds files from a deleted record (#2113)", t.logTag, rec.host)
					return transferOutcome{transferHeld, rec.host, place}
				}
			}
		case s.leftoverOutOfSight(t.to, rec.pool):
			if outOfSight == "" {
				outOfSight = rec.host
			}
		}
	}
	if outOfSight == "" {
		return transferOutcome{}
	}
	mode, pending, err := s.hostsStanding(ctx)
	if err != nil {
		log.Printf("console: %s: read the hostname history's mode: %v", t.logTag, err)
		return transferOutcome{transferUnreadable, outOfSight, place}
	}
	if pending {
		// Active, but its start-up check has not passed: it may have lost
		// marks, so it vouches for nothing yet (#1952).
		log.Printf("console: %s: refused: %s's data would be in %q, out of this console's sight, and the hostname history's start-up check has not passed yet", t.logTag, outOfSight, t.to)
		return transferOutcome{transferUnreadable, outOfSight, place}
	}
	if mode != provision.HostsModeActive {
		log.Printf("console: %s: refused: %s's data would be in %q, out of this console's sight, and the hostname history is %s (H3-M6)", t.logTag, outOfSight, t.to, mode)
		if s.cfg.HostClaim || s.cfg.MovesEnabled {
			return transferOutcome{transferNeverChecked, outOfSight, place}
		}
		return transferOutcome{transferUnchecked, outOfSight, place}
	}
	for _, check := range []func(context.Context, string) *doorRefusal{s.hostsTargetRefusal, s.hostsCoverageRefusal} {
		if ref := check(ctx, t.to); ref != nil {
			if ref.Status == http.StatusServiceUnavailable {
				return transferOutcome{transferUnreadable, outOfSight, place}
			}
			log.Printf("console: %s: refused: %q was not examined, or is not covered as recorded, by the active hostname history (H3-M6)", t.logTag, t.to)
			return transferOutcome{transferUncovered, outOfSight, place}
		}
	}
	if !t.creating {
		// Activation keeps only the first source for a name. Even a mark
		// naming the home box cannot rule out a second copy elsewhere.
		for _, rec := range t.recs {
			if !s.leftoverOutOfSight(t.to, rec.pool) {
				continue
			}
			mark, err := readHostMark(ctx, s, rec.host)
			if err != nil || mark == nil || mark.Host != rec.host {
				log.Printf("console: %s: missing or unreadable hostname history for %s", t.logTag, rec.host)
				return transferOutcome{transferUnreadable, rec.host, place}
			}
			if mark.Import != nil && mark.Import.Evidence != "" {
				log.Printf("console: %s: refused: import release for %s does not cover %q (H3-M6)", t.logTag, rec.host, t.to)
				return transferOutcome{transferReleased, rec.host, place}
			}
		}
	}
	return transferOutcome{}
}

// dataTransferRefusal is the rule worded for the create and place doors:
// nil when admitted, else the refusal.
func (s *Server) dataTransferRefusal(ctx context.Context, t dataTransfer) *doorRefusal {
	o := s.dataTransferVerdict(ctx, t)
	if o.verdict == transferAdmitted {
		return nil
	}
	what := t.what(o.place)
	switch o.verdict {
	case transferHeld:
		if t.taken != nil {
			return &doorRefusal{Status: http.StatusConflict, Msg: t.taken(o.host)}
		}
		return &doorRefusal{Status: http.StatusConflict, Msg: msgTransferHeld(what, o.host, o.place)}
	case transferUnsure:
		if t.unsure != "" {
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: t.unsure}
		}
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: what + ": the data in " + o.place + " could not be checked. Try again."}
	case transferUnchecked:
		if t.unchecked != nil {
			return &doorRefusal{Status: http.StatusConflict, Msg: t.unchecked(o.place, o.host)}
		}
		return &doorRefusal{Status: http.StatusConflict, Msg: msgTransferUnchecked(what, o.place, o.host)}
	case transferNeverChecked:
		return &doorRefusal{Status: http.StatusConflict, Msg: msgTransferNeverChecked(what, o.place, o.host)}
	case transferReleased:
		return &doorRefusal{Status: http.StatusConflict, Msg: what + ". The import release for " + o.host + " covers only the home region."}
	case transferUncovered:
		return &doorRefusal{Status: http.StatusConflict, Msg: msgTransferUncovered(what, o.place)}
	default:
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgTransferUnreadable(what, o.place)}
	}
}

// The rule's sentences. what is the door's opening ("acme can't move to
// uk"), place the destination's label, host the record's hostname.
func msgTransferHeld(what, host, place string) string {
	return what + ": " + host + " already has data in " + place + ". An operator has to look at it before this can go ahead."
}

func msgTransferUnreadable(what, place string) string {
	return what + ": the hostname history, or the boxes or data bucket in " + place + ", could not be read. Try again."
}

func msgTransferUnchecked(what, place, host string) string {
	return what + ": this console can't check " + place + " for data a deleted record left under " + host +
		". An operator can allow it by completing the hostname history (console hosts-used) with " + place + " scanned."
}

// msgPlaceUnchecked is the place door's out-of-sight refusal with the
// history not active. Completing the history is no way through: an active
// history refuses every place (S3, msgPlacementFixed).
func msgPlaceUnchecked(app, place, host string) string {
	return app + "'s instances can't move to " + place + ": this console can't check " + place + " for data a deleted record left under " + host +
		", so their placement can't be changed."
}

func msgTransferNeverChecked(what, place, host string) string {
	return what + ": this console can't check " + place + " for data a deleted record left under " + host +
		", and its hostname history can't be completed while host claims or Phase 1 moves are on."
}

func msgTransferUncovered(what, place string) string {
	return what + ": " + place + " was not scanned when the hostname history was completed, or the boxes or data bucket there have changed since." +
		" An operator can allow it by completing the history again with " + place + " scanned."
}
