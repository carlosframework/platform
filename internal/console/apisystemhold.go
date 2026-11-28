package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Per-box platform update holds (#1442, B1). A hold rides the channel's
// system pointer (release.SystemHold), which every box already reads, so a
// hold is a pointer write and a serial bump, nothing more. Three ways in,
// all behind apiSystemRoller like every other door in apisystemupdate.go:
// `carlos system update --hold` (the update door, in the promote's own
// write), `carlos system hold` (the hold door, a holds-only rewrite) and
// `carlos system release` (the release door, the same).

// holdRefusal is a hold the console will not write, with the status code
// it answers.
type holdRefusal struct {
	code int
	msg  string
}

func (e holdRefusal) Error() string { return e.msg }

// systemHoldLength reads --for: "" is the default, anything else is a
// duration above zero and at most the cap.
func systemHoldLength(raw string) (time.Duration, error) {
	if raw == "" {
		return release.SystemHoldDefault, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 || d > release.SystemHoldMax {
		return 0, holdRefusal{http.StatusBadRequest, "--for must be a length of time above 0 and at most 24h, such as 2h or 90m"}
	}
	return d, nil
}

// systemHoldReason checks the free-text reason.
func systemHoldReason(raw string) (string, error) {
	reason := strings.TrimSpace(raw)
	if len(reason) > release.SystemHoldReasonMax || strings.ContainsFunc(reason, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", holdRefusal{http.StatusBadRequest, "--reason must be one line of at most 200 characters"}
	}
	return reason, nil
}

// systemHoldTarget finds the box a hold names and refuses one that is not
// in its fleet, not reporting, or on another channel. A fleet box must be
// an active row of its fleet and have a heartbeat inside the window
// `carlos system status` calls UNREACHABLE beyond; a platform box (no
// fleet) must have such a heartbeat under its label.
func (s *Server) systemHoldTarget(ctx context.Context, channel, fleet, label string) (running string, err error) {
	box := release.SystemHoldBox(fleet, label)
	prefix := ""
	if fleet != "" {
		reg, fleets, ferr := s.systemFleets()
		if ferr != nil {
			return "", ferr
		}
		known := false
		for _, f := range fleets {
			known = known || f.Name == fleet
		}
		if !known || reg == nil {
			return "", holdRefusal{http.StatusNotFound, "there is no fleet " + fleet + ", so there is no box " + box + " to hold"}
		}
		rows, rerr := reg.ListFleetBoxesContext(ctx, fleet)
		if rerr != nil {
			return "", rerr
		}
		active := false
		for _, r := range rows {
			active = active || (r.Label == label && r.Status != "detached")
		}
		if !active {
			return "", holdRefusal{http.StatusNotFound, "fleet " + fleet + " has no box " + label + ". carlos fleets show " + fleet + " lists its boxes"}
		}
		prefix = "fleets/" + fleet + "/"
	}
	boxes, _, err := s.loadBoxes(ctx, s.cfg.Releases, prefix)
	if err != nil {
		return "", err
	}
	var found *status.Box
	for i := range boxes {
		if boxes[i].Label == label {
			found = &boxes[i]
		}
	}
	if found == nil {
		return "", holdRefusal{http.StatusNotFound, "box " + box + " has never reported, so it cannot be held. carlos system status lists the boxes that report"}
	}
	if status.BoxStale(*found, time.Now(), status.SnapshotPeriod) {
		return "", holdRefusal{http.StatusConflict, "box " + box + " is not reporting, so a hold could not be seen to take effect. hold it once carlos system status shows it reachable"}
	}
	follows := release.RungStable
	if found.Metrics != nil {
		running = found.Metrics.Release
		if found.Metrics.SystemChannel != "" {
			follows = found.Metrics.SystemChannel
		}
	}
	if follows != channel {
		return "", holdRefusal{http.StatusConflict, "box " + box + " follows " + follows + ", not " + channel + ". hold it on --channel " + follows}
	}
	return running, nil
}

// systemHoldsFor builds the holds an operator asked for: each box checked,
// each set by addr now, ending after length.
func (s *Server) systemHoldsFor(ctx context.Context, addr, channel string, boxes []string, length time.Duration, reason string) ([]release.SystemHold, map[string]string, error) {
	now := time.Now().UTC().Truncate(time.Second)
	seen := map[string]bool{}
	var out []release.SystemHold
	running := map[string]string{}
	if err := s.refuseHoldsWithReservations(ctx); err != nil {
		return nil, nil, err
	}
	for _, raw := range boxes {
		fleet, label, err := release.ParseSystemHoldBox(strings.TrimSpace(raw))
		if err != nil {
			return nil, nil, holdRefusal{http.StatusBadRequest, err.Error()}
		}
		box := release.SystemHoldBox(fleet, label)
		if seen[box] {
			continue
		}
		seen[box] = true
		rel, err := s.systemHoldTarget(ctx, channel, fleet, label)
		if err != nil {
			return nil, nil, err
		}
		running[box] = rel
		out = append(out, release.SystemHold{Fleet: fleet, Label: label, SetBy: addr, SetAt: now, Until: now.Add(length), Reason: reason})
	}
	return out, running, nil
}

// claimSystemChannelForHold takes the channel's one in-flight slot for the
// length of a holds-only write, so it never lands between a promote's read
// and its write on this console. busy is the job already holding it.
func (s *Server) claimSystemChannelForHold(component, channel string) (id, busy string) {
	b := make([]byte, 8)
	rand.Read(b)
	id = "hold-" + hex.EncodeToString(b)
	s.systemMu.Lock()
	defer s.systemMu.Unlock()
	if running, ok := s.systemRunning[component+"/"+channel]; ok {
		return "", running
	}
	if s.systemRunning == nil {
		s.systemRunning = map[string]string{}
	}
	s.systemRunning[component+"/"+channel] = id
	return id, ""
}

// errHoldsWithReservations is the refusal on a deployment that reserves
// each platform update for its boxes (a host floor or actor roster):
// holds are not coordinated with those reservations, so they are not
// offered there at all (#1442 review round 1, ruling 2).
var errHoldsWithReservations = holdRefusal{http.StatusConflict, release.ErrSystemHoldsWithReservations.Error()}

// systemUsesReservations reports whether this deployment has a host floor,
// its authorization, or an actor roster: any of them means platform
// updates go through activation reservations.
func (s *Server) systemUsesReservations(ctx context.Context) (bool, error) {
	for _, key := range []string{hostfloor.Key, hostfloor.AuthKey, hostactors.Key} {
		_, _, err := s.cfg.Releases.Get(ctx, key)
		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, os.ErrNotExist):
			return false, err
		}
	}
	return false, nil
}

