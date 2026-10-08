package console

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/svcrole"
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
	c := mainMoveCopy()
	if s.cfg.MovesEnabled {
		c = phase1MoveCopy()
	}
	_, acct, app, gok := s.instanceGateSaying(w, r, "instance", c.gate)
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
		jsonError(w, http.StatusBadRequest, c.kind(k))
		return nil, "", "", nil, false
	}
	if rec.Addr != "" || len(rec.Addrs) > 0 {
		jsonError(w, http.StatusBadRequest, c.addr)
		return nil, "", "", nil, false
	}
	if _, fleet := registry.FleetPlacement(rec.Region); fleet {
		jsonError(w, http.StatusBadRequest, c.fleet)
		return nil, "", "", nil, false
	}
	if rec.Pool != "" {
		jsonError(w, http.StatusBadRequest, c.pool)
		return nil, "", "", nil, false
	}
	if !rec.HibernateOrDefault() {
		jsonError(w, http.StatusBadRequest, c.hibernate)
		return nil, "", "", nil, false
	}
	return acct, app, host, rec, true
}

// moveCopy is what moveGate says: its class rails and the shared gates'
// sentences. With the switch off the move doors speak main's bytes
// (mainMoveCopy()); with it on, the Phase 1 sentences (phase1MoveCopy(), copy
// record MV-N47 to MV-N54), which no other door ever speaks.
type moveCopy struct {
	gate                         gateCopy
	kind                         func(kind string) string
	addr, fleet, pool, hibernate string
}

// mainMoveCopy returns main's sentences, byte for byte (the dashes are escaped
// only in the source).
func mainMoveCopy() moveCopy {
	return moveCopy{
		gate:      mainGateCopy(),
		kind:      func(k string) string { return "only exec-backed instances move \u2014 this route is kind " + k },
		addr:      "an addr-backed route's process is not platform-managed \u2014 nothing to move",
		fleet:     "fleet-placed instances keep state-does-not-follow semantics \u2014 move is for platform regions",
		pool:      "pooled instances do not move in v1 \u2014 their data lives on the pool's own box",
		hibernate: "a non-hibernating instance runs outside the activator \u2014 nothing manages its data, nothing can move it",
	}
}

func phase1MoveCopy() moveCopy {
	return moveCopy{
		gate: gateCopy{
			ambiguous: func(seg, alts string) string {
				return fmt.Sprintf("account %q is ambiguous. pass --account-id with one of: %s", seg, alts)
			},
			tooMany:  func(noun string) string { return "too many " + noun + " requests. wait a minute and try again" },
			noBucket: "this console has no deployment bucket, so it cannot answer this",
		},
		kind:      func(k string) string { return "only exec-backed instances move. this route is kind " + k },
		addr:      "an addr-backed route's process is not platform-managed. there is nothing to move",
		fleet:     "fleet-placed instances keep state-does-not-follow semantics. moves are for platform regions",
		pool:      "pooled instances do not move yet. their data lives on the pool's own box",
		hibernate: "a non-hibernating instance runs outside the activator. nothing manages its data, so nothing can move it",
	}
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
	s.moveTransitionSaying(w, r, acct, app, host, mut, okStatus, error.Error, "could not write the move \u2014 try again") // main's bytes
}

// moveTransitionP1 is moveTransition for the Phase 1 door: a refusal is its
// recorded sentence (phase1Conflict), never err.Error(), and the failure
// sentence has no em dash. The legacy door keeps main's bytes.
func (s *Server) moveTransitionP1(w http.ResponseWriter, r *http.Request, acct *Account, app, host string, mut func(*provision.Record) error, okStatus int) {
	s.moveTransitionSaying(w, r, acct, app, host, mut, okStatus, phase1Conflict, "could not write the move. try again")
}

