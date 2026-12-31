package console

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The offline operator move's doors (docs/superpowers/plans/2026-10-20-
// offline-operator-move.md, Task 6). One hibernating instance moves between
// two regions with planned downtime, an operator at each step:
//
//	POST .../instances/{host}/move/offline/stage     {"region":"uk"}   pre-copy: -> staging
//	POST .../instances/{host}/move/offline           {"region":"uk"}   start (staging -> stopping)
//	POST .../instances/{host}/move/offline/seal                        stopping -> sealing
//	POST .../instances/{host}/move/offline/flip                        sealed -> landing
//	POST .../instances/{host}/move/offline/open                        landed -> open
//	POST .../instances/{host}/move/offline/finish                      open -> finishing -> cleared
//	POST .../instances/{host}/move/offline/abort                       back to the source
//	POST .../instances/{host}/move/offline/nudge                       the serial bump alone
//	GET  .../instances/{host}/move/offline                             the status view
//
// Every door is moveOperatorGate (the byte-identical 404 for anyone but an
// operator's own CLI token), then MV-O20 when this console runs host claims
// or Phase 1 moves, then its own checks, then exactly one SetRecordMove
// transition and a serial bump, and answers 202 with the status view. A
// door that acts on a move takes the id of the move its caller expects as an
// optional "id" member of its body, and refuses any other (offlineMoveIs).
//
// The doors decide from evidence the console reads and never from what the
// operator says: the record, the edges files, the boxes' status reports and
// the reports each box writes under control/offline-moves/. The console
// writes nothing but the record.

// offlineMoveCapability is the edges-file capability a box publishes only
// when hibernation is configured and host claims, Phase 1 and an armed or
// enforced guard are all off (internal/host, Task 3).
const offlineMoveCapability = "offline-move-3"

// offlineStageCapability is the one a box publishes beside it when it can
// stage (internal/host movesoffline_stage.go): run the pre-copy as the
// stager and remove it on abort. A box without it treats a staging record
// as nothing to do, so the stage door refuses a region holding one.
const offlineStageCapability = "offline-stage-3"

// offlineReportFresh is how recently a box's report must be written for a
// door to believe it. Boxes rewrite their reports on every moves pass, and a
// source or sealer box every 15 s or so while its report is one a door reads
// (internal/host offlineReassertEvery), so a report older than this is from a
// box that has stopped reporting, and the door says so (MV-O178).
const offlineReportFresh = 2 * time.Minute

// Every sentence a door speaks has its row in the copy record (MV-O20 to
// MV-O31, MV-O50, MV-O51) or is an existing approved one, written out whole
// where it is used so the copy gate reads it.

// offlineName is a region code as the operator reads it: the home's
// configured name, or the word home when none is configured.
func (s *Server) offlineName(code string) string {
	if name := s.homeRegionOut(code); name != "" {
		return name
	}
	return "home"
}

// offlinePlace is a region as the offline doors' sentences name it: its
// label (region labels spec §4, §5 row 26). offlineName stays the code the
// views send in from and to.
func (s *Server) offlinePlace(code string) string {
	return regionlabel.ForCode(code, s.regionHome(), s.regionNames()).Text
}

// offlineDoor is what every door has by the time its own checks begin.
type offlineDoor struct {
	acct *Account
	app  string
	host string
	rec  *provision.Record
	addr string
}

// offlineGate is the front half every door shares: the move family's gate
// and operator check (a 404 for anyone else), then MV-O20.
func (s *Server) offlineGate(w http.ResponseWriter, r *http.Request) (offlineDoor, bool) {
	acct, app, host, rec, addr, ok := s.moveOperatorGate(w, r)
	if !ok {
		return offlineDoor{}, false
	}
	if s.cfg.HostClaim || s.cfg.MovesEnabled {
		jsonError(w, http.StatusConflict, "offline moves are not available while host claims or Phase 1 moves are on")
		return offlineDoor{}, false
	}
	return offlineDoor{acct: acct, app: app, host: host, rec: rec, addr: addr}, true
}

// offlineInFlight is the move of a door that acts on one: an offline move
// the record carries, else MV-O24.
func (s *Server) offlineInFlight(w http.ResponseWriter, d offlineDoor) (*provision.MoveState, bool) {
	if d.rec.Move == nil || !d.rec.Move.Offline() {
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s has no offline move in flight", d.host))
		return nil, false
	}
	return d.rec.Move, true
}

// offlineMoveIs refuses a request that expects a move the record does not
// carry (plan 2026-11-15-offline-move-run, Task 3): MV-O24 when it carries
// no offline move, MV-O35 when it carries another. An empty id expects
// nothing, and the door goes on as it did before ids.
func (s *Server) offlineMoveIs(w http.ResponseWriter, d offlineDoor, id string) bool {
	if id == "" {
		return true
	}
	mv, ok := s.offlineInFlight(w, d)
	if !ok {
		return false
	}
	if mv.ID != id {
		jsonError(w, http.StatusConflict, "the record carries a different offline move")
		return false
	}
	return true
}

// offlineVerbBody is what a verb's caller may send: the id of the move it
// expects and, with finish, how long ago it first saw the app answer after
// the open (offlineServedAt). ServedAgoMS stays raw, so a value that does not
// read never refuses the finish.
type offlineVerbBody struct {
	ID          string          `json:"id"`
	ServedAgoMS json.RawMessage `json:"served_ago_ms"`
}

// offlineExpects reads the id of the move a verb's caller expects, when it
// sends one, and refuses it as offlineMoveIs does. A request with no body,
// or none with an id in it, is answered as before.
func (s *Server) offlineExpects(w http.ResponseWriter, r *http.Request, d offlineDoor) bool {
	req, ok := readOfflineVerbBody(w, r)
	return ok && s.offlineMoveIs(w, d, req.ID)
}

// readOfflineVerbBody reads a verb's body, or answers the refusal itself.
// No body is an empty one.
func readOfflineVerbBody(w http.ResponseWriter, r *http.Request) (offlineVerbBody, bool) {
	var req offlineVerbBody
	if r.ContentLength < 0 && r.Body != nil {
		// A body of unknown length (chunked) that turns out empty is no
		// body, as it always was for these doors.
		br := bufio.NewReader(r.Body)
		if _, err := br.Peek(1); errors.Is(err, io.EOF) {
			return req, true
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{br, r.Body}
	}
	ok := readJSONAllowEmpty(w, r, &req)
	return req, ok
}

// offlineServedAt is when the app first answered after the move opened: agoMS
// (a finish's served_ago_ms) before now, held between the open and now. The
// caller sends a duration and never a time, so its clock is never compared
// with this one. Nil when the finish carried none, or one that is negative or
// is not a whole number of milliseconds.
func offlineServedAt(mv *provision.MoveState, agoMS json.RawMessage, now time.Time) *time.Time {
	var ago *int64
	if json.Unmarshal(agoMS, &ago) != nil || ago == nil || *ago < 0 || mv.OpenedAt == nil {
		return nil
	}
	at := *mv.OpenedAt
	// In milliseconds first, because a huge value would overflow a Duration,
	// then exactly: a fraction of one after the open is after the open.
	if since := now.Sub(at); *ago <= since.Milliseconds() && time.Duration(*ago)*time.Millisecond < since {
		at = now.Add(-time.Duration(*ago) * time.Millisecond).UTC()
	}
	return &at
}

// offlineStateRefusal is MV-O25.
func offlineStateRefusal(state, host string) *offlineRefusal {
	return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("this move is %s. run carlos move offline status --host %s to see what it waits for", state, host)}
}

// offlineWaitRefusal is M-C10 with <from> filled in: a source box has not
// confirmed the stop.
func (s *Server) offlineWaitRefusal(box, from, host string) *offlineRefusal {
	return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("Waiting for %s in %s to confirm it has stopped %s. %s is offline.", box, from, host, host)}
}

// offlineStaleRefusal is MV-O178: box's report is there but older than
// offlineReportFresh. That says nothing about the box's process or its stop,
// only that the door cannot believe the report yet; a box taking part in a
// move rewrites it every few seconds, so the step is retried, not looked into
// (harness Run 9, finding 7: flip answered MV-O31 for a stale report, and an
// operator went looking for a process that was not there).
func offlineStaleRefusal(box string) *offlineRefusal {
	return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("the report from %s is not current. it reports again within a minute. try again then", box)}
}

// offlineRefusal is what a door refuses with: the status and the sentence.
type offlineRefusal struct {
	status int
	msg    string
}

func writeRefusal(w http.ResponseWriter, ref *offlineRefusal) {
	jsonError(w, ref.status, ref.msg)
}

// offlineConflict is the sentence for a transition's refusal. Never the
// error's own text: phase1Conflict passes only recorded sentences and
// answers a fixed one for anything else.
func offlineConflict(err error) string {
	// A rootfs record's refusal (RFS-3-C23): rootfsMoveRefused's format,
	// filled with the host. Written out here, not called, because the moves
	// copy gate refuses err passed on from this helper.
	var rootfs *provision.RootfsMoveError
	if errors.As(err, &rootfs) {
		return fmt.Sprintf(rootfsMoveWords, rootfs.Host)
	}
	msg := strings.TrimPrefix(err.Error(), provision.ErrMoveConflict.Error()+": ")
	switch {
	// The offline transitions' own recorded sentences (MV-O34 to MV-O43).
	// Each is a whole sentence or one format filled with a state, a box or a
	// region the record named, so it may go out as it is.
	case msg == "this is not an offline move",
		msg == "the record carries a different offline move",
		msg == "this is an offline move. use carlos move offline",
		strings.HasPrefix(msg, "a seal names the box that seals and the boxes that stopped the instance."),
		strings.HasPrefix(msg, "this offline move is ") && strings.Contains(msg, ". this step follows "),
		strings.HasPrefix(msg, "this offline move is ") && strings.Contains(msg, " is sealed by "),
		strings.HasPrefix(msg, "this offline move is ") && strings.HasSuffix(msg, ". it cannot be aborted once it is open"),
		strings.HasPrefix(msg, "this offline move is ") && strings.HasSuffix(msg, ". it finishes from finishing or reverting"),
		strings.HasPrefix(msg, "the record's region is ") && strings.HasSuffix(msg, " the instance changed under the move"),
		strings.HasPrefix(msg, "the instance is in ") && strings.Contains(msg, ", not "),
		// The move family's own recorded refusals, as phase1Conflict passes
		// them.
		msg == "no move in flight",
		msg == "malformed move start",
		strings.HasPrefix(msg, "a move to ") && strings.Contains(msg, " is already "),
		strings.HasPrefix(msg, "the instance is already in "),
		strings.HasPrefix(msg, "a ") && strings.HasSuffix(msg, " does not move. delete it and create one in the new region"):
		return msg
	}
	return "this move's state does not allow that. read its state and try again"
}