// refuseHoldsWithReservations is errHoldsWithReservations when it applies.
func (s *Server) refuseHoldsWithReservations(ctx context.Context) error {
	uses, err := s.systemUsesReservations(ctx)
	if err != nil {
		return err
	}
	if uses {
		return errHoldsWithReservations
	}
	return nil
}

// holdEditReadersBelowFloor names each box on channel whose release is
// below release.SystemMovedAtFloor, as "<box> runs <release>": a box that
// reads a hold edit as a new promote (SystemMovedAtFloor's comment). A box
// that has stopped reporting still counts on its last report, named with
// "(not reporting)": it may still read the channel, or come back after the
// edit, so silence is not a compatible reader. It stops counting when it
// reports at or above the floor, or is taken out: a fleet box its registry
// row holds detached, a platform group member that has departed
// (activeStatusRows). A box on another channel is left out. complete is
// false when any heartbeat listed could not be read, so a box went
// unjudged; a fleet whose heartbeats cannot be read at all is an error.
func (s *Server) holdEditReadersBelowFloor(ctx context.Context, channel string) (old []string, complete bool, err error) {
	boxes, fleets, _, complete, err := s.systemBoxesInventory(ctx, true, true)
	if err != nil {
		return nil, false, err
	}
	now := time.Now()
	for i, b := range boxes {
		follows, running := release.RungStable, ""
		if b.Metrics != nil {
			running = b.Metrics.Release
			if b.Metrics.SystemChannel != "" {
				follows = b.Metrics.SystemChannel
			}
		}
		if follows != channel || release.SystemHoldEditsReadBy(running) {
			continue
		}
		if running == "" {
			running = "an unknown release"
		}
		name := release.SystemHoldBox(fleets[i], b.Label) + " runs " + running
		if status.BoxStale(b, now, status.SnapshotPeriod) {
			name += " (not reporting)"
		}
		old = append(old, name)
	}
	return old, complete, nil
}

