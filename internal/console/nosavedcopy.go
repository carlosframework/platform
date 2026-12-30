package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// An instance tied or moved to a box starts there only from a saved copy of
// its database (#1969). Before a door ties, moves or uncovers instances it
// names the ones with no known saved copy and changes nothing until the
// request carries exactly those back. Accepting lets the door go on. It
// never lets an instance start empty: the box's start rule knows nothing of
// it.
//
// A saved copy is known when an active box of the fleet says, for this very
// record (its created_at), that it saw one in the last savedCopyMaxAge, in
// the storage the next box would read (lease.StoreID). Anything else, an
// old box, an answer never given, an unreadable report, is "not known". The
// word of a box that has since gone silent still counts until it is too
// old: a copy is not deleted while its instance lives, so it is the copy's
// age that matters, not the box's health.

// savedCopyMaxAge is how old a box's sight of a copy may be. Boxes look
// again every 24 hours.
const savedCopyMaxAge = 26 * time.Hour

// codeNoSavedCopy is the 409's code.
const codeNoSavedCopy = "no_saved_copy"

// unsavedInstance is one named instance. CreatedAt tells it from another
// made later under the same name.
type unsavedInstance struct {
	Host      string    `json:"host"`
	App       string    `json:"app"`
	CreatedAt time.Time `json:"created_at"`
}

// acceptedUnsaved is a request's accept_no_saved_copy: the named list as it
// was answered.
type acceptedUnsaved []unsavedInstance

func (a acceptedUnsaved) has(rec provision.Record) bool {
	return slices.ContainsFunc(a, func(u unsavedInstance) bool { return u.Host == rec.Host && u.CreatedAt.Equal(rec.CreatedAt) })
}

// noSavedCopyError is a door's refusal. Boxes are the fleet's boxes whose
// last report does not speak of saved copies (an older release).
type noSavedCopyError struct {
	Instances []unsavedInstance
	Boxes     []string
}

func (e *noSavedCopyError) Error() string { return msgNoSavedCopy(e.Instances) }

// msgNoSavedCopy is what a carlos command from before the question prints.
func msgNoSavedCopy(named []unsavedInstance) string {
	return "nothing changed. the platform knows of no saved copy of the database of " + firstHosts(unsavedHosts(named)) +
		". an instance without one may not start again after it is tied or moved. update the carlos command, then run this again to see the choices"
}

func unsavedHosts(named []unsavedInstance) []string {
	hosts := make([]string, len(named))
	for i, u := range named {
		hosts[i] = u.Host
	}
	return hosts
}

// firstHosts is hosts in a sentence, the first ten in full.
func firstHosts(hosts []string) string {
	const show = 10
	list := strings.Join(hosts[:min(len(hosts), show)], ", ")
	if more := len(hosts) - show; more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return list
}

// writeNoSavedCopy answers err if it is the refusal, and reports whether it
// did.
func writeNoSavedCopy(w http.ResponseWriter, err error) bool {
	var e *noSavedCopyError
	if !errors.As(err, &e) {
		return false
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": e.Error(), "code": codeNoSavedCopy, "instances": e.Instances, "boxes": e.Boxes})
	return true
}

// tiedMove is one record a door is about to tie or move, and the box it
// goes to, "" when that is not decided yet.
type tiedMove struct {
	rec provision.Record
	to  string
}

func relabelMoves(plan []relabel) []tiedMove {
	out := make([]tiedMove, 0, len(plan))
	for _, p := range plan {
		out = append(out, tiedMove{p.rec, p.to})
	}
	return out
}

// savedCopyGate is the refusal of a door that is about to make moves on
// fleet, or nil when every one of them has a known saved copy or is in
// accepted. leaving is the box the door takes out of the fleet, "" for
// none: it is never where an undecided move goes. The caller holds the
// fleet's lock and has written nothing.
func (s *Server) savedCopyGate(ctx context.Context, fleet, leaving string, moves []tiedMove, accepted acceptedUnsaved, now time.Time) error {
	named, silent, err := s.withoutSavedCopy(ctx, fleet, leaving, moves, now)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(named, func(rec provision.Record) bool { return !accepted.has(rec) }) {
		return nil
	}
	e := &noSavedCopyError{Boxes: silent}
	for _, rec := range named {
		e.Instances = append(e.Instances, unsavedInstance{Host: rec.Host, App: rec.App, CreatedAt: rec.CreatedAt})
	}
	return e
}

// withoutSavedCopy is the records of moves with no known saved copy, by
// host, and the active boxes whose last report, however old, says nothing
// about copies: each of them makes undecided moves unknown, so the owner is
// told which. A heartbeat that cannot be read may name any storage, so it leaves the copy
// of every move with no destination unknown. err is the registry's.
func (s *Server) withoutSavedCopy(ctx context.Context, fleet, leaving string, moves []tiedMove, now time.Time) (named []provision.Record, silent []string, err error) {
	if len(moves) == 0 {
		return nil, nil, nil
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, nil, err
	}
	rows, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return nil, nil, err
	}
	active := map[string]bool{}
	for _, b := range rows {
		active[b.Label] = active[b.Label] || b.Status == "active"
	}
	listed, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+fleet+"/")
	if err != nil || !complete {
		log.Printf("console: fleet %s: saved copies: heartbeats: complete %v, %v", fleet, complete, err)
		complete = false
	}
	beats := map[string]status.Box{}
	for _, b := range listed {
		if !active[b.Label] {
			continue
		}
		if b.GeneratedAt.After(now.Add(status.SnapshotPeriod)) {
			complete = false // its clock is wrong: no word about now
			continue
		}
		if b.Metrics == nil {
			b.Metrics = &status.BoxMetrics{}
		}
		if had, ok := beats[b.Label]; ok && had.GeneratedAt.After(b.GeneratedAt) {
			continue // a label used again: the newest report
		}
		beats[b.Label] = b
	}
	for label, b := range beats {
		if b.Metrics.ReplicaStore == "" {
			silent = append(silent, label)
		}
	}
	slices.Sort(silent)
	for _, m := range moves {
		if m.rec.ReplicaAssignment != nil || !fleetLabelsRecord(m.rec) || savedCopyKnown(m, beats, complete, leaving, now) || s.startsStateless(ctx, m.rec, beats) {
			continue
		}
		named = append(named, m.rec)
	}
	slices.SortFunc(named, func(a, b provision.Record) int { return strings.Compare(a.Host, b.Host) })
	return named, silent, nil
}