// ---- evidence ----

// offlineReport is one report read from the bucket, with the bytes its
// digest is taken over.
type offlineReport struct {
	moves.OfflineReport
	raw []byte
}

// offlineEvidence is every report of one move, as read, and its seal: the
// immutable record of what the sealer decided (moves.OfflineSealKey), nil
// when absent or not a valid seal of this move.
type offlineEvidence struct {
	reports []offlineReport
	seal    *offlineReport
	// targetsUnread: the move has target reports, and the edges files that
	// say which of them count could not be read (offlineMoveEvidence), so
	// none was kept and no door may decide from the target's side.
	targetsUnread bool
	// damaged are the target boxes whose report is there and is not one: what
	// it said is unknown, so it is never taken for a box that said nothing.
	damaged []string
	// targetsAwaited: the move is going back, and these target boxes are up
	// and have not said they have gone back. left is what the ones that are
	// not up may still hold (offlineTargetsBack).
	targetsAwaited []string
	left           []provision.MoveLeft
	// admitted is each target box's admission record for the move, as read
	// (moves.OfflineAdmissionKey), by box. A record that could not be read
	// is not here, which can only make the open door refuse.
	admitted map[string][]byte
}

// targetAdmitted reports whether box's admission record is the one for this
// move and the seal the record names (moves.OfflineAdmits): the target box
// recorded that it admitted the archive. The open door wants it as well as
// the target's report: a report can outlive the pass that would have
// replaced it, and only the record says the admission was kept.
func (e offlineEvidence) targetAdmitted(mv *provision.MoveState, host, box string) bool {
	if mv.Source == nil {
		return false
	}
	raw, ok := e.admitted[box]
	return ok && moves.OfflineAdmits(raw, moves.OfflineAdmission{V: moves.OfflineAdmissionVersion, Host: host, Op: mv.ID, Box: box, Seal: mv.Source.Evidence})
}

func (e offlineEvidence) get(role, box string) (offlineReport, bool) {
	for _, r := range e.reports {
		if r.Role == role && r.Box == box {
			return r, true
		}
	}
	return offlineReport{}, false
}

// targetsAllBack: every target box that reported has gone back.
func (e offlineEvidence) targetsAllBack() bool {
	for _, r := range e.byRole(moves.OfflineRoleTarget) {
		if r.Phase != moves.OfflinePhaseReverted {
			return false
		}
	}
	return len(e.damaged) == 0
}

func (e offlineEvidence) byRole(role string) []offlineReport {
	var out []offlineReport
	for _, r := range e.reports {
		if r.Role == role {
			out = append(out, r)
		}
	}
	return out
}

// readOfflineEvidence lists and reads every report of the move. A report
// that does not parse, fails moves.ValidateOfflineReport, or does not sit at
// the key its own fields name is not evidence and is skipped, which can only
// make a door refuse; a target box's is kept as damaged, because the finish of
// an abort goes by there being one. A listing or a read that fails is the error.
func (s *Server) readOfflineEvidence(ctx context.Context, host, id string) (offlineEvidence, error) {
	prefix := moves.OfflineReportPrefix(host, id)
	if prefix == "" {
		return offlineEvidence{}, nil
	}
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		return offlineEvidence{}, err
	}
	var ev offlineEvidence
	sealKey := moves.OfflineSealKey(host, id)
	for _, key := range keys {
		if key == sealKey {
			continue // read below, as the seal and not as a report
		}
		if key == moves.OfflinePromotedKey(host, id) {
			continue // the target box's own record: no door reads it
		}
		if moves.IsOfflineAdmissionKey(host, id, key) {
			// A target's own admission record, not a report: kept for the
			// open door by the box its key names.
			box := strings.TrimSuffix(path.Base(key), ".json")
			if moves.OfflineAdmissionKey(host, id, box) != key {
				continue
			}
			raw, _, err := s.cfg.Releases.Get(ctx, key)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					log.Printf("console: offline move %s: %s could not be read, so its box is not counted as admitted: %v", host, key, err)
				}
				continue
			}
			if ev.admitted == nil {
				ev.admitted = map[string][]byte{}
			}
			ev.admitted[box] = raw
			continue
		}
		raw, _, err := s.cfg.Releases.Get(ctx, key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return offlineEvidence{}, err
		}
		var rep moves.OfflineReport
		if err := json.Unmarshal(raw, &rep); err != nil || moves.ValidateOfflineReport(rep) != nil ||
			rep.Host != host || rep.Op != id || moves.OfflineReportKey(rep.Host, rep.Op, rep.Role, rep.Box) != key {
			log.Printf("console: offline move %s: ignoring %s: not a report of this move", host, key)
			if box := strings.TrimSuffix(path.Base(key), ".json"); moves.OfflineReportKey(host, id, moves.OfflineRoleTarget, box) == key {
				ev.damaged = append(ev.damaged, box)
			}
			continue
		}
		ev.reports = append(ev.reports, offlineReport{OfflineReport: rep, raw: raw})
	}
	sort.Slice(ev.reports, func(i, j int) bool {
		if ev.reports[i].Role != ev.reports[j].Role {
			return ev.reports[i].Role < ev.reports[j].Role
		}
		return ev.reports[i].Box < ev.reports[j].Box
	})
	raw, _, err := s.cfg.Releases.Get(ctx, sealKey)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return offlineEvidence{}, err
	default:
		var rep moves.OfflineReport
		if err := json.Unmarshal(raw, &rep); err != nil || moves.ValidateOfflineSeal(rep, host, id) != nil {
			log.Printf("console: offline move %s: ignoring %s: not the seal of this move", host, sealKey)
		} else {
			ev.seal = &offlineReport{OfflineReport: rep, raw: raw}
		}
	}
	return ev, nil
}

// offlineMoveEvidence is readOfflineEvidence for a move, with only the
// target reports that count (amadan #413). It is the one read every door
// and the status view decide from, so open, finish, the item list, the
// failed flag and the reports the view returns (which the CLI reads) all
// see the same targets. A target report counts only when the box that wrote
// it is one the start door would have taken: published in the region the
// move goes to, hibernating and serving the shared pool (boxesAt,
// offlineCanHold), read fresh from the edges files. A box beside it that
// serves only a named pool never gets the row, so its report is never
// ready, and an old one that wrote a report anyway is not waited on. The
// start door admits exactly one such box, so one target report counts.
// Nothing is read from the record for this, so a record rewritten by an
// older writer decides the same way.
func (s *Server) offlineMoveEvidence(ctx context.Context, host string, mv *provision.MoveState) (offlineEvidence, error) {
	ev, err := s.readOfflineEvidence(ctx, host, mv.ID)
	if err != nil || len(ev.byRole(moves.OfflineRoleTarget)) == 0 && len(ev.damaged) == 0 {
		return ev, err
	}
	if mv.State == provision.OfflineReverting && ev.targetsAllBack() {
		return ev, nil // no target is left to judge, so the fleet has no say
	}
	fleet, ok := s.readOfflineFleet(ctx)
	if !ok {
		return offlineEligibleTargets(ev, nil, false), nil
	}
	eligible := fleet.boxesAt(mv.To)
	out := offlineEligibleTargets(ev, eligible, true)
	if mv.State == provision.OfflineReverting {
		counts := func(box string) bool { return countsAsTarget(eligible, box) }
		offlineTargetsBack(&out, ev, host, counts, fleet.up, s.offlineNow())
	}
	return out, nil
}

// offlineNotBack is why a path is on the list of what an aborted move may
// have left on a target box.
const offlineNotBack = "the box did not confirm the abort, so check it by hand"

// offlineTargetsBack judges the target side of a move that is going back
// (amadan #2197). The target box undoes its landing itself, and only while the
// record still carries the move, so the move does not end while a target that
// counts is up and has not reported reverted. Up is the fleet's own
// word (the box's status report is current), or a report of this move the
// box has just written. A target that is not up never holds the abort: what
// it said it would land is what it may still hold, for the operator. all is
// every report there is, so a box that is gone from the fleet is named too.
func offlineTargetsBack(out *offlineEvidence, all offlineEvidence, host string, counts func(box string) bool, isUp map[string]bool, now time.Time) {
	for _, box := range all.damaged {
		// It wrote something and what it said is lost: a box that is up is
		// waited for (going back replaces the report), and any other may
		// hold what a landing writes, which the host's name stands for.
		if counts(box) && isUp[box] {
			out.targetsAwaited = append(out.targetsAwaited, box)
			continue
		}
		out.left = append(out.left, provision.MoveLeft{Box: box, Path: host, Reason: offlineNotBack})
	}
	for _, r := range all.byRole(moves.OfflineRoleTarget) {
		if r.Phase == moves.OfflinePhaseReverted {
			continue
		}
		if counts(r.Box) && (isUp[r.Box] || offlineFresh(r.OfflineReport, now)) {
			out.targetsAwaited = append(out.targetsAwaited, r.Box)
			continue
		}
		paths := r.Lands
		if len(paths) == 0 && r.Held {
			paths = []string{r.Host} // an agent that did not name them
		}
		for _, p := range paths {
			out.left = append(out.left, provision.MoveLeft{Box: r.Box, Path: p, Reason: offlineNotBack})
		}
	}
}

func countsAsTarget(eligible []edgesFilePlacementView, box string) bool {
	return slices.ContainsFunc(eligible, func(b edgesFilePlacementView) bool { return b.Box == box })
}

// offlineEligibleTargets keeps, of ev, the target reports of the boxes in
// eligible, and every report of any other role. read false says the fleet
// could not be read: no target report is kept, and targetsUnread is set.
func offlineEligibleTargets(ev offlineEvidence, eligible []edgesFilePlacementView, read bool) offlineEvidence {
	out := offlineEvidence{seal: ev.seal, targetsUnread: !read, admitted: ev.admitted}
	for _, r := range ev.reports {
		if r.Role == moves.OfflineRoleTarget && !countsAsTarget(eligible, r.Box) {
			continue
		}
		out.reports = append(out.reports, r)
	}
	return out
}

// offlineFleetUnread is the refusal of a step whose evidence it could not
// complete because the edges files could not all be read.
var offlineFleetUnread = &offlineRefusal{status: http.StatusConflict, msg: "the fleet's edges files could not all be read. try again"}