// holdEditFloorNamed caps how many boxes the refusal lists.
const holdEditFloorNamed = 10

// holdEditFloorRefusal is the hold and release doors' answer while a box
// on channel is below release.SystemMovedAtFloor.
func holdEditFloorRefusal(channel string, old []string) holdRefusal {
	named := old
	more := ""
	if len(named) > holdEditFloorNamed {
		named = old[:holdEditFloorNamed]
		more = fmt.Sprintf(" and %d more", len(old)-holdEditFloorNamed)
	}
	return holdRefusal{http.StatusConflict, "nothing was changed. a box on " + channel + " running a release before " + release.SystemMovedAtFloor +
		" takes any hold change for a new update, and tries again an update it rolled back: " + strings.Join(named, "; ") + more + ". " +
		"update those boxes to " + release.SystemMovedAtFloor + " or later first, or pass --" + release.SystemHoldEditFloorOverrideFlag + " to change the holds anyway"}
}

// holdEditInventoryRefusal is the hold and release doors' answer when a
// heartbeat could not be read, so a box on channel could not be judged.
func holdEditInventoryRefusal(channel string) holdRefusal {
	return holdRefusal{http.StatusConflict, "nothing was changed. some box heartbeats could not be read, so it is not known whether every box on " + channel + " runs " + release.SystemMovedAtFloor +
		" or later. pass --" + release.SystemHoldEditFloorOverrideFlag + " to change the holds anyway"}
}

// writeSystemHolds is the hold and release doors' shared write: the slot,
// the activation check, the moved_at floor (allowOld is the operator's
// override), the holds-only rewrite, the audit row and the serial bump
// that makes boxes read it in seconds.
func (s *Server) writeSystemHolds(ctx context.Context, addr, channel, action, detail string, allowOld bool, edit func([]release.SystemHold) ([]release.SystemHold, error)) error {
	component := release.SystemComponentRouter
	id, busy := s.claimSystemChannelForHold(component, channel)
	if busy != "" {
		return holdRefusal{http.StatusConflict, "an update of " + channel + " is running on this console. wait for it to finish, then try again"}
	}
	defer s.releaseSystemChannel(component, channel, id)
	if err := s.refuseHoldsWithReservations(ctx); err != nil {
		return err
	}
	// The override skips the floor, not the reading: what it overrode goes
	// on the audit row.
	old, complete, err := s.holdEditReadersBelowFloor(ctx, channel)
	switch {
	case err != nil && !allowOld:
		return fmt.Errorf("reading the box heartbeats to check every box on %s can read a hold change: %w", channel, err)
	case err != nil:
		detail += "; override: allowed below " + release.SystemMovedAtFloor + " without reading every box (" + err.Error() + ")"
	case len(old) > 0 && !allowOld:
		return holdEditFloorRefusal(channel, old)
	case !complete && !allowOld:
		return holdEditInventoryRefusal(channel)
	case len(old) > 0 || !complete:
		detail += "; override: allowed below " + release.SystemMovedAtFloor
		if len(old) > 0 {
			detail += " (" + strings.Join(old, "; ") + ")"
		}
		if !complete {
			detail += " with an incomplete box inventory: some box heartbeats could not be read"
		}
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		_, lastErr = release.SetSystemHolds(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), component, channel, time.Now(), edit)
		if !errors.Is(lastErr, release.ErrCASConflict) {
			break
		}
	}
	switch {
	case errors.Is(lastErr, release.ErrSystemHoldNoPointer):
		return holdRefusal{http.StatusConflict, channel + " has no release yet, so there is no update to hold"}
	case errors.Is(lastErr, release.ErrCASConflict):
		return holdRefusal{http.StatusConflict, "the " + channel + " pointer kept changing, so nothing was written. try again"}
	case lastErr != nil:
		return lastErr
	}
	// The write stands from here, so its audit row, with any override,
	// goes in before anything else can fail.
	s.auditSystem(addr, action, detail)
	// After the write, the reservations check again: a host floor or
	// roster that started between the first check and the write would
	// otherwise sit beside this hold. Its writer clears holds it finds
	// after its own write, so one side always sees the other; this side
	// takes its hold back. A failed check gets its own row.
	if err := s.afterHoldWrite(ctx, "hold"); err != nil {
		s.auditSystem(addr, action, "after the write: "+err.Error())
		return err
	}
	s.bumpSerial(ctx)
	return nil
}

