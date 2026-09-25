package console

import (
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The residence-move doors (issue #331, instance-move spec): the console
// writes REQUESTS onto the record and bumps the serial; everything that
// touches data happens on the source box's move worker. Three verbs:
//
//	POST   .../instances/{host}/move      {"region":"uk"}  → preparing
//	POST   .../instances/{host}/move/cut                   → cutting
//	DELETE .../instances/{host}/move                       → aborted
//
// State is read through the ordinary instance GET — the record carries
// `move` verbatim while one is in flight.

// moveGate is the shared front half: the instance family's gate, the
// byte-identical 404 for a host that names no record, and the class rail —
// only an exec-backed instance route's state is the platform's to move
// (spec §Out of scope), and fleet placements keep their deliberate
// state-does-not-follow semantics.
func (s *Server) moveGate(w http.ResponseWriter, r *http.Request) (acct *Account, app, host string, rec *provision.Record, ok bool) {
	_, acct, app, gok := s.instanceGate(w, r)
	if !gok {
		return nil, "", "", nil, false
	}
	host = r.PathValue("host")
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return nil, "", "", nil, false
	}
	ctx := r.Context()
	rec, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return nil, "", "", nil, false
	}
	if err != nil {
		log.Printf("console: api instance move %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return nil, "", "", nil, false
	}
	if k := rec.Kind; k != "" && k != "instance" {
		jsonError(w, http.StatusBadRequest, "only exec-backed instances move — this route is kind "+k)
		return nil, "", "", nil, false
	}
	if rec.Addr != "" || len(rec.Addrs) > 0 {
		jsonError(w, http.StatusBadRequest, "an addr-backed route's process is not platform-managed — nothing to move")
		return nil, "", "", nil, false
	}
	if _, fleet := registry.FleetPlacement(rec.Region); fleet {
		jsonError(w, http.StatusBadRequest, "fleet-placed instances keep state-does-not-follow semantics — move is for platform regions")
		return nil, "", "", nil, false
	}
	if rec.Pool != "" {
		jsonError(w, http.StatusBadRequest, "pooled instances do not move in v1 — their data lives on the pool's own box")
		return nil, "", "", nil, false
	}
	if !rec.HibernateOrDefault() {
		jsonError(w, http.StatusBadRequest, "a non-hibernating instance runs outside the activator — nothing manages its data, nothing can move it")
		return nil, "", "", nil, false
	}
	return acct, app, host, rec, true
}

// moveView is the flat answer every move door speaks — titogo's consumer
// contract (teamtito/titogo#1848, region-doors design): state, target, one
// freshness stamp. "none" is a real state, not an error: a host with no
// move in flight answers 200 {"state":"none"} so a poller needs no 404
// branch. Target carries the same NAME the caller used — the home code is
// un-normalized on the way out (see homeRegionOut).
type moveView struct {
	State     string `json:"state"`
	Target    string `json:"target,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

func (s *Server) moveViewOf(rec *provision.Record) moveView {
	if rec == nil || rec.Move == nil {
		return moveView{State: "none"}
	}
	return moveView{
		State:     rec.Move.State,
		Target:    s.homeRegionOut(rec.Move.To),
		UpdatedAt: rec.Move.UpdatedAt.Unix(),
	}
}

// armedCodes renders the armed half of an armedPlacements answer as the
// sorted comma list every refusal names — one spelling for the create door
// and the move door alike.
func armedCodes(set map[string]bool) string {
	codes := make([]string, 0, len(set))
	for c, armed := range set {
		if armed {
			codes = append(codes, c)
		}
	}
	slices.Sort(codes)
	return strings.Join(codes, ", ")
}

// stagingCodes is armedCodes for the move door's stricter bar: the regions
// that publish a staging bucket, which is the set a move can actually name.
// A separate renderer rather than a flag on armedCodes, because a refusal
// that listed "armed" regions a move still could not use would send the
// caller round the same loop again.
func stagingCodes(caps map[string]placementCapability) string {
	codes := make([]string, 0, len(caps))
	for c, cap := range caps {
		if cap.Reachable && cap.Staging {
			codes = append(codes, c)
		}
	}
	slices.Sort(codes)
	if len(codes) == 0 {
		return "(none)"
	}
	return strings.Join(codes, ", ")
}

// homeRegionIn/Out translate between the home region's NAME (Config's
// CONSOLE_HOME_REGION, what pickers and callers speak — issue #346) and the
// record's "" (the unconstrained value the fleet's reconcile has always
// scoped by). The record NEVER stores the code; the API never shows "".
func (s *Server) homeRegionIn(region string) string {
	if s.cfg.HomeRegion != "" && region == s.cfg.HomeRegion {
		return ""
	}
	return region
}

func (s *Server) homeRegionOut(region string) string {
	if region == "" {
		return s.cfg.HomeRegion
	}
	return region
}

// moveTransition applies one guarded transition and maps its outcomes:
// ErrMoveConflict → 409 with the transition's own sentence, success → the
// flat move view + a serial bump so the source box notices in seconds.
func (s *Server) moveTransition(w http.ResponseWriter, r *http.Request, acct *Account, app, host string, mut func(*provision.Record) error, okStatus int) {
	ctx := r.Context()
	rec, err := provision.SetRecordMove(ctx, s.cfg.Releases, acct.Sqid, app, host, mut)
	if errors.Is(err, provision.ErrMoveConflict) {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		log.Printf("console: api instance move %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not write the move — try again")
		return
	}
	s.bumpSerial(ctx)
	writeJSON(w, okStatus, s.moveViewOf(rec))
}

// handleAPIInstanceMoveStatus answers the poll: the flat view, "none" when
// quiet — the tenant's freeze loop lives on this door.
func (s *Server) handleAPIInstanceMoveStatus(w http.ResponseWriter, r *http.Request) {
	_, _, _, rec, ok := s.moveGate(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.moveViewOf(rec))
}

func (s *Server) handleAPIInstanceMoveRequest(w http.ResponseWriter, r *http.Request) {
	acct, app, host, rec, ok := s.moveGate(w, r)
	if !ok {
		return
	}
	// A replica is refused at the request only (G14): moveGate also fronts
	// the status and abort doors, and a replica that got a move before this
	// rail existed must still be able to read and abort it.
	if rec.Role != "" {
		jsonError(w, http.StatusBadRequest, "a replica does not move. delete it and create one in the new region")
		return
	}
	var req struct {
		Region string `json:"region"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	region := strings.TrimSpace(req.Region)
	to := s.homeRegionIn(region)
	if region == "" || !provision.ValidRegion(to) {
		jsonError(w, http.StatusBadRequest, "invalid region")
		return
	}
	// A move to the HOME region ("" after normalization) has no armed-edges
	// row to validate against and no staging lane wired for the home's
	// bucket yet — refused plainly rather than wedging in preparing.
	if to == "" {
		jsonError(w, http.StatusBadRequest, "moves to the home region are not supported yet — the home publishes no staging lane")
		return
	}
	// The armed gate is MANDATORY for moves — unlike create there is no
	// dormant path, because a move needs a live target box to restore on;
	// a deployment with no armed placements cannot be a move target at all.
	//
	// And the bar here is STAGING, not merely hosting: the requirement is
	// unconditional and is the target's published data-bucket coordinates,
	// because that is precisely what the worker on the other side demands.
	// internal/host's moveTargets skips any target whose edges file carries
	// no data_bucket, and runMoveRound then answers "target region %s
	// publishes no data bucket yet — waiting" on every pass, forever. Before
	// this the door accepted such a target on reachability alone and the
	// move wedged in preparing with no way out but a manual cancel — the
	// door and the worker disagreeing about the same fact, which is the
	// failure this whole family of gates exists to prevent. Unknown is not
	// an acceptable answer for a move the way it is for a create: a create
	// into an unconfigured box strands one instance, while a move stakes a
	// LIVE instance's residence on a lane that does not exist.
	caps, published := placements(r.Context(), s.cfg.Releases)
	if !published {
		jsonError(w, http.StatusBadRequest, "this deployment publishes no armed regions — nothing to move to")
		return
	}
	if !caps[to].Reachable || !caps[to].Staging {
		jsonError(w, http.StatusBadRequest, "region "+to+" cannot take a move in this deployment — it publishes no staging bucket. Regions that can: "+stagingCodes(caps))
		return
	}
	s.moveTransition(w, r, acct, app, host, provision.MoveRequest(to, time.Now()), http.StatusAccepted)
}

func (s *Server) handleAPIInstanceMoveCut(w http.ResponseWriter, r *http.Request) {
	acct, app, host, _, ok := s.moveGate(w, r)
	if !ok {
		return
	}
	s.moveTransition(w, r, acct, app, host, provision.MoveMarkCutting(), http.StatusAccepted)
}

// Abort is two-phase (review round 1): this door marks MoveAborting and the
// SOURCE box deletes the staged copy before clearing the field — a bare
// clear would leave staging behind to win a later landing on the target
// (staging-wins). 202, like its siblings: the caller polls the record.
func (s *Server) handleAPIInstanceMoveAbort(w http.ResponseWriter, r *http.Request) {
	acct, app, host, _, ok := s.moveGate(w, r)
	if !ok {
		return
	}
	s.moveTransition(w, r, acct, app, host, provision.MoveAbort(), http.StatusAccepted)
}