// offlineNow is the clock the offline doors judge box reports' freshness
// by: time.Now, or a test's (UseOfflineClockForTest).
func (s *Server) offlineNow() time.Time {
	if s.offlineClock != nil {
		return s.offlineClock()
	}
	return time.Now()
}

// UseOfflineClockForTest sets the clock this server's offline doors judge
// box reports' freshness by, for a test whose boxes write their reports on
// a clock of its own (the seeded simulation of offline run, Astra branch
// round 1, finding 10). Production binaries panic here.
func (s *Server) UseOfflineClockForTest(now func() time.Time) {
	if !testing.Testing() {
		panic("console: UseOfflineClockForTest outside a test binary")
	}
	s.offlineClock = now
}

func offlineFresh(r moves.OfflineReport, now time.Time) bool {
	age := now.Sub(r.At)
	return !r.At.IsZero() && age <= offlineReportFresh && age >= -time.Minute
}

func offlineStopped(r moves.OfflineReport) bool { return r.Held && r.Fenced && r.Quiesced }

// offlineSealItems and offlineLandingItems are the one place the doors ask
// the manifest which items a report must carry OK: flip needs the sealer's
// report OK for every item the source side reports (Source "seal"), open the
// target's for every item the landing owns.
func offlineSealItems(r moves.OfflineReport) (bool, []string) {
	return r.SourceItemsOK()
}

func offlineLandingItems(r moves.OfflineReport) (bool, []string) {
	return r.ItemsOK(moves.OfflineOwnerLanding)
}

// offlineEvidenceMatches says whether the record's source.evidence names
// this report: the report's sha256 as hex, bare or after the report's key
// and one separator.
func offlineEvidenceMatches(evidence, key string, raw []byte) bool {
	sum := sha256.Sum256(raw)
	h := hex.EncodeToString(sum[:])
	tail, ok := strings.CutPrefix(evidence, key)
	if ok && tail != "" && strings.Contains("@: #", tail[:1]) {
		evidence = tail[1:]
	}
	return evidence == h || evidence == "sha256:"+h
}

// offlineFleet is the edges files and each box's status report, read
// together. Incomplete evidence is not an answer: ok is false.
type offlineFleet struct {
	snap    edgesSnapshot
	metrics map[string]*status.BoxMetrics
	// up are the boxes whose status report is current (status.BoxStale, the
	// fleet's one staleness rule).
	up map[string]bool
}

func (s *Server) readOfflineFleet(ctx context.Context) (offlineFleet, bool) {
	snap, err := s.liveEdges(ctx)
	if err != nil || !snap.EvidenceComplete() {
		log.Printf("console: offline move: the edges files are not complete evidence (error %v)", err)
		return offlineFleet{}, false
	}
	boxes, complete, err := status.LoadBoxesComplete(ctx, s.cfg.Releases)
	if err != nil || !complete {
		log.Printf("console: offline move: the boxes' status reports are not complete evidence (complete %v, error %v)", complete, err)
		return offlineFleet{}, false
	}
	f := offlineFleet{snap: snap, metrics: map[string]*status.BoxMetrics{}, up: map[string]bool{}}
	now := s.offlineNow()
	for _, b := range boxes {
		f.metrics[b.Label] = b.Metrics
		f.up[b.Label] = f.up[b.Label] || !status.BoxStale(b, now, status.SnapshotPeriod)
	}
	sort.Slice(f.snap.Files, func(i, j int) bool { return f.snap.Files[i].Box < f.snap.Files[j].Box })
	return f, true
}

// offlineCanHold says whether a box's published state lets it hold an
// ordinary instance: hibernation not configured off, and the shared pool not
// served off. Absent is unknown, and unknown could hold.
func offlineCanHold(f edgesFilePlacementView) bool {
	return (f.HibernationConfigured == nil || *f.HibernationConfigured) &&
		(f.ServesSharedPool == nil || *f.ServesSharedPool)
}

func offlineCapable(f edgesFilePlacementView) bool {
	return slices.Contains(f.Capabilities, offlineMoveCapability)
}

func offlineServes(f edgesFilePlacementView, host string) bool {
	_, ok := f.Hosts[host]
	return ok
}

// offlineClaimsOnBox is what a claims-on box has to show the start door
// (ruling 2026-10-20, point 3). Every field is published state; none is the
// operator's word. Census and SharedPool are pointers: nil is "the box does
// not say", and an unsaid fact refuses.
type offlineClaimsOnBox struct {
	HostRow    bool  // its edges file lists the host
	Census     *bool // its report says root's census.json is present
	SharedPool *bool // its edges file says whether it serves the shared pool
}

// ok: no row for the host, census.json reported present, and pools that do
// not match the record's placement (the record is in the shared pool, so a
// box that serves it matches).
func (b offlineClaimsOnBox) ok() bool {
	return !b.HostRow && b.Census != nil && *b.Census && b.SharedPool != nil && !*b.SharedPool
}

// offlineCensusReported is whether a box's status report says root's
// census.json is present. No report field carries it today, and the move
// adds none, so every claims-on box fails this condition until one does.
func offlineCensusReported(*status.BoxMetrics) *bool { return nil }

// boxesAt are the edges files of placement code whose boxes could hold the
// host (offlineCanHold), in box order. A box that serves only named pools is
// never one, since reconcile never gives it the row, and nor is one with
// hibernation off.
func (f offlineFleet) boxesAt(code string) []edgesFilePlacementView {
	var out []edgesFilePlacementView
	for _, b := range f.snap.Files {
		if b.Placement == code && offlineCanHold(b) {
			out = append(out, b)
		}
	}
	return out
}

// ---- start ----

// offlineSelect is the start door's box rules, from the fleet read and
// nothing else: exactly one target box, at least one source box, the
// capability on each, no claims-on box in either region that could touch the
// host, an empty target, the deployment's secrets key on the target and a
// published data bucket there.
func (s *Server) offlineSelect(ctx context.Context, f offlineFleet, host, from, to string) *offlineRefusal {
	// A region with a secrets key of its own neither gives nor takes a
	// move yet (region secrets key spec §7): the archive is sealed to the
	// source's own key and the launch report is keyed from it. First, so
	// the refusal says why and not "does not hold the secrets key".
	if msg := s.regionKeyMoveRefusal(s.homeRegionIn(from), s.homeRegionIn(to)); msg != "" {
		return &offlineRefusal{status: http.StatusConflict, msg: msg}
	}
	fromName, toName := s.offlinePlace(from), s.offlinePlace(to)
	src, tgt := f.boxesAt(from), f.boxesAt(to)
	if len(tgt) == 0 {
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s has no box that can take %s. an offline move needs one box there that hibernates and serves the shared pool", toName, host)}
	}
	if len(tgt) != 1 {
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s has %d boxes. an offline move needs exactly one box in the region it moves to", toName, len(tgt))}
	}
	if len(src) == 0 {
		return &offlineRefusal{status: http.StatusBadRequest, msg: "no eligible box in " + fromName + " publishes an edges file"}
	}
	for _, b := range append(slices.Clone(src), tgt...) {
		if !offlineCapable(b) {
			return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s cannot take part in an offline move. it runs an older release or has host claims on", b.Box)}
		}
	}
	// Ruling 2026-10-20, point 3: a box in either region that runs claims, or
	// whose report does not say it does not, must publish no row for the
	// host, report census.json present and serve pools the record's
	// placement does not match. A box with the capability has vouched for
	// itself (it publishes it only with claims off) unless its report says
	// claims are on.
	for _, b := range f.snap.Files {
		if b.Placement != from && b.Placement != to {
			continue
		}
		m := f.metrics[b.Box]
		if (offlineCapable(b) && (m == nil || !m.HostClaimEnabled)) || (m != nil && !m.HostClaimEnabled) {
			continue
		}
		if !(offlineClaimsOnBox{HostRow: offlineServes(b, host), Census: offlineCensusReported(m), SharedPool: b.ServesSharedPool}).ok() {
			return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s cannot take part in an offline move. it runs an older release or has host claims on", b.Box)}
		}
	}
	t := tgt[0]
	if offlineServes(t, host) {
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s already serves %s. an offline move needs the region it moves to to be empty of it", t.Box, host)}
	}
	if fp := s.expectedSecretsFP(); fp == "" || t.SecretsKeyFP != fp {
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s does not hold this deployment's secrets key", t.Box)}
	}
	if t.DataBucket == "" {
		caps, _, _ := movePlacements(ctx, s.cfg.Releases, s.moveHomeName())
		return &offlineRefusal{status: http.StatusBadRequest, msg: "region " + toName + " cannot take a move in this deployment. it publishes no staging bucket. Regions that can: " + s.stagingNames(caps)}
	}
	return nil
}

// offlineClaimEvidence refuses a host that has, anywhere, a claim: the
// record's acquisition, control/hosts/<host>.json, a domains claim carrying
// one, or the app's admission (MV-O29); and a deployment that has begun the
// claim backfill (MV-O20). A read that fails is a 502 and never an absence.
func (s *Server) offlineClaimEvidence(ctx context.Context, d offlineDoor) *offlineRefusal {
	has := &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s has a host claim. offline moves are only for hosts without one", d.host)}
	unreadable := &offlineRefusal{status: http.StatusBadGateway, msg: "could not read the host claim"}
	if d.rec.Acquisition != "" {
		return has
	}
	// The claim object is still read through hostclaim: an object that is
	// present but does not decode and validate as a claim is a 502, and
	// only the claim schema can say which it is (claims cleanup R1 keeps
	// this one read where it was).
	obs, err := hostclaim.Read(ctx, s.cfg.Releases, d.host)
	if err != nil {
		log.Printf("console: offline move %s: claim read: %v", d.host, err)
		return unreadable
	}
	if !obs.Absent {
		return has
	}
	if c, err := domains.GetClaim(ctx, s.cfg.Releases, d.host); err == nil && c.Acquisition != "" {
		return has
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: offline move %s: domains claim read: %v", d.host, err)
		return unreadable
	}
	key, ok := offlineAdmissionKey(d.acct.Sqid, d.app)
	if !ok {
		log.Printf("console: offline move %s: admission key: invalid account or app", d.host)
		return unreadable
	}
	if _, _, err := s.cfg.Releases.Get(ctx, key); err == nil {
		return has
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: offline move %s: admission read: %v", d.host, err)
		return unreadable
	}
	// A plan at done is allowed; one that has begun, or that cannot be
	// verified, is not.
	switch err := offlineBackfillFreeze(ctx, s.cfg.Releases, s.cfg.ReleasePub); {
	case err == nil:
	case errors.Is(err, errOfflineBackfillBegun):
		return &offlineRefusal{status: http.StatusConflict, msg: "offline moves are not available while host claims or Phase 1 moves are on"}
	default:
		log.Printf("console: offline move %s: backfill plan read: %v", d.host, err)
		return unreadable
	}
	return nil
}