// answerHoldError writes err the way the hold doors answer.
func answerHoldError(w http.ResponseWriter, err error) {
	var refusal holdRefusal
	if errors.As(err, &refusal) {
		jsonError(w, refusal.code, refusal.msg)
		return
	}
	log.Printf("console: api system hold: %v", err)
	jsonError(w, http.StatusInternalServerError, err.Error())
}

// systemHoldDoor is the shared opening of the hold and release doors.
func (s *Server) systemHoldDoor(w http.ResponseWriter, r *http.Request, in any) (addr string, ok bool) {
	addr, _, ok = s.apiSystemRoller(w, r)
	if !ok || !s.systemBucket(w) {
		return "", false
	}
	if s.cfg.Key == nil {
		jsonError(w, http.StatusServiceUnavailable, "no signing key on this host, so the console is running read-only")
		return "", false
	}
	if !readJSONStrictLimit(w, r, in, 4<<10) {
		return "", false
	}
	return addr, true
}

func validHoldChannel(w http.ResponseWriter, channel string) bool {
	if channel != release.RungCanary && channel != release.RungStable {
		jsonError(w, http.StatusBadRequest, "channel must be canary or stable")
		return false
	}
	return true
}

// handleAPISystemHold adds or refreshes holds on the channel's current
// release, without moving it: `carlos system hold`.
func (s *Server) handleAPISystemHold(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Channel string   `json:"channel"`
		Boxes   []string `json:"boxes"`
		For     string   `json:"for"`
		Reason  string   `json:"reason"`
		// AllowBelowHoldEditFloor is --allow-below-hold-edit-floor.
		AllowBelowHoldEditFloor bool `json:"allow_below_hold_edit_floor"`
	}
	addr, ok := s.systemHoldDoor(w, r, &in)
	if !ok || !validHoldChannel(w, in.Channel) {
		return
	}
	if len(in.Boxes) == 0 || len(in.Boxes) > 64 {
		jsonError(w, http.StatusBadRequest, "name between 1 and 64 boxes to hold")
		return
	}
	length, err := systemHoldLength(in.For)
	if err == nil {
		in.Reason, err = systemHoldReason(in.Reason)
	}
	var holds []release.SystemHold
	var running map[string]string
	if err == nil {
		holds, running, err = s.systemHoldsFor(r.Context(), addr, in.Channel, in.Boxes, length, in.Reason)
	}
	if err == nil {
		names := make([]string, len(holds))
		for i, h := range holds {
			names[i] = h.Box()
		}
		err = s.writeSystemHolds(r.Context(), addr, in.Channel, "system-hold", "held "+strings.Join(names, ", ")+" on "+in.Channel+" for "+length.String(), in.AllowBelowHoldEditFloor,
			func(have []release.SystemHold) ([]release.SystemHold, error) {
				merged := release.MergeSystemHolds(have, holds)
				if len(merged) > release.SystemHoldsMax {
					return nil, holdRefusal{http.StatusConflict, release.ErrSystemHoldsFull.Error()}
				}
				return merged, nil
			})
	}
	if err != nil {
		answerHoldError(w, err)
		return
	}
	now := time.Now()
	reports := make([]release.SystemHoldReport, len(holds))
	for i, h := range holds {
		reports[i] = h.Report(running[h.Box()], now)
	}
	writeJSON(w, http.StatusOK, map[string]any{"channel": in.Channel, "holds": reports})
}