func (s *Server) moveTransitionSaying(w http.ResponseWriter, r *http.Request, acct *Account, app, host string, mut func(*provision.Record) error, okStatus int, conflict func(error) string, failed string) {
	ctx := r.Context()
	// Host-claim consoles: request, cut and abort all rewrite the record's
	// move journal, which only the (unbuilt) Moves protocol may do under
	// its own operation. Refused before any write.
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimMoveUnsupportedMsg)
		return
	}
	rec, err := provision.SetRecordMove(ctx, s.cfg.Releases, acct.Sqid, app, host, mut)
	if errors.Is(err, provision.ErrMoveConflict) {
		jsonError(w, http.StatusConflict, conflict(err))
		return
	}
	if err != nil {
		log.Printf("console: api instance move %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, failed)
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

func (s *Server) legacyHandleAPIInstanceMoveRequest(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) legacyHandleAPIInstanceMoveCut(w http.ResponseWriter, r *http.Request) {
	acct, app, host, _, ok := s.moveGate(w, r)
	if !ok {
		return
	}
	s.moveTransition(w, r, acct, app, host, provision.MoveMarkCutting(), http.StatusAccepted)
}

// legacyHandleAPIInstanceMoveAbort: abort is two-phase (review round 1):
// this door marks MoveAborting and the
// SOURCE box deletes the staged copy before clearing the field — a bare
// clear would leave staging behind to win a later landing on the target
// (staging-wins). 202, like its siblings: the caller polls the record.
func (s *Server) legacyHandleAPIInstanceMoveAbort(w http.ResponseWriter, r *http.Request) {
	acct, app, host, _, ok := s.moveGate(w, r)
	if !ok {
		return
	}
	s.moveTransition(w, r, acct, app, host, provision.MoveAbort(), http.StatusAccepted)
}

// ---- Phase 1 (CARLOS_MOVES_PHASE1, index D13) ----
//
// With the switch off each handler below hands the request to its legacy
// twin above, unchanged, and the resolve door answers the family's 404:
// the console behaves exactly as before Phase 1. With it on, every
// mutation is operator-only, the request door CASes the host claim from
// serving to moving before it journals the move (§7.1, K2), and cut and
// abort carry the journal's id and incarnation (MoveGuard).

// moveOperatorGate is moveGate for the mutations (§12): the caller must be
// an operator presenting their own CLI token, else the family's
// byte-identical 404. A member's token and the Instance-role service token
// keep the status GET only (M18), so the member-minted instance token can
// no longer move anything (codex 11). The routes keep
// svcrole.Allow(svcrole.Instance) so a service token meets this 404 rather
// than the role gate's 403.
func (s *Server) moveOperatorGate(w http.ResponseWriter, r *http.Request) (acct *Account, app, host string, rec *provision.Record, addr string, ok bool) {
	acct, app, host, rec, gok := s.moveGate(w, r)
	if !gok {
		return nil, "", "", nil, "", false
	}
	addr, ok = s.store.CLITokenAddress(bearer(r), time.Now())
	if !ok {
		http.NotFound(w, r)
		return nil, "", "", nil, "", false
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api instance move: is-operator %s: %v", addr, err)
	}
	if err != nil || !isOp {
		http.NotFound(w, r)
		return nil, "", "", nil, "", false
	}
	return acct, app, host, rec, addr, true
}

// moveGuardOf is the guard a door derives from the record it read. A record
// with no move yields the zero guard, which every guarded transition
// refuses with its own 409 ("no journaled move in flight", MV-N12).
func moveGuardOf(rec *provision.Record) provision.MoveGuard {
	if rec.Move == nil {
		return provision.MoveGuard{}
	}
	return provision.MoveGuard{ID: rec.Move.ID, Incarnation: rec.Move.Incarnation}
}

// handleAPIInstanceMoveRequest is the request door (§7.1). Its order: the
// class rails and the operator (moveOperatorGate), the record's own rails,
// the body, the region, the app's regions, the instance's storage binding,
// the armed placements, the fleet (selectMoveBoxes: one eligible box on
// each side, the floor), then the claim (present, this incarnation,
// serving, executed by the source's eligible box). Every refusal comes
// before the claim CAS, so a refused request writes nothing.
//
// If the record write fails after the claim CAS, the door answers 502 and
// logs: the claim is then moving with no journaled move, and the console
// pass of Plan 5 Task 7 releases it.
func (s *Server) handleAPIInstanceMoveRequest(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MovesEnabled {
		s.legacyHandleAPIInstanceMoveRequest(w, r)
		return
	}
	acct, app, host, rec, addr, ok := s.moveOperatorGate(w, r)
	if !ok {
		return
	}
	// Host-claim consoles: the start below has no app admission. Its claim
	// mode form is hostops.BeginClaimMove under a RegisterMove handle, then
	// hostops.StartClaimMoveRecord; neither is wired until the Moves
	// coordinator owns the effects. Refused before any write, like cut and
	// abort (moveTransitionSaying).
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimMoveUnsupportedMsg)
		return
	}
	ctx := r.Context()
	if rec.Role != "" {
		jsonError(w, http.StatusBadRequest, "a replica does not move. delete it and create one in the new region")
		return
	}
	if len(rec.Replicas) > 0 {
		jsonError(w, http.StatusBadRequest, "a home with replicas does not move. remove its replicas first")
		return
	}
	var req struct {
		Region string `json:"region"`
		Cut    string `json:"cut"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	cut := req.Cut
	if cut == "" {
		cut = "auto"
	}
	if cut != "auto" && cut != "manual" {
		jsonError(w, http.StatusBadRequest, `cut must be "auto" or "manual"`)
		return
	}
	region := strings.TrimSpace(req.Region)
	to := s.homeRegionIn(region)
	if region == "" || !provision.ValidRegion(to) {
		jsonError(w, http.StatusBadRequest, "invalid region")
		return
	}
	if to == "" {
		jsonError(w, http.StatusBadRequest, "moves to the home region are not supported yet. the home publishes no staging lane")
		return
	}
	if to == rec.Region {
		jsonError(w, http.StatusConflict, "the instance is already in "+s.homeRegionOut(to))
		return
	}
	// Both policy reads fail closed (round-4 finding 13): an unreadable
	// manifest or storage binding is a 503, never a pass.
	m, err := provision.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: api instance move %s/%s/%s: manifest: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusServiceUnavailable, "could not read the app's instances manifest. try again")
		return
	}
	if m != nil && len(m.Regions) > 0 && !slices.Contains(m.Regions, to) {
		jsonError(w, http.StatusBadRequest, "region "+to+" is not one of this app's regions: "+strings.Join(m.Regions, ", "))
		return
	}
	// Private storage is the instance's BINDING, not the app's create-time
	// policy (which is mutable and says nothing about an instance that
	// already exists): the create door stamps a store per instance under
	// its environment, or its slug when it has none (InstanceStoreEnv), and
	// turning the policy off later removes no store. A name that cannot be
	// an environment can hold no store, so it is not read.
	if env := provision.InstanceStoreEnv(rec); env == "" || appconfig.ValidEnvironmentName(env) {
		store, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env)
		if err != nil {
			log.Printf("console: api instance move %s/%s/%s: storage binding: %v", acct.Sqid, app, host, err)
			jsonError(w, http.StatusServiceUnavailable, "could not read this instance's storage binding. try again")
			return
		}
		if store != nil {
			jsonError(w, http.StatusBadRequest, host+" uses private storage. Instances with private storage cannot move yet.")
			return
		}
	}
	caps, published := placements(ctx, s.cfg.Releases)
	if !published {
		jsonError(w, http.StatusBadRequest, "this deployment publishes no armed regions. nothing to move to")
		return
	}
	if !caps[to].Reachable || !caps[to].Staging {
		jsonError(w, http.StatusBadRequest, "region "+to+" cannot take a move in this deployment. it publishes no staging bucket. Regions that can: "+stagingCodes(caps))
		return
	}
	from := s.homeRegionOut(rec.Region)
	sel, err := s.selectMoveBoxes(ctx, host, to, rec.Region, acct.Sqid+"/"+app)
	if errors.Is(err, errEdgesIncomplete) {
		jsonError(w, http.StatusConflict, "the fleet's edges files could not all be read. try again")
		return
	}
	if err != nil {
		log.Printf("console: api instance move %s/%s/%s: protocol floor: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusServiceUnavailable, "could not read the moves protocol floor. try again")
		return
	}
	// Phase 1 is for one-box regions (spec rev 7.20 §7.1, index D15): a
	// region with more than one eligible box, on either side, is refused.
	if sel.Many {
		jsonError(w, http.StatusBadRequest, sel.ManyRegion+" has more than one box. Moves between regions with several boxes are not supported yet.")
		return
	}
	if sel.Target == "" {
		jsonError(w, http.StatusBadRequest, "no box in "+to+" publishes an edges file yet")
		return
	}
	if sel.Source == "" {
		jsonError(w, http.StatusBadRequest, "no eligible box in "+from+" publishes an edges file")
		return
	}
	if sel.ConsoleBelowFloor {
		jsonError(w, http.StatusConflict, "this console is below the moves protocol floor. roll the console first")
		return
	}
	if !sel.FloorOK {
		jsonError(w, http.StatusConflict, "a box in "+from+" or "+to+" is below the moves protocol floor. roll the platform first")
		return
	}
	inc, err := hostclaim.Incarnation(acct.Sqid, app, host, rec.CreatedAt)
	if err != nil {
		jsonError(w, http.StatusBadRequest, "the record's identity is malformed")
		return
	}
	obs, err := hostclaim.Read(ctx, s.cfg.Releases, host)
	if err != nil {
		log.Printf("console: api instance move %s/%s/%s: claim read: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the host claim")
		return
	}
	if obs.Absent || obs.Claim.Holder == nil {
		jsonError(w, http.StatusConflict, "the instance has no host claim yet. it is adopted on its next reconcile pass")
		return
	}
	if obs.Claim.Holder.Incarnation != inc {
		jsonError(w, http.StatusConflict, "the host claim names another incarnation of this instance")
		return
	}
	if obs.Claim.Op.Kind != hostclaim.KindServing {
		jsonError(w, http.StatusConflict, "the instance is under a "+obs.Claim.Op.Kind+" operation. wait for it to finish")
		return
	}
	// §7.1 binds the source to the claim's executor (round-5 finding 7).
	if obs.Claim.Op.Exec != sel.Source {
		jsonError(w, http.StatusConflict, "the source box "+obs.Claim.Op.Exec+" is not the eligible box of "+from)
		return
	}
	id, err := moves.NewMoveID(rand.Reader)
	if err != nil {
		log.Printf("console: api instance move %s/%s/%s: move id: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not mint a move id")
		return
	}
	now := time.Now()
	start := provision.MoveStartTransition(provision.MoveStart{ID: id, Incarnation: inc, From: rec.Region, To: to, Cut: cut, By: addr, Now: now})
	// The record's own refusals (a move already journaled, a legacy move
	// in flight) are tried on a copy first, so they too come before the
	// claim CAS. The transition only replaces Move, so a shallow copy
	// leaves rec as read.
	probe := *rec
	if err := start(&probe); err != nil {
		jsonError(w, http.StatusConflict, phase1Conflict(err))
		return
	}
	exec := obs.Claim.Op.Exec
	moving, err := hostclaim.Update(ctx, s.cfg.Releases, obs, hostclaim.BeginMove(id, addr, exec, sel.Target, to, now))
	if err != nil {
		switch {
		case errors.Is(err, hostclaim.ErrPendingChore):
			jsonError(w, http.StatusConflict, "the instance has unfinished cleanup in "+to+". wait for it to finish")
		case errors.Is(err, hostclaim.ErrConflict), errors.Is(err, hostclaim.ErrWrongState):
			jsonError(w, http.StatusConflict, "the host claim changed under this request. try again")
		default:
			log.Printf("console: api instance move %s/%s/%s: claim CAS: %v", acct.Sqid, app, host, err)
			jsonError(w, http.StatusBadGateway, "could not write the host claim")
		}
		return
	}
	got, err := provision.SetRecordMove(ctx, s.cfg.Releases, acct.Sqid, app, host, start)
	if err != nil {
		log.Printf("console: api instance move %s/%s/%s: the claim is moving under %s but the record write failed: %v", acct.Sqid, app, host, id, err)
		got = s.settleFailedMoveWrite(w, r, acct, app, host, id, exec, moving)
		if got == nil {
			return
		}
	}
	s.bumpSerial(ctx)
	writeJSON(w, http.StatusAccepted, s.moveViewOf(got))
}

// settleFailedMoveWrite decides a record write that failed after the claim
// CAS succeeded. A failed write may still have landed, so the record is
// read again first:
//
//   - it carries this move's id: the write landed and only its answer was
//     lost. The move is returned and the door answers success;
//   - it definitely does not: the claim goes back to serving under exec
//     (ReleaseMove, guarded by RequireMoveOp so it can only undo this
//     move, before its seal) and the caller is told to try again;
//   - the read fails, or the release does: the outcome is unknown, so the
//     claim is left as it is and the answer promises nothing. The host and
//     move id are logged. Plan 5's recovery pass, which must land before
//     the switch is turned on anywhere, finds a moving claim with no
//     journaled move and releases it.
//
// It answers w itself and returns nil in every case but the first.
func (s *Server) settleFailedMoveWrite(w http.ResponseWriter, r *http.Request, acct *Account, app, host, id, exec string, moving hostclaim.Observed) *provision.Record {
	ctx := r.Context()
	unknown := func(why string, err error) {
		log.Printf("console: api instance move %s/%s/%s: move %s: %s: %v; the claim is left moving", acct.Sqid, app, host, id, why, err)
		jsonError(w, http.StatusBadGateway, "could not confirm whether the move was recorded. read its state before trying again")
	}
	rec, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host)
	if err != nil {
		unknown("record reread", err)
		return nil
	}
	if rec.Move != nil && rec.Move.ID == id {
		return rec
	}
	release := func(c *hostclaim.Claim) error {
		if err := hostclaim.RequireMoveOp(id, hostclaim.KindMoving, hostclaim.PhaseMoving)(c); err != nil {
			return err
		}
		return hostclaim.ReleaseMove(id, exec)(c)
	}
	_, err = hostclaim.Update(ctx, s.cfg.Releases, moving, release)
	if errors.Is(err, hostclaim.ErrConflict) {
		// Something else wrote the claim since the CAS: read it and try
		// once more. The guard refuses unless it is still this move.
		var cur hostclaim.Observed
		if cur, err = hostclaim.Read(ctx, s.cfg.Releases, host); err == nil {
			_, err = hostclaim.Update(ctx, s.cfg.Releases, cur, release)
		}
	}
	if err != nil {
		unknown("claim release", err)
		return nil
	}
	jsonError(w, http.StatusBadGateway, "could not record the move. try again")
	return nil
}

// handleAPIInstanceMoveCut is ready → cutting/requested under the guard. A
// move journaled before ids existed (Legacy) has no guard to carry; it can
// only be aborted (MV-N7 says so).
func (s *Server) handleAPIInstanceMoveCut(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MovesEnabled {
		s.legacyHandleAPIInstanceMoveCut(w, r)
		return
	}
	acct, app, host, rec, _, ok := s.moveOperatorGate(w, r)
	if !ok {
		return
	}
	if rec.Move.Legacy() {
		jsonError(w, http.StatusConflict, "this move was started by an older console and has no id. abort it and request it again")
		return
	}
	s.moveTransitionP1(w, r, acct, app, host, provision.MoveGuardedCut(moveGuardOf(rec)), http.StatusAccepted)
}

// handleAPIInstanceMoveAbort marks the move aborting under the guard
// (legal in preparing, ready and cutting/requested, §7.11). It has no
// claim-side effect: the claim stays moving until the source's interim
// abort deletes staging and releases it (hostclaim.ReleaseMove, Task 14).
// A Legacy() record takes the legacy MoveAbort (F7(a)), the one transition
// that accepts it.
func (s *Server) handleAPIInstanceMoveAbort(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MovesEnabled {
		s.legacyHandleAPIInstanceMoveAbort(w, r)
		return
	}
	acct, app, host, rec, _, ok := s.moveOperatorGate(w, r)
	if !ok {
		return
	}
	if rec.Move.Legacy() {
		s.moveTransitionP1(w, r, acct, app, host, legacyAbortOf(*rec.Move), http.StatusAccepted)
		return
	}
	s.moveTransitionP1(w, r, acct, app, host, provision.MoveGuardedAbort(moveGuardOf(rec)), http.StatusAccepted)
}

// handleAPIInstanceMoveResolve is the operator's door out of a stuck move
// (M-C11). This plan gives it only its gate; Plan 4 Task 10 and Plan 6
// Task 2 give it its body. With the switch off it is the 404 the route
// answered before it existed.
func (s *Server) handleAPIInstanceMoveResolve(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MovesEnabled {
		http.NotFound(w, r)
		return
	}
	if _, _, _, _, _, ok := s.moveOperatorGate(w, r); !ok {
		return
	}
	jsonError(w, http.StatusConflict, "nothing to resolve yet")
}

// registerMovesPhase1Routes adds the routes that exist only with the switch
// on. The Instance role stays on resolve only so a service token meets the
// family's 404 rather than the role gate's 403.
func (s *Server) registerMovesPhase1Routes() {
	s.cliRoute("POST /api/cli/apps/{account}/{app}/instances/{host}/move/resolve", svcrole.Allow(svcrole.Instance), s.handleAPIInstanceMoveResolve)
}

// errMoveChanged refuses a write whose move is no longer the one the door
// read. It wraps ErrMoveConflict so moveTransition answers 409.
var errMoveChanged = fmt.Errorf("%w: %s", provision.ErrMoveConflict, moveChangedSentence)

const moveChangedSentence = "the move changed since this request read it. read its state and try again"

// legacyAbortOf is the legacy MoveAbort bound to the legacy move the door
// read (F7(a)). SetRecordMove reads the record again before it writes, and
// MoveAbort alone would abort whatever preparing or ready move it found
// there, so a request delayed past that move's end could abort its
// replacement. A legacy journal has no id; its target and request time
// identify it.
func legacyAbortOf(seen provision.MoveState) func(*provision.Record) error {
	return func(rec *provision.Record) error {
		m := rec.Move
		if m == nil || !m.Legacy() || m.To != seen.To || !m.RequestedAt.Equal(seen.RequestedAt) {
			return errMoveChanged
		}
		return provision.MoveAbort()(rec)
	}
}

// phase1Conflict maps a provision transition refusal to its recorded
// sentence (copy record MV-N12 to MV-N16, MV-N38 to MV-N46): never the
// "provision: move state conflict:" prefix, never an em dash. A refusal
// this table does not know answers a fixed sentence, so a new provision
// sentence cannot reach an operator unreviewed.
func phase1Conflict(err error) string {
	msg := strings.TrimPrefix(err.Error(), provision.ErrMoveConflict.Error()+": ")
	switch {
	case msg == "past the point of no return \u2014 the cut completes forward":
		// The legacy MoveAbort's sentence, reworded.
		return "past the point of no return. the cut completes forward"
	case strings.Contains(msg, "\u2014"):
	case msg == "no journaled move in flight",
		msg == "malformed move start",
		msg == "past the point of no return. the cut completes forward or moves back on its own",
		msg == "cut is only legal from ready",
		msg == "already aborting",
		msg == "no move in flight",
		msg == moveChangedSentence,
		strings.HasPrefix(msg, "the record's move is ") && strings.Contains(msg, " for incarnation "),
		strings.HasPrefix(msg, "a move to ") && strings.Contains(msg, " is already "),
		strings.HasPrefix(msg, "the instance is already in "),
		strings.HasPrefix(msg, "a move in state ") && strings.HasSuffix(msg, " cannot be aborted"),
		strings.HasPrefix(msg, "a ") && strings.HasSuffix(msg, " does not move. delete it and create one in the new region"):
		return msg
	}
	return "this move's state does not allow that. read its state and try again"
}