// offlineBeginChecks is what start and stage check before either writes:
// the instance's class, its claims, the region asked for, the app's
// regions and the fleet's box rules (offlineSelect). It answers the region
// code and the fleet it read, or false once it has answered the request.
// A staged move is checked again in full when it starts: the fleet and the
// claims may have changed since the stage.
//
// createOnly is the body's "new": true (plan 2026-11-15-offline-move-run,
// Astra branch round 1, finding 1): the caller wants a move created and
// nothing else. The door then never restages or starts a move that is
// there; it goes straight to offlineBegin, whose transition refuses any
// move on the record under the record write's compare-and-set. Without it
// the door is as it was.
func (s *Server) offlineBeginChecks(w http.ResponseWriter, r *http.Request, d offlineDoor) (to string, fleet offlineFleet, createOnly, ok bool) {
	rec, host := d.rec, d.host
	if s.refuseSeedMove(w, rec) || s.refuseRootfsMove(w, rec) {
		return "", offlineFleet{}, false, false
	}
	if rec.Role != "" {
		jsonError(w, http.StatusBadRequest, "a replica does not move. delete it and create one in the new region")
		return "", offlineFleet{}, false, false
	}
	if len(rec.Replicas) > 0 {
		jsonError(w, http.StatusBadRequest, "a home with replicas does not move. remove its replicas first")
		return "", offlineFleet{}, false, false
	}
	if rec.Steering != "" || rec.Unit != "" {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s is steered or runs under a unit. offline moves cannot carry either yet", host))
		return "", offlineFleet{}, false, false
	}
	ctx := r.Context()
	if ref := s.offlineClaimEvidence(ctx, d); ref != nil {
		writeRefusal(w, ref)
		return "", offlineFleet{}, false, false
	}
	var req struct {
		Region string `json:"region"`
		ID     string `json:"id"`
		New    bool   `json:"new"`
	}
	if !readJSON(w, r, &req) {
		return "", offlineFleet{}, false, false
	}
	if !s.offlineMoveIs(w, d, req.ID) {
		return "", offlineFleet{}, false, false
	}
	region := strings.TrimSpace(req.Region)
	to = s.homeRegionIn(region)
	if region == "" || !provision.ValidRegion(to) {
		jsonError(w, http.StatusBadRequest, "invalid region")
		return "", offlineFleet{}, false, false
	}
	if block := s.haTransferRegion(rec, to); block != "" {
		jsonError(w, http.StatusConflict, haMoveSentence(block))
		return "", offlineFleet{}, false, false
	}
	if to == rec.Region {
		jsonError(w, http.StatusConflict, "the instance is already in "+region)
		return "", offlineFleet{}, false, false
	}
	// The shared data-transfer rule (H3-M6, datatransfer.go): start and stage alike.
	if ref := s.moveTransferRefusal(ctx, "offline move "+d.acct.Sqid+"/"+d.app, rec, to); ref != nil {
		writeRefusal(w, ref)
		return "", offlineFleet{}, false, false
	}
	m, err := provision.GetManifest(ctx, s.cfg.Releases, d.acct.Sqid, d.app)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: offline move %s: manifest: %v", host, err)
		jsonError(w, http.StatusServiceUnavailable, "could not read the app's instances manifest. try again")
		return "", offlineFleet{}, false, false
	}
	if m != nil && !s.moveRegionAllowed(m.Regions, to) {
		jsonError(w, http.StatusBadRequest, "region "+region+" is not one of this app's regions: "+strings.Join(m.Regions, ", "))
		return "", offlineFleet{}, false, false
	}
	fleet, ok = s.readOfflineFleet(ctx)
	if !ok {
		jsonError(w, http.StatusConflict, "the fleet's edges files could not all be read. try again")
		return "", offlineFleet{}, false, false
	}
	if ref := moveSharesNames(host, fleet.snap); ref != nil {
		writeRefusal(w, ref)
		return "", offlineFleet{}, false, false
	}
	if to == "" || rec.Region == "" {
		// A box that sets CARLOS_REGION to the home's name is home to this
		// console and not to itself, so it cannot take a move into home, and
		// out of home the placement it publishes is not the record's.
		for _, f := range fleet.snap.Files {
			if f.Placement != "" && homePlacementCode(s.moveHomeName(), f.Placement) == "" {
				jsonError(w, http.StatusConflict, f.Box+" sets CARLOS_REGION, so it cannot take a move into the home region")
				return "", offlineFleet{}, false, false
			}
		}
	}
	if ref := s.offlineSelect(ctx, fleet, host, rec.Region, to); ref != nil {
		writeRefusal(w, ref)
		return "", offlineFleet{}, false, false
	}
	if ref := offlineBoxFacts(fleet, host, to); ref != nil {
		writeRefusal(w, ref)
		return "", offlineFleet{}, false, false
	}
	return to, fleet, req.New, true
}

// offlineStagedFor is the refusal of a start or a stage that names another
// region than the one the instance is staged for (MV-O179).
func (s *Server) offlineStagedFor(host, to string) *offlineRefusal {
	return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s is staged for %s. abort the move to move it to another region", host, s.offlinePlace(to))}
}

// offlineStaged is the record's offline move when it is staging.
func offlineStaged(rec *provision.Record) (*provision.MoveState, bool) {
	if mv := rec.Move; mv.Offline() && mv.State == provision.OfflineStaging {
		return mv, true
	}
	return nil, false
}

// offlineStagerGone is MV-O190: the pinned stager of a staged move no
// longer publishes an edges file in the source region. Its disappearance
// is never proof that it stopped copying, so start and seal refuse.
func (s *Server) offlineStagerGone(box, host, from string) *offlineRefusal {
	return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s, which staged %s, no longer publishes an edges file in %s. bring it back or abort the move", box, host, from)}
}

// offlineStageCoords refuses a staged move whose target publishes other
// staging coordinates than the ones the stage fixed on the record (MV-O192,
// Astra round 2, finding 2): the staged copy is in the stored bucket, and
// nothing is ever retargeted. offlineSelect has already required exactly
// one target box.
func (s *Server) offlineStageCoords(f offlineFleet, mv *provision.MoveState, host string) *offlineRefusal {
	if mv.StagedAt == nil {
		return nil
	}
	tgt := f.boxesAt(mv.To)
	if len(tgt) != 1 || tgt[0].DataBucket != mv.StageBucket || tgt[0].DataBucketRegion != mv.StageRegion {
		return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s now publishes a different data bucket or region from what was recorded when %s was staged. abort the move and stage it again", s.offlinePlace(mv.To), host)}
	}
	return nil
}

// offlineStagerPresent refuses a staged move whose pinned stager is not in
// the source region's fleet now (MV-O190).
func (s *Server) offlineStagerPresent(f offlineFleet, mv *provision.MoveState, host string) *offlineRefusal {
	if mv.StagedAt == nil {
		return nil
	}
	for _, b := range f.boxesAt(mv.From) {
		if b.Box == mv.Stager {
			return nil
		}
	}
	return s.offlineStagerGone(mv.Stager, host, s.offlinePlace(mv.From))
}

// offlineStageAnswered refuses a start (MV-O25) until the pinned stager's
// report says its last round staged, for the stage request the record
// carries now. A round asks everything that would refuse the move while the
// instance still serves (internal/host offlineStageRound), so a start on a
// failed round, an older one or none would take the instance offline to hear
// it from the seal.
func offlineStageAnswered(ev offlineEvidence, mv *provision.MoveState, host string) *offlineRefusal {
	rep, ok := ev.get(moves.OfflineRoleStager, mv.Stager)
	if !ok || rep.Phase != moves.OfflinePhaseStaged || mv.StagedAt == nil || !rep.StageRequest.Equal(*mv.StagedAt) {
		return offlineStateRefusal(mv.State, host)
	}
	return nil
}

// errStagedAgain is a start that lost to a restage. The door answers it as it
// would have had it read the newer request (offlineStageAnswered's MV-O25).
var errStagedAgain = fmt.Errorf("%w: staged again since the start was checked", provision.ErrMoveConflict)

// offlineStartMut is the staged start, on the stage request it was checked
// against and no newer one: a restage between the door's read and its write
// is a round nobody has answered (errStagedAgain).
func offlineStartMut(mv *provision.MoveState, by string, now time.Time) func(*provision.Record) error {
	start, checked := provision.OfflineStartStaged(mv.ID, by, now), mv.StagedAt
	return func(rec *provision.Record) error {
		m := rec.Move
		if m != nil && m.ID == mv.ID && m.State == provision.OfflineStaging && m.StagedAt != nil && checked != nil && !m.StagedAt.Equal(*checked) {
			return errStagedAgain
		}
		return start(rec)
	}
}

func (s *Server) handleAPIInstanceOfflineStart(w http.ResponseWriter, r *http.Request) {
	d, ok := s.offlineGate(w, r)
	if !ok {
		return
	}
	// The body first, holding nothing (offlineBeginChecks decodes the
	// buffered copy); then the sign-in shape lock, shared, before any other
	// lock, held through the start: a protected app does not move (spec §4, §4.3).
	if !bufferBodyBeforeSignin(w, r, 8<<10) {
		return
	}
	_, unhold, ok := s.signinDoorJSON(w, r, d.acct, d.app)
	if !ok {
		return
	}
	defer unhold()
	to, fleet, createOnly, ok := s.offlineBeginChecks(w, r, d)
	if !ok {
		return
	}
	// A staged instance starts the move it is staged for: staging to
	// stopping, the instance offline from now. The lock is the stage's.
	if mv, staged := offlineStaged(d.rec); staged && !createOnly {
		if to != mv.To {
			writeRefusal(w, s.offlineStagedFor(d.host, mv.To))
			return
		}
		if ref := s.offlineStagerPresent(fleet, mv, d.host); ref != nil {
			writeRefusal(w, ref)
			return
		}
		if ref := s.offlineStageCoords(fleet, mv, d.host); ref != nil {
			writeRefusal(w, ref)
			return
		}
		ev, err := s.offlineMoveEvidence(r.Context(), d.host, mv)
		if err != nil {
			log.Printf("console: offline move %s: reports: %v", d.host, err)
			jsonError(w, http.StatusBadGateway, "could not read the move's reports. try again")
			return
		}
		if ref := offlineStageAnswered(ev, mv, d.host); ref != nil {
			writeRefusal(w, ref)
			return
		}
		s.offlineAdvance(w, r, d, offlineStartMut(mv, d.addr, time.Now()))
		return
	}
	// Nothing is staged, so no round has asked what would send the instance
	// back once it is offline.
	writeRefusal(w, s.offlineStartAtRest(r.Context(), d, to, func(id string) func(*provision.Record) error {
		return provision.OfflineStart(id, d.rec.Region, to, d.addr, time.Now())
	}))
}