// savedCopyKnown reports whether some box of beats saw a copy of m's record
// recently enough, in the storage of the box it goes to. When that box is
// not decided it is the storage of every box, as each last reported it, since
// any of them may be chosen: one that is late now may be back by then. One
// that has never reported is not counted, like a box added after. complete
// is whether every report could be read.
func savedCopyKnown(m tiedMove, beats map[string]status.Box, complete bool, leaving string, now time.Time) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(beats)), func(b status.Box) bool {
		c, ok := b.Metrics.SavedCopies[m.rec.Host]
		store := b.Metrics.ReplicaStore
		if !ok || store == "" || !c.CreatedAt.Equal(m.rec.CreatedAt) || now.Sub(c.CheckedAt) > savedCopyMaxAge || c.CheckedAt.After(now.Add(status.SnapshotPeriod)) {
			return false
		}
		if m.to != "" {
			to, ok := beats[m.to]
			return ok && to.Metrics.ReplicaStore == store
		}
		for label, to := range beats {
			if label != leaving && to.Metrics.ReplicaStore != store {
				return false
			}
		}
		return complete
	})
}

// startsStateless reports whether rec is certain to start a release that
// keeps no database, so it needs no saved copy: it follows its channel (no
// pin, no manual or major hold), and both the build a box last started it
// on and the channel's current build are verified stateless. Any doubt,
// an unreadable manifest among them, is false.
func (s *Server) startsStateless(ctx context.Context, rec provision.Record, beats map[string]status.Box) bool {
	serving := ""
	for label, b := range beats {
		if v := b.Metrics.RouteServing[rec.Host]; v != "" && (rec.FleetBox == "" || rec.FleetBox == label) {
			if serving != "" && serving != v {
				return false
			}
			serving = v
		}
	}
	if serving == "" || rec.Pin != "" {
		return false
	}
	policy, err := memoize(ctx, "saved-copy-policy:"+rec.Account+"/"+rec.App, func() (*provision.UpdatePolicy, error) {
		m, err := provision.GetManifest(ctx, s.cfg.Releases, rec.Account, rec.App)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // no manifest, so no policy
		}
		if err != nil {
			return nil, err
		}
		return m.Updates, nil
	})
	if err != nil || !provision.EffectiveUpdates(rec, policy).Default() {
		return false
	}
	head, err := s.replicaSelected(ctx, rec)
	if err != nil || head == nil || !head.Stateless {
		return false
	}
	ran, err := s.versionManifest(ctx, rec.Account, rec.App, serving)
	return err == nil && ran != nil && ran.Stateless
}

// errSavedCopiesUnread is a gate's answer when the fleet's records could not
// be read whole, so nobody can say which instances to name.
var errSavedCopiesUnread = errors.New("the fleet could not be read whole")

const msgSavedCopiesUnread = "could not read the whole fleet. nothing changed. try again"

// errDetachNotTerminated is detachHeld's refusal for a box whose row forgot
// that it holds instances.
var errDetachNotTerminated = errors.New("the box holds instances and its machine is not confirmed terminated")