// handleAPISystemRelease removes one box's hold: `carlos system release`.
// It does not ask whether the box is reporting: letting a dead box go must
// always work.
func (s *Server) handleAPISystemRelease(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Channel string `json:"channel"`
		Box     string `json:"box"`
		// AllowBelowHoldEditFloor is --allow-below-hold-edit-floor.
		AllowBelowHoldEditFloor bool `json:"allow_below_hold_edit_floor"`
	}
	addr, ok := s.systemHoldDoor(w, r, &in)
	if !ok || !validHoldChannel(w, in.Channel) {
		return
	}
	fleet, label, err := release.ParseSystemHoldBox(strings.TrimSpace(in.Box))
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	box := release.SystemHoldBox(fleet, label)
	err = s.writeSystemHolds(r.Context(), addr, in.Channel, "system-release", "released "+box+" on "+in.Channel, in.AllowBelowHoldEditFloor,
		func(have []release.SystemHold) ([]release.SystemHold, error) {
			var kept []release.SystemHold
			for _, h := range have {
				if h.Box() != box {
					kept = append(kept, h)
				}
			}
			if len(kept) == len(have) {
				return nil, holdRefusal{http.StatusNotFound, "box " + box + " has no hold on " + in.Channel + ", or it has already expired"}
			}
			return kept, nil
		})
	if err != nil {
		answerHoldError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channel": in.Channel, "box": box})
}

// systemHoldRows is a pointer's holds as the status door reports them:
// each with its box's running release, whether it has expired, and whether
// that release honours holds at all. A box that is not in the status rows
// is reported with no release, which counts as not honoured.
func systemHoldRows(p *release.SystemPointer, boxes []status.Box, fleets []string, now time.Time) []release.SystemHoldReport {
	rows := []release.SystemHoldReport{}
	for _, h := range p.Holds {
		running := ""
		for i, b := range boxes {
			if fleets[i] == h.Fleet && b.Label == h.Label && b.Metrics != nil {
				running = b.Metrics.Release
			}
		}
		rows = append(rows, h.Report(running, now))
	}
	return rows
}

// systemHoldHonours is, for every reporting box, whether its release
// honours holds, keyed by the hold's box name. A box that cannot be read
// is absent, which reads as not honoured.
func (s *Server) systemHoldHonours(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	boxes, fleets, _, err := s.systemBoxesTagged(ctx, false, false)
	if err != nil {
		log.Printf("console: api system update: box heartbeats for holds: %v", err)
		return out
	}
	for i, b := range boxes {
		if b.Metrics != nil {
			out[release.SystemHoldBox(fleets[i], b.Label)] = release.SystemHoldHonouredBy(b.Metrics.Release)
		}
	}
	return out
}

// errHoldCheckUnreadable is the answer when the reservation check after a
// hold write could not be made: the write stands and every hold is kept.
const errHoldCheckUnreadable = "the reservation check after the write failed, so every hold was kept"

// afterHoldWrite is the reservation check after a pointer write that set
// holds. Only the reservations refusal itself clears holds (and bumps the
// serial so boxes see the clear); any other failure keeps every hold,
// bumps nothing, and says so.
func (s *Server) afterHoldWrite(ctx context.Context, door string) error {
	err := s.refuseHoldsWithReservations(ctx)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errHoldsWithReservations):
		if cerr := release.ClearSystemHolds(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), time.Now()); cerr != nil {
			log.Printf("console: api system %s: reservations started during the write; clearing holds: %v", door, cerr)
		}
		s.bumpSerial(ctx)
		return err
	default:
		log.Printf("console: api system %s: reservation check after the write: %v", door, err)
		return fmt.Errorf("%s: %w", errHoldCheckUnreadable, err)
	}
}