// offlineStartAtRest is the refusal of a start on a record with nothing
// staged. What refuses any new move is said first: the record's own reasons,
// asked of a copy through start, then another host's move. Nothing is written
// and no lock is taken.
func (s *Server) offlineStartAtRest(ctx context.Context, d offlineDoor, to string, start func(id string) func(*provision.Record) error) *offlineRefusal {
	id, err := moves.NewMoveID(rand.Reader)
	if err != nil {
		log.Printf("console: offline move %s: move id: %v", d.host, err)
		return &offlineRefusal{status: http.StatusBadGateway, msg: "could not mint a move id"}
	}
	probe := *d.rec
	if err := start(id)(&probe); err != nil {
		return &offlineRefusal{status: http.StatusConflict, msg: offlineConflict(err)}
	}
	if _, _, ref := s.offlineLockHeld(ctx, d); ref != nil {
		return ref
	}
	return &offlineRefusal{status: http.StatusConflict, msg: offlineNotStaged(d.host, s.offlineName(to))}
}

// offlineNotStaged refuses a start on a record at rest.
func offlineNotStaged(host, to string) string {
	return fmt.Sprintf("stage %s first, with carlos move offline stage --host %s --to %s. nothing went offline", host, host, to)
}

// handleAPIInstanceOfflineStage is the pre-copy door. On a record at rest it
// creates the move in offline-staging, checked exactly as start is and
// under the same one-move lock, and the source region's stager runs one
// round on the serial bump. On a record already staging for that region it
// moves staged_at forward (OfflineRestage), so the stager runs one more
// round; each round copies only what is new (the receipts). With "new":
// true it only ever creates (offlineBeginChecks).
func (s *Server) handleAPIInstanceOfflineStage(w http.ResponseWriter, r *http.Request) {
	d, ok := s.offlineGate(w, r)
	if !ok {
		return
	}
	// The body first, holding nothing (offlineBeginChecks decodes the
	// buffered copy); then the sign-in shape lock, shared, before any other
	// lock, held through the stage: a protected app is not staged to move (spec §4, §4.3).
	if !bufferBodyBeforeSignin(w, r, 8<<10) {
		return
	}
	_, unhold, ok := s.signinDoorJSON(w, r, d.acct, d.app)
	if !ok {
		return
	}
	defer unhold()
	to, fleet, createOnly, ok := s.offlineBeginChecks(w, r, d)
	if !ok {
		return
	}
	if mv, staged := offlineStaged(d.rec); staged && !createOnly {
		if to != mv.To {
			writeRefusal(w, s.offlineStagedFor(d.host, mv.To))
			return
		}
		if ref := s.offlineStageCoords(fleet, mv, d.host); ref != nil {
			writeRefusal(w, ref)
			return
		}
		s.offlineAdvance(w, r, d, provision.OfflineRestage(mv.ID, time.Now()))
		return
	}
	for _, b := range append(fleet.boxesAt(d.rec.Region), fleet.boxesAt(to)...) {
		if !slices.Contains(b.Capabilities, offlineStageCapability) {
			jsonError(w, http.StatusConflict, fmt.Sprintf("%s cannot stage an offline move. it runs an older release", b.Box))
			return
		}
	}
	// The stager is pinned here, for the whole move: the one box that ever
	// writes this move's staging prefix, and the one whose cleanup an abort
	// waits for (Astra round 1, finding 2). offlineSelect has already
	// required at least one source box.
	var names []string
	for _, b := range fleet.boxesAt(d.rec.Region) {
		names = append(names, b.Box)
	}
	// The staging destination is fixed here too, before any copy (Astra
	// round 2, finding 2): the one target box's data bucket and region, as
	// offlineSelect found it. A target that publishes a source box's own
	// bucket is refused: the activator there would promote the staged copy
	// over the serving replica on its next wake (MV-O191).
	tgt := fleet.boxesAt(to)[0]
	for _, b := range fleet.boxesAt(d.rec.Region) {
		if b.DataBucket == tgt.DataBucket {
			jsonError(w, http.StatusConflict, fmt.Sprintf("%s publishes the same data bucket as %s. a staged copy there would replace the serving one", s.offlinePlace(to), s.offlinePlace(d.rec.Region)))
			return
		}
	}
	// Checked stamps the move with the destination the shared
	// data-transfer rule just passed for in offlineBeginChecks (H3-M6):
	// its own staging prefix is then exempt at restage and start, and no
	// unstamped move's is.
	st := provision.StageTarget{Stager: moves.OfflineStager(names), Bucket: tgt.DataBucket, Region: tgt.DataBucketRegion, Checked: provision.StageCheckedFor(to)}
	s.offlineBegin(w, r, d, createOnly, func(id string) func(*provision.Record) error {
		return provision.OfflineStage(id, d.rec.Region, to, d.addr, st, time.Now())
	})
}

// offlineBegin mints the move's id and writes the transition begin makes
// with it (OfflineStage) under the one-move lock, then
// bumps the serial and answers 202 with the status view. A create-only
// request (offlineBeginChecks) gets "new": true in that view: the move it
// names is the one this request created.
func (s *Server) offlineBegin(w http.ResponseWriter, r *http.Request, d offlineDoor, createOnly bool, begin func(id string) func(*provision.Record) error) {
	ctx := r.Context()
	host := d.host
	id, err := moves.NewMoveID(rand.Reader)
	if err != nil {
		log.Printf("console: offline move %s: move id: %v", host, err)
		jsonError(w, http.StatusBadGateway, "could not mint a move id")
		return
	}
	start := begin(id)
	probe := *d.rec
	if err := start(&probe); err != nil {
		jsonError(w, http.StatusConflict, offlineConflict(err))
		return
	}
	// One offline move at a time: the lock is taken before the record is
	// written, and released if the write fails.
	if ref := s.offlineTakeLock(ctx, d, id); ref != nil {
		writeRefusal(w, ref)
		return
	}
	// The write is bounded well under offlineLockGrace, so the lock cannot be
	// judged stale while it is still in flight.
	wctx, cancel := context.WithTimeout(ctx, offlineStartWrite)
	defer cancel()
	got, err := s.offlineApply(wctx, d, start)
	if err != nil {
		// A failed write does not prove nothing was written (a commit whose
		// reply was lost). The lock is never released here: if the record
		// carries this move the stage succeeded, and if it does not the
		// lock goes stale and frees itself.
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer rcancel()
		if cur, _, rerr := s.readRecord(rctx, d.acct.Sqid, d.app, host); rerr == nil && cur.Move.Offline() && cur.Move.ID == id {
			got, err = cur, nil
		}
	}
	if err != nil {
		s.offlineWriteFailed(w, d, err)
		return
	}
	s.bumpSerial(ctx)
	v := s.offlineViewOf(ctx, got)
	v.New = createOnly
	writeJSON(w, http.StatusAccepted, v)
}

// offlineStartWrite bounds the stage door's record write.
const offlineStartWrite = 30 * time.Second

// offlineApply is one transition through the record writer.
func (s *Server) offlineApply(ctx context.Context, d offlineDoor, mut func(*provision.Record) error) (*provision.Record, error) {
	return provision.SetRecordMove(ctx, s.cfg.Releases, d.acct.Sqid, d.app, d.host, mut)
}

// offlineWriteFailed answers a transition's failure: a refusal with its
// recorded sentence, anything else as unwritten.
func (s *Server) offlineWriteFailed(w http.ResponseWriter, d offlineDoor, err error) {
	if errors.Is(err, errStagedAgain) {
		writeRefusal(w, offlineStateRefusal(provision.OfflineStaging, d.host))
		return
	}
	if errors.Is(err, provision.ErrMoveConflict) {
		jsonError(w, http.StatusConflict, offlineConflict(err))
		return
	}
	log.Printf("console: offline move %s/%s/%s: %v", d.acct.Sqid, d.app, d.host, err)
	jsonError(w, http.StatusBadGateway, "could not write the move. try again")
}

// offlineWrite applies one transition and bumps the serial, or answers the
// refusal itself. When the move it leaves is cleared (finish, or the finish
// that ends an abort) it releases the lock.
func (s *Server) offlineWrite(w http.ResponseWriter, r *http.Request, d offlineDoor, mut func(*provision.Record) error) (*provision.Record, bool) {
	ctx := r.Context()
	rec, err := s.offlineApply(ctx, d, mut)
	if err != nil {
		s.offlineWriteFailed(w, d, err)
		return nil, false
	}
	s.bumpSerial(ctx)
	if rec.Move == nil && d.rec.Move != nil {
		s.offlineReleaseLock(ctx, d.host, d.rec.Move.ID)
	}
	return rec, true
}

// offlineAdvance applies one transition and answers 202 with the status
// view of the record it left.
func (s *Server) offlineAdvance(w http.ResponseWriter, r *http.Request, d offlineDoor, mut func(*provision.Record) error) {
	if rec, ok := s.offlineWrite(w, r, d, mut); ok {
		writeJSON(w, http.StatusAccepted, s.offlineViewOf(r.Context(), rec))
	}
}

// offlineLockGrace is how long a lock is believed whatever its record says:
// the stage door takes the lock, then writes the record.
const offlineLockGrace = 2 * time.Minute

// offlineTakeLock takes control/offline-moves/active.json for this host and
// move, create-only, or in place of a stale one (offlineLockHeld) under its
// etag.
func (s *Server) offlineTakeLock(ctx context.Context, d offlineDoor, id string) *offlineRefusal {
	unreadable := &offlineRefusal{status: http.StatusBadGateway, msg: "could not read the instance"}
	body, err := json.Marshal(moves.OfflineActive{Host: d.host, Op: id, Account: d.acct.Sqid, App: d.app, At: time.Now().UTC()})
	if err != nil {
		return unreadable
	}
	_, err = s.cfg.Releases.Put(ctx, moves.OfflineActiveKey, body, "")
	if err == nil {
		return nil
	}
	if !errors.Is(err, release.ErrCASConflict) {
		log.Printf("console: offline move %s: taking the lock: %v", d.host, err)
		return unreadable
	}
	held, etag, ref := s.offlineLockHeld(ctx, d)
	if ref != nil {
		return ref
	}
	if _, err := s.cfg.Releases.Put(ctx, moves.OfflineActiveKey, body, etag); err != nil {
		if errors.Is(err, release.ErrCASConflict) && held.Host != "" {
			return offlineBusy(held)
		}
		log.Printf("console: offline move %s: replacing a stale lock: %v", d.host, err)
		return unreadable
	}
	return nil
}