// detachSavedCopyGate is savedCopyGate for taking box out of its fleet for
// good, by a detach or by confirming its machine gone: the instances tied to
// it move to the fleet's other boxes after. The records are read for every
// box: LabelledAt is cleared when a label is used again, and records may
// still name it. A box they do name is one that has run instances, as
// detachHeld means it: terminated must say its machine is ended, or the
// answer is errDetachNotTerminated, before the question. The mark is put
// back once the detach may go on.
func (s *Server) detachSavedCopyGate(ctx context.Context, box registry.FleetBox, terminated bool, accepted acceptedUnsaved) error {
	if s.cfg.HostClaim || s.cfg.Releases == nil || box.Status != "active" {
		return nil
	}
	recs, _, complete, err := s.fleetInventoryFor(ctx, box.Fleet)
	if err != nil || !complete {
		log.Printf("console: fleet %s/%s: saved copies: records: complete %v, %v", box.Fleet, box.Label, complete, err)
		return errSavedCopiesUnread
	}
	var moves []tiedMove
	for _, rec := range recs {
		if rec.FleetBox == box.Label {
			moves = append(moves, tiedMove{rec: rec})
		}
	}
	if len(moves) > 0 && !terminated {
		return errDetachNotTerminated
	}
	now := time.Now()
	if err := s.savedCopyGate(ctx, box.Fleet, box.Label, moves, accepted, now); err != nil || len(moves) == 0 || box.LabelledAt != 0 {
		return err
	}
	// The passes that move records off a detached box look for the mark.
	reg, err := s.openPassRegistry()
	if err != nil {
		return err
	}
	return reg.MarkFleetBoxLabelled(box.Fleet, box.Label, now.UnixNano())
}

// confirmGoneSavedCopyGate is detachSavedCopyGate for managed box b.
func (s *Server) confirmGoneSavedCopyGate(ctx context.Context, b managedBox, accepted acceptedUnsaved) error {
	if s.cfg.Registry == "" {
		return nil
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return err
	}
	row, err := findFleetBox(reg, b.Fleet, b.Label)
	if err != nil || row == nil {
		return err
	}
	return s.detachSavedCopyGate(ctx, *row, true, accepted)
}

// msgDetachNoSavedCopyPage is the fleet page's Detach when instances would
// be named: the page has no way to accept them, the command does.
func msgDetachNoSavedCopyPage(fleet, label string, named []unsavedInstance) string {
	return fmt.Sprintf("Nothing changed. %d of the instances on %s/%s have no known saved copy of their database, and may not start again on another box. To see them and choose, run carlos fleets detach-box --terminated %s %s", len(named), fleet, label, fleet, label)
}

// growthSavedCopyGate is savedCopyGate for adding boxes boxes to fleet
// whenever it then has two or more: its untied instances must be tied to a
// box before their app can change there, and the tie is where one with no
// saved copy stops starting. label, when set, is the one box being added;
// already active, it is not growth.
func (s *Server) growthSavedCopyGate(ctx context.Context, reg consoleRegistry, fleet, label string, boxes int, accepted acceptedUnsaved) error {
	if s.cfg.HostClaim || s.cfg.Releases == nil || boxes < 1 {
		return nil
	}
	rows, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return err
	}
	active := 0
	for _, b := range rows {
		if b.Status != "active" {
			continue
		}
		if label != "" && b.Label == label {
			return nil
		}
		active++
	}
	if active+boxes < 2 {
		return nil
	}
	recs, _, complete, err := s.fleetInventoryFor(ctx, fleet)
	if err != nil || !complete {
		log.Printf("console: fleet %s: saved copies: records: complete %v, %v", fleet, complete, err)
		return errSavedCopiesUnread
	}
	var moves []tiedMove
	for _, rec := range recs {
		if rec.FleetBox == "" {
			moves = append(moves, tiedMove{rec: rec})
		}
	}
	return s.savedCopyGate(ctx, fleet, "", moves, accepted, time.Now())
}

// answerSavedCopyGate answers a gate's err, and reports whether there was
// one. failed is the door's own message for any other failure.
func answerSavedCopyGate(w http.ResponseWriter, err error, failed string) bool {
	switch {
	case err == nil:
		return false
	case writeNoSavedCopy(w, err):
	case errors.Is(err, errSavedCopiesUnread):
		jsonError(w, http.StatusServiceUnavailable, msgSavedCopiesUnread)
	default:
		log.Printf("console: saved copies: %v", err)
		jsonError(w, http.StatusServiceUnavailable, failed)
	}
	return true
}

// acceptBodyLimit bounds a request that may carry a fleet's named list.
const acceptBodyLimit = 1 << 20