// offlineLockHeld reads the one-move lock and refuses while it is live: the
// record it names still carries that move, or it is younger than
// offlineLockGrace (MV-O30 naming its host). A stale one (a crashed stage, a
// failed release) comes back with its etag and no refusal, and an absent one
// with neither. One that cannot be read is not guessed at.
func (s *Server) offlineLockHeld(ctx context.Context, d offlineDoor) (held moves.OfflineActive, etag string, ref *offlineRefusal) {
	unreadable := &offlineRefusal{status: http.StatusBadGateway, msg: "could not read the instance"}
	raw, etag, err := s.cfg.Releases.Get(ctx, moves.OfflineActiveKey)
	if errors.Is(err, os.ErrNotExist) {
		return held, "", nil
	}
	if err != nil || json.Unmarshal(raw, &held) != nil || held.Host == "" {
		log.Printf("console: offline move %s: reading the lock: %v", d.host, err)
		return held, "", unreadable
	}
	// A lock is taken before its record is written, so a record without the
	// move is only a stale lock once the holder has had time to write it.
	if time.Since(held.At) < offlineLockGrace {
		return held, "", offlineBusy(held)
	}
	other, _, err := s.readRecord(ctx, held.Account, held.App, held.Host)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		log.Printf("console: offline move %s: reading the lock holder %s: %v", d.host, held.Host, err)
		return held, "", unreadable
	case other.Move.Offline() && other.Move.ID == held.Op:
		return held, "", offlineBusy(held)
	}
	return held, etag, nil
}

// offlineBusy refuses a second move while held's runs (MV-O30).
func offlineBusy(held moves.OfflineActive) *offlineRefusal {
	return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s is moving offline. move one instance at a time", held.Host)}
}

// offlineReleaseLock deletes the lock under the etag it read, when it is
// this move's. A failure is logged and left: the next start finds the lock
// stale (its record no longer carries the move) and replaces it.
func (s *Server) offlineReleaseLock(ctx context.Context, host, id string) {
	ctx = context.WithoutCancel(ctx)
	raw, etag, err := s.cfg.Releases.Get(ctx, moves.OfflineActiveKey)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var held moves.OfflineActive
	if err != nil || json.Unmarshal(raw, &held) != nil {
		log.Printf("console: offline move %s: reading the lock to release it: %v", host, err)
		return
	}
	if held.Host != host || held.Op != id {
		return
	}
	if err := release.DeleteIfMatch(ctx, s.cfg.Releases, moves.OfflineActiveKey, etag); err != nil {
		log.Printf("console: offline move %s: releasing the lock: %v", host, err)
	}
}

// ---- the step each state waits for ----

// The verbs.
const (
	offlineVerbStart  = "start"
	offlineVerbSeal   = "seal"
	offlineVerbFlip   = "flip"
	offlineVerbOpen   = "open"
	offlineVerbFinish = "finish"
)

// offlineVerbOf is the one door a state is waiting on. sealing and landing
// wait for a box, not for the operator.
func offlineVerbOf(state string) string {
	switch state {
	case provision.OfflineStaging:
		return offlineVerbStart
	case provision.OfflineStopping:
		return offlineVerbSeal
	case provision.OfflineSealed:
		return offlineVerbFlip
	case provision.OfflineLanded:
		return offlineVerbOpen
	case provision.OfflineOpen, provision.OfflineFinishing, provision.OfflineReverting:
		return offlineVerbFinish
	}
	return ""
}

// offlineStep is a door's checks passed: the transition to write.
type offlineStep struct {
	mut func(*provision.Record) error
}

// offlineOpenMut is the open transition. The one place the door names it.
func offlineOpenMut(id string, now time.Time) func(*provision.Record) error {
	return provision.OfflineOpenTransition(id, now)
}

// offlineStepFor runs the checks of the verb the move's state waits for,
// from the evidence. A refusal is the sentence the door answers and the
// status view shows as what the move waits for. served is when a finish's
// caller first saw the app answer, nil when nothing said.
func (s *Server) offlineStepFor(ctx context.Context, d offlineDoor, mv *provision.MoveState, ev offlineEvidence, served *time.Time, now time.Time) (offlineStep, *offlineRefusal) {
	host, from := d.host, s.offlinePlace(mv.From)
	switch mv.State {
	case provision.OfflineStaging:
		// What start would check of the fleet now; its request checks
		// (the class, the claims, the region) are the start door's.
		fleet, ok := s.readOfflineFleet(ctx)
		if !ok {
			return offlineStep{}, &offlineRefusal{status: http.StatusConflict, msg: "the fleet's edges files could not all be read. try again"}
		}
		if ref := s.offlineSelect(ctx, fleet, host, mv.From, mv.To); ref != nil {
			return offlineStep{}, ref
		}
		if ref := offlineBoxFacts(fleet, host, mv.To); ref != nil {
			return offlineStep{}, ref
		}
		if ref := s.offlineStagerPresent(fleet, mv, host); ref != nil {
			return offlineStep{}, ref
		}
		if ref := s.offlineStageCoords(fleet, mv, host); ref != nil {
			return offlineStep{}, ref
		}
		if ref := offlineStageAnswered(ev, mv, host); ref != nil {
			return offlineStep{}, ref
		}
		return offlineStep{mut: offlineStartMut(mv, d.addr, now)}, nil
	case provision.OfflineStopping:
		fleet, ok := s.readOfflineFleet(ctx)
		if !ok {
			return offlineStep{}, &offlineRefusal{status: http.StatusConflict, msg: "the fleet's edges files could not all be read. try again"}
		}
		sealer, boxes, ref := s.offlineSealCheck(fleet, ev, mv, host, from, now)
		if ref != nil {
			return offlineStep{}, ref
		}
		return offlineStep{mut: provision.OfflineSeal(mv.ID, sealer, boxes)}, nil
	case provision.OfflineSealed:
		if ref := s.offlineFlipCheck(ev, mv, host, from, now); ref != nil {
			return offlineStep{}, ref
		}
		return offlineStep{mut: provision.OfflineFlip(mv.ID)}, nil
	case provision.OfflineLanded:
		if ref := s.offlineOpenCheck(ev, mv, host, from, now); ref != nil {
			return offlineStep{}, ref
		}
		return offlineStep{mut: offlineOpenMut(mv.ID, now)}, nil
	case provision.OfflineOpen:
		if ref := offlineFinishCheck(ev, mv, host, moves.OfflinePhaseOpened, "", moves.OfflinePhaseParked, mv.Boxes); ref != nil {
			return offlineStep{}, ref
		}
		return offlineStep{mut: provision.OfflineFinishingTransition(mv.ID, served)}, nil
	case provision.OfflineFinishing:
		if ref := offlineFinishCheck(ev, mv, host, "", moves.OfflinePhaseLifted, moves.OfflinePhaseGone, mv.Boxes); ref != nil {
			return offlineStep{}, ref
		}
		return offlineStep{mut: provision.OfflineFinish(mv.ID, now)}, nil
	case provision.OfflineReverting:
		// Every box the seal named, and the sealer. A move aborted before
		// the seal named neither: the boxes are the source region's as the
		// edges files publish them now, and there is no sealer (it never
		// took a tombstone).
		boxes, sealerPhase := mv.Boxes, moves.OfflinePhaseReverted
		if mv.Sealer == "" {
			fleet, ok := s.readOfflineFleet(ctx)
			if !ok {
				return offlineStep{}, &offlineRefusal{status: http.StatusConflict, msg: "the fleet's edges files could not all be read. try again"}
			}
			boxes, sealerPhase = nil, ""
			for _, b := range fleet.boxesAt(mv.From) {
				boxes = append(boxes, b.Box)
			}
		}
		if ref := offlineFinishCheck(ev, mv, host, "", sealerPhase, moves.OfflinePhaseReverted, boxes); ref != nil {
			return offlineStep{}, ref
		}
		if ev.targetsUnread {
			return offlineStep{}, offlineFleetUnread
		}
		if len(ev.targetsAwaited) > 0 {
			return offlineStep{}, offlineStateRefusal(mv.State, host)
		}
		// A staged move also waits for its pinned stager to say the staged
		// copy is gone, whatever its last round reported (Astra round 1,
		// findings 1 and 2).
		if mv.StagedAt != nil {
			if rep, ok := ev.get(moves.OfflineRoleStager, mv.Stager); !ok || rep.Phase != moves.OfflinePhaseReverted {
				return offlineStep{}, offlineStateRefusal(mv.State, host)
			}
		}
		return offlineStep{mut: provision.OfflineFinish(mv.ID, now, ev.left...)}, nil
	}
	return offlineStep{}, offlineStateRefusal(mv.State, host)
}

// offlineSealCheck: every source box reports this move held, fenced and
// quiesced, and its edges file no longer lists the host. It names the sealer
// and the boxes the later doors wait for.
func (s *Server) offlineSealCheck(f offlineFleet, ev offlineEvidence, mv *provision.MoveState, host, from string, now time.Time) (sealer string, boxes []string, ref *offlineRefusal) {
	src := f.boxesAt(mv.From)
	if len(src) == 0 {
		return "", nil, &offlineRefusal{status: http.StatusBadRequest, msg: "no eligible box in " + from + " publishes an edges file"}
	}
	// A staged move's pinned stager is part of the barrier whatever the
	// fleet says (Astra round 2, finding 1): it must still be in the
	// source region's fleet (so it is one of the boxes below, and of the
	// boxes the seal names), and it must have said, after the move left
	// staging and under its pass lock, that no stage round is in flight
	// and none will start (its stager report, phase stopped, fresh). The
	// staging destination must still be the one the stage fixed.
	if mv.StagedAt != nil {
		if ref := s.offlineStagerPresent(f, mv, host); ref != nil {
			return "", nil, ref
		}
		if ref := s.offlineStageCoords(f, mv, host); ref != nil {
			return "", nil, ref
		}
		ack, ok := ev.get(moves.OfflineRoleStager, mv.Stager)
		if ok && ack.Phase == moves.OfflinePhaseStopped && !offlineFresh(ack.OfflineReport, now) {
			return "", nil, offlineStaleRefusal(mv.Stager)
		}
		if !ok || ack.Phase != moves.OfflinePhaseStopped {
			return "", nil, s.offlineWaitRefusal(mv.Stager, from, host)
		}
	}
	var data []string
	for _, b := range src {
		rep, ok := ev.get(moves.OfflineRoleSource, b.Box)
		if ok && !offlineFresh(rep.OfflineReport, now) {
			return "", nil, offlineStaleRefusal(b.Box)
		}
		if !ok || !offlineStopped(rep.OfflineReport) || offlineServes(b, host) {
			return "", nil, s.offlineWaitRefusal(b.Box, from, host)
		}
		boxes = append(boxes, b.Box)
		if rep.LocalDB || rep.Files || rep.Env {
			data = append(data, b.Box)
		}
	}
	for _, b := range boxes {
		if rep, _ := ev.get(moves.OfflineRoleSource, b); rep.Sidecar {
			return "", nil, &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s keeps a sidecar file for %s. instances with sidecars cannot move yet", b, host)}
		}
	}
	if len(data) > 1 {
		return "", nil, &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s keeps local data on more than one box: %s. remove the stale copy first", host, strings.Join(data, ", "))}
	}
	sealer = boxes[0]
	if len(data) == 1 {
		sealer = data[0]
	}
	return sealer, boxes, nil
}

// offlineSealHolds says the record's source.evidence names the seal on disk,
// byte for byte. The seal is written once, so the hash holds for the whole
// move whatever the sealer's living report does each pass.
func offlineSealHolds(ev offlineEvidence, mv *provision.MoveState, host string) bool {
	return ev.seal != nil && ev.seal.Box == mv.Sealer && mv.Source != nil &&
		offlineEvidenceMatches(mv.Source.Evidence, moves.OfflineSealKey(host, mv.ID), ev.seal.raw)
}

// offlineFlipCheck: the seal is the one the record names and every item the
// source side reports is OK in it; every source box has stopped and left no
// process or layout journal, on a report this fresh.
func (s *Server) offlineFlipCheck(ev offlineEvidence, mv *provision.MoveState, host, from string, now time.Time) *offlineRefusal {
	if !offlineSealHolds(ev, mv, host) {
		return offlineStateRefusal(mv.State, host)
	}
	if items, _ := offlineSealItems(ev.seal.OfflineReport); !items {
		return offlineStateRefusal(mv.State, host)
	}
	for _, box := range mv.Boxes {
		rep, ok := ev.get(moves.OfflineRoleSource, box)
		if !ok {
			return s.offlineWaitRefusal(box, from, host)
		}
		if !offlineFresh(rep.OfflineReport, now) {
			return offlineStaleRefusal(box)
		}
		if !offlineStopped(rep.OfflineReport) {
			return s.offlineWaitRefusal(box, from, host)
		}
		if rep.Procs != 0 || rep.LayoutJournal {
			return processRefusal(box, host)
		}
	}
	return nil
}

func processRefusal(box, host string) *offlineRefusal {
	return &offlineRefusal{status: http.StatusConflict, msg: fmt.Sprintf("%s still runs a process for %s. wait for it to stop, then flip", box, host)}
}

// offlineOpenCheck is the re-check of the stop: the target's landing report
// has every landing item OK, the target's admission record is there for
// this move and its seal (offlineEvidence.targetAdmitted; a target agent
// that writes no record leaves open waiting until it is upgraded) and the
// report names that admission as the one its items were checked under
// (OfflineReport.Admission), the seal
// is still the one the record names, the
// sealer's living report is from this pass and holds the tombstone for this
// move, and every source box is still held, fenced and quiesced.
func (s *Server) offlineOpenCheck(ev offlineEvidence, mv *provision.MoveState, host, from string, now time.Time) *offlineRefusal {
	if ev.targetsUnread {
		return offlineFleetUnread
	}
	tgt := ev.byRole(moves.OfflineRoleTarget)
	if len(tgt) != 1 {
		return offlineStateRefusal(mv.State, host)
	}
	if items, _ := offlineLandingItems(tgt[0].OfflineReport); !items {
		return offlineStateRefusal(mv.State, host)
	}
	if !ev.targetAdmitted(mv, host, tgt[0].Box) || tgt[0].Admission != mv.Source.Evidence {
		// The report must name the admission its items were checked
		// under: a report from before the record, or one a pass left
		// standing when it crashed after writing the record, does not.
		return offlineStateRefusal(mv.State, host)
	}
	if !offlineSealHolds(ev, mv, host) {
		return offlineStateRefusal(mv.State, host)
	}
	seal, ok := ev.get(moves.OfflineRoleSealer, mv.Sealer)
	if ok && !offlineFresh(seal.OfflineReport, now) {
		return offlineStaleRefusal(mv.Sealer)
	}
	if !ok || seal.TombstoneOwner != moves.TombstoneOwner(mv.ID) || !seal.TombstoneUntil.After(now) {
		return offlineStateRefusal(mv.State, host)
	}
	for _, box := range mv.Boxes {
		rep, ok := ev.get(moves.OfflineRoleSource, box)
		if ok && !offlineFresh(rep.OfflineReport, now) {
			return offlineStaleRefusal(box)
		}
		if !ok || !offlineStopped(rep.OfflineReport) {
			return s.offlineWaitRefusal(box, from, host)
		}
	}
	return nil
}

// offlineFinishCheck: the target's phase (when targetPhase is set), the
// sealer's phase (when sealerPhase is set) and every source box's phase,
// each as the box's own report says. Otherwise MV-O25. Open to finishing
// wants the target opened and every source parked; finishing to cleared the
// sealer lifted and every source gone; reverting to cleared the sealer and
// every source reverted (the target side is offlineTargetsBack's: a target
// box that died after the flip must not hold the abort).
func offlineFinishCheck(ev offlineEvidence, mv *provision.MoveState, host, targetPhase, sealerPhase, sourcePhase string, boxes []string) *offlineRefusal {
	refuse := offlineStateRefusal(mv.State, host)
	if targetPhase != "" {
		if ev.targetsUnread {
			return offlineFleetUnread
		}
		tgt := ev.byRole(moves.OfflineRoleTarget)
		if len(tgt) != 1 || tgt[0].Phase != targetPhase {
			return refuse
		}
	}
	if sealerPhase != "" {
		if rep, ok := ev.get(moves.OfflineRoleSealer, mv.Sealer); !ok || rep.Phase != sealerPhase {
			return refuse
		}
	}
	if len(boxes) == 0 {
		return refuse
	}
	for _, box := range boxes {
		rep, ok := ev.get(moves.OfflineRoleSource, box)
		if !ok || rep.Phase != sourcePhase || !offlineRetiredTerminal(rep.Retired) {
			return refuse
		}
	}
	return nil
}

// offlineRetiredTerminal says every path a parked report lists is settled:
// parked, absent, or left with the reason it could not be parked (a
// root-owned directory, a view mount). A left path is terminal; the move
// goes on and the status view shows it. An unknown action, or a left with no
// reason, is not a settled path.
func offlineRetiredTerminal(retired []moves.RetiredPath) bool {
	for _, p := range retired {
		switch p.Action {
		case moves.RetiredParked, moves.RetiredAbsent:
		case moves.RetiredLeft:
			if p.Reason == "" {
				return false
			}
		default:
			return false
		}
		if p.Path == "" {
			return false
		}
	}
	return true
}

// offlineVerbDoor is the shape of seal, flip, open and finish: the gate, an
// offline move in flight, the state the verb follows, the evidence, the
// verb's checks, one transition.
func (s *Server) offlineVerbDoor(verb string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, ok := s.offlineGate(w, r)
		if !ok {
			return
		}
		mv, ok := s.offlineInFlight(w, d)
		if !ok {
			return
		}
		req, ok := readOfflineVerbBody(w, r)
		if !ok || !s.offlineMoveIs(w, d, req.ID) {
			return
		}
		// Taken as the request is read: the evidence reads below take time
		// that served_ago_ms does not count.
		served := offlineServedAt(mv, req.ServedAgoMS, s.offlineNow())
		if offlineVerbOf(mv.State) != verb {
			writeRefusal(w, offlineStateRefusal(mv.State, d.host))
			return
		}
		ctx := r.Context()
		ev, err := s.offlineMoveEvidence(ctx, d.host, mv)
		if err != nil {
			log.Printf("console: offline move %s: reports: %v", d.host, err)
			jsonError(w, http.StatusBadGateway, "could not read the move's reports. try again")
			return
		}
		step, ref := s.offlineStepFor(ctx, d, mv, ev, served, s.offlineNow())
		if ref != nil {
			writeRefusal(w, ref)
			return
		}
		if rec, ok := s.offlineWrite(w, r, d, step.mut); ok {
			writeJSON(w, http.StatusAccepted, s.offlineViewOf(ctx, rec))
		}
	}
}

func (s *Server) handleAPIInstanceOfflineAbort(w http.ResponseWriter, r *http.Request) {
	d, ok := s.offlineGate(w, r)
	if !ok {
		return
	}
	mv, ok := s.offlineInFlight(w, d)
	if !ok || !s.offlineExpects(w, r, d) {
		return
	}
	switch mv.State {
	case provision.OfflineOpen, provision.OfflineFinishing:
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s is already served from %s. move it back with a new move", d.host, s.offlinePlace(mv.To)))
		return
	case provision.OfflineReverting:
		// Already reverting: nothing to write.
		writeJSON(w, http.StatusAccepted, s.offlineViewOf(r.Context(), d.rec))
		return
	}
	s.offlineAdvance(w, r, d, provision.OfflineAbort(mv.ID))
}

// handleAPIInstanceOfflineNudge announces the move again without moving it
// (plan 2026-11-15-offline-move-run, Task 4): the serial bump every
// transition makes, so a box that missed the last one acts now and not on
// its timed pass. It writes nothing else and answers 202 with the status
// view.
func (s *Server) handleAPIInstanceOfflineNudge(w http.ResponseWriter, r *http.Request) {
	d, ok := s.offlineGate(w, r)
	if !ok {
		return
	}
	if _, ok := s.offlineInFlight(w, d); !ok || !s.offlineExpects(w, r, d) {
		return
	}
	s.bumpSerial(r.Context())
	writeJSON(w, http.StatusAccepted, s.offlineViewOf(r.Context(), d.rec))
}

// ---- status ----

// offlineReportView is a report as the status view carries it: every field
// the box wrote, and whether it is current enough for a door to believe.
type offlineReportView struct {
	moves.OfflineReport
	Fresh bool `json:"fresh"`
}

// offlineLeftView is a path a source box could not park and left in place,
// with the reason it gave (the parked report's inventory), or one a target
// box that never confirmed an abort may still hold.
type offlineLeftView struct {
	Box    string `json:"box"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
	// Maybe: the box may hold the path. It said it would write it and never
	// said it went back.
	Maybe bool `json:"maybe,omitempty"`
}

func mayHold(left []provision.MoveLeft) (out []offlineLeftView) {
	for _, l := range left {
		out = append(out, offlineLeftView{Box: l.Box, Path: l.Path, Reason: l.Reason, Maybe: true})
	}
	return out
}

// offlineItemView is one row of the manifest with the latest check of it.
// Status is ok, waiting, failed or unchecked (no report decides the item).
type offlineItemView struct {
	ID          string `json:"id"`
	Item        string `json:"item"`
	Disposition string `json:"disposition"`
	Owner       string `json:"owner"`
	Source      string `json:"source,omitempty"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
}

// offlineView is the status answer, and the 202 every mutating door gives.
// State is "none" when no offline move is in flight (Last then carries the
// outcome of the one that ended). Next is the verb that moves the move on
// right now; empty while a box has work to do. Waiting is the sentence that
// verb would be refused with. CanAbort says abort is legal. Failed says the
// sealer or the target reported it could not do its step: abort is the way on.
type offlineView struct {
	Host        string   `json:"host"`
	State       string   `json:"state"`
	ID          string   `json:"id,omitempty"`
	From        string   `json:"from,omitempty"`
	To          string   `json:"to,omitempty"`
	FromName    string   `json:"from_name,omitempty"`
	ToName      string   `json:"to_name,omitempty"`
	Sealer      string   `json:"sealer,omitempty"`
	Stager      string   `json:"stager,omitempty"`
	Boxes       []string `json:"boxes,omitempty"`
	RequestedBy string   `json:"requested_by,omitempty"`
	RequestedAt int64    `json:"requested_at,omitempty"`
	UpdatedAt   int64    `json:"updated_at,omitempty"`
	OpenedAt    int64    `json:"opened_at,omitempty"`
	// OfflineS is how long the instance was offline, set once the record
	// says when the app first answered (served_at): the figure the move's
	// outcome will carry.
	OfflineS float64 `json:"offline_s,omitempty"`
	Next     string  `json:"next,omitempty"`
	Waiting  string  `json:"waiting,omitempty"`
	CanAbort bool    `json:"can_abort,omitempty"`
	// NeverOffline: the move was staged and never started, so its
	// instance has kept serving throughout (an abort from staging).
	NeverOffline bool `json:"never_offline,omitempty"`
	// StagedAt is the record's staged_at in Unix nanoseconds: the latest
	// stage request. Stage.Request equals it once the stager has answered
	// that request.
	StagedAt int64             `json:"staged_at,omitempty"`
	Failed   bool              `json:"failed,omitempty"`
	Left     []offlineLeftView `json:"left,omitempty"`
	// Awaited are the target boxes a move that is going back waits for.
	Awaited []string               `json:"awaited,omitempty"`
	Stage   *offlineStageView      `json:"stage,omitempty"`
	Reports []offlineReportView    `json:"reports,omitempty"`
	Items   []offlineItemView      `json:"items,omitempty"`
	Last    *provision.MoveOutcome `json:"last,omitempty"`
	// New is set only on the reply to a create-only stage or start
	// ("new": true in the request): this request created the move.
	New bool `json:"new,omitempty"`
}

// offlineStageView is the pre-copy's progress, from the latest stager
// report: when its last round ended, the replica as that round listed it,
// how much of it the target's staging prefix holds, and what the round
// copied. Phase failed carries the box's own diagnostic in Error. Stager
// reports are rewritten each moves pass, not every few seconds, so their
// age is shown and never judged.
type offlineStageView struct {
	Box            string `json:"box"`
	Phase          string `json:"phase"`
	At             int64  `json:"at"`
	ReplicaObjects int    `json:"replica_objects"`
	ReplicaBytes   int64  `json:"replica_bytes"`
	StagedObjects  int    `json:"staged_objects"`
	StagedBytes    int64  `json:"staged_bytes"`
	RoundObjects   int    `json:"round_objects"`
	RoundBytes     int64  `json:"round_bytes"`
	Error          string `json:"error,omitempty"`
	// Request is the staged_at (Unix nanoseconds) the round answered.
	Request int64 `json:"request,omitempty"`
}

// offlineStageOf is the stage view of the newest stager report, nil when no
// box has staged this move.
func offlineStageOf(ev offlineEvidence) *offlineStageView {
	var latest *offlineReport
	for _, r := range ev.byRole(moves.OfflineRoleStager) {
		if latest == nil || r.At.After(latest.At) {
			latest = &r
		}
	}
	if latest == nil {
		return nil
	}
	r := latest.OfflineReport
	v := &offlineStageView{Box: r.Box, Phase: r.Phase, At: r.At.Unix(),
		ReplicaObjects: r.ReplicaObjects, ReplicaBytes: r.ReplicaBytes, StagedObjects: r.StagedObjects, StagedBytes: r.StagedBytes,
		RoundObjects: r.RoundObjects, RoundBytes: r.RoundBytes, Error: r.StageError}
	if !r.StageRequest.IsZero() {
		v.Request = r.StageRequest.UnixNano()
	}
	return v
}

// offlineViewOf builds the status view of a record. Evidence it cannot read
// leaves the reports out and says so in Waiting; it never fails the answer.
func (s *Server) offlineViewOf(ctx context.Context, rec *provision.Record) offlineView {
	v := offlineView{Host: rec.Host, State: "none", Last: rec.LastMove}
	mv := rec.Move
	if mv == nil || !mv.Offline() {
		return v
	}
	now := s.offlineNow()
	v.State, v.ID = mv.State, mv.ID
	v.From, v.To = s.offlineName(mv.From), s.offlineName(mv.To)
	v.FromName, v.ToName = s.offlinePlace(mv.From), s.offlinePlace(mv.To)
	v.Sealer, v.Boxes, v.Stager = mv.Sealer, mv.Boxes, mv.Stager
	v.NeverOffline = !mv.StartedOffline()
	if mv.StagedAt != nil {
		v.StagedAt = mv.StagedAt.UnixNano()
	}
	v.RequestedBy, v.RequestedAt, v.UpdatedAt = mv.RequestedBy, mv.RequestedAt.Unix(), mv.UpdatedAt.Unix()
	if mv.OpenedAt != nil {
		v.OpenedAt = mv.OpenedAt.Unix()
	}
	if mv.ServedAt != nil && mv.StartedOffline() {
		v.OfflineS = mv.ServedAt.Sub(mv.RequestedAt).Seconds()
	}
	switch mv.State {
	case provision.OfflineStaging, provision.OfflineStopping, provision.OfflineSealing, provision.OfflineSealed, provision.OfflineLanding, provision.OfflineLanded:
		v.CanAbort = true
	}
	ev, err := s.offlineMoveEvidence(ctx, rec.Host, mv)
	if err != nil {
		log.Printf("console: offline move %s: reading the reports: %v", rec.Host, err)
		v.Waiting = "could not read the move's reports. try again"
		return v
	}
	for _, r := range ev.reports {
		v.Reports = append(v.Reports, offlineReportView{OfflineReport: r.OfflineReport, Fresh: offlineFresh(r.OfflineReport, now)})
	}
	// A move that never went offline (staging, or reverting from it) has
	// checked nothing of the manifest, so it lists no item as waiting.
	if !v.NeverOffline {
		v.Items = offlineItems(ev, mv)
	}
	v.Stage = offlineStageOf(ev)
	for _, r := range ev.byRole(moves.OfflineRoleSource) {
		for _, p := range r.Retired {
			if p.Action == moves.RetiredLeft {
				v.Left = append(v.Left, offlineLeftView{Box: r.Box, Path: p.Path, Reason: p.Reason})
			}
		}
	}
	v.Left = append(v.Left, mayHold(ev.left)...)
	v.Awaited = ev.targetsAwaited
	if verb := offlineVerbOf(mv.State); verb != "" {
		d := offlineDoor{host: rec.Host}
		if _, ref := s.offlineStepFor(ctx, d, mv, ev, nil, now); ref != nil {
			v.Waiting = ref.msg
		} else {
			v.Next = verb
		}
	}
	// A box that says it failed (the sealer, or the target that cannot
	// land) means abort is the way on. The CLI says it with MV-O6.
	if v.CanAbort {
		for _, r := range ev.reports {
			if r.Phase == moves.OfflinePhaseFailed && (r.Role == moves.OfflineRoleSealer || r.Role == moves.OfflineRoleTarget) {
				v.Failed = true
			}
		}
	}
	return v
}

// offlineItems is the manifest with each item's latest check, from the
// report of the step that owns it: the sealer's for a seal item, the
// target's landing report for a landing item. A check present and not OK is
// failed when the report that holds it says failed, else waiting (the box
// retries it). An item no report decides is unchecked, and a door-owned one
// was decided at start.
func offlineItems(ev offlineEvidence, mv *provision.MoveState) []offlineItemView {
	owners := map[string][]offlineReport{moves.OfflineOwnerLanding: ev.byRole(moves.OfflineRoleTarget)}
	if r, ok := ev.get(moves.OfflineRoleSealer, mv.Sealer); ok {
		owners[moves.OfflineOwnerSeal] = []offlineReport{r}
	}
	if ev.seal != nil {
		// The seal is what the sealer decided; the living report is the
		// latest word on the same items, and is asked first.
		owners[moves.OfflineOwnerSeal] = append(owners[moves.OfflineOwnerSeal], *ev.seal)
	}
	out := make([]offlineItemView, 0, len(moves.OfflineManifest))
	for _, it := range moves.OfflineManifest {
		row := offlineItemView{ID: it.ID, Item: it.Item, Disposition: it.Disposition, Owner: it.Owner, Source: it.Source, Status: "waiting"}
		switch it.Owner {
		case moves.OfflineOwnerDoor:
			row.Status = "ok"
		case moves.OfflineOwnerNone:
			row.Status = "unchecked"
		default:
			for _, r := range owners[it.Owner] {
				c, found := r.Items[it.ID]
				if !found {
					continue
				}
				row.Detail = c.Reason
				switch {
				case c.OK:
					row.Status = "ok"
				case r.Phase == moves.OfflinePhaseFailed:
					row.Status = "failed"
				}
				break
			}
		}
		out = append(out, row)
	}
	return out
}

func (s *Server) handleAPIInstanceOfflineStatus(w http.ResponseWriter, r *http.Request) {
	d, ok := s.offlineGate(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.offlineViewOf(r.Context(), d.rec))
}
