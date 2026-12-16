package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// gatePassLifetime is how long a watch pass lets its holder past a gated
// host. Long enough to outlast `carlos deploy`'s default watch (two minutes)
// several times over, short enough that a pass copied out of a CI log is
// stale before anyone reads it.
const gatePassLifetime = 15 * time.Minute

// handleAPIInstanceGatePass mints a short-lived gate cookie for one gated
// host, so `carlos deploy` can check the version it just promoted without
// the gate answering its watch with the login page (discussion #164).
//
// The pass is a real gate cookie (gate.Mint), minted from the record's own
// hash and bound to the record's own host, so the edge verifies it exactly
// as it verifies a visitor's — nothing new is taught to the edge, and
// changing or clearing the password kills every pass along with every
// visitor's cookie. What it grants is read access to the host for
// gatePassLifetime, and the door is registered for exactly the callers who
// already hold more than that: a person who is a member, and an Instance
// credential, both of which can clear the gate through the PATCH door
// beside this one. A pass is therefore never a way past the password that
// its holder did not already have. Publish is left out on purpose (see the
// registration in authcli.go).
//
// A deploy credential is let in per host, not per door: it gets a pass only
// for a host on a channel where it can put its own build in front of the
// gate today (deployGatePassAllowed). There the pass shows it nothing new. A
// host on stable, on any channel outside its rungs, or on a channel it can
// promote to but not deploy its own build to, is refused, because a
// credential that cannot change what that host serves must not read it.
//
// Refusals follow the instance family: principal first, then the
// byte-identical 404 for a host that is badly shaped or names no record.
func (s *Server) handleAPIInstanceGatePass(w http.ResponseWriter, r *http.Request) {
	principal, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	// The control plane's rule, applied as the PATCH door applies it: a
	// service credential that cannot move the console by itself does not
	// get to read past a gate on it either. A person may.
	p, _ := principalFrom(r.Context())
	if s.refuseServiceControlPlane(w, p, acct.ID, app, "get a gate pass for it") {
		return
	}
	host := r.PathValue("host")
	// Shape-checked before the key builder, as GET does it: {host} arrives
	// percent-decoded, and RecordKey would join a path with separators in it.
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	// The sign-in shape lock, shared, before the record is read and held
	// through the mint (sign-in gate spec §4, §7): no gate turns on between
	// the check below and the cookie.
	hold, unhold := s.holdSigninShape()
	defer unhold()
	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("console: api instances gate pass %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	if ref := s.signinLegacyPassRefusal(ctx, hold, acct, app, *rec); ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	if rec.Gate == "" {
		jsonError(w, http.StatusConflict, "no password gate is set on "+host)
		return
	}
	if p.Kind == PrincipalService && p.Role == svcrole.Deploy {
		// Read as the promote door reads it: an unreadable pipeline is not
		// "no pipeline", or a pipelined app would fall back to the wider
		// scope it opted out of.
		pipe, perr := release.GetPipeline(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app)
		if perr != nil {
			log.Printf("console: api instances gate pass %s/%s: read pipeline: %v", acct.Sqid, app, perr)
			jsonError(w, http.StatusBadGateway, "could not read the pipeline for "+app)
			return
		}
		if !deployGatePassAllowed(p, pipe, rec.Channel) {
			jsonError(w, http.StatusForbidden, "deploy credential "+p.Name+" can't get a gate pass for "+rec.Host+
				". the host follows "+rec.Channel+", where this credential can't deploy its own build")
			return
		}
	}
	expires := time.Now().Add(gatePassLifetime)
	// rec.Host, not the path segment: the edge keys the MAC on the route
	// row's own host, which is the record's, and the two are the same string
	// only because GetRecord found the record by it.
	value := gate.Mint(rec.Host, rec.Gate, expires)
	s.audit(acct, app, principal, "gate-pass", "issued a 15-minute gate pass for "+rec.Host+" to watch a deploy (cli)")
	writeJSON(w, http.StatusOK, map[string]any{
		"name":    gate.CookieName,
		"value":   value,
		"expires": expires.UTC().Format(time.RFC3339),
	})
}

// deployGatePassAllowed says whether a deploy credential can already put a
// build of its own in front of a host on channel, which is what makes a pass
// for that host nothing new (discussion #164, option b). Being allowed to
// PROMOTE there is necessary, not sufficient:
//
//   - beta is entered only from edge (release.PromotionAllowed) and a deploy
//     credential cannot hotfix, so on beta it can only move a build someone
//     else already put on edge;
//   - a channel with a bake window holds a promote for that window, so
//     until it expires the host keeps serving what it served before.
//
// What is left is canary/<name> on any app and edge on an app without a
// pipeline: the channels a deploy credential ships its own build straight
// onto, with nothing in between.
func deployGatePassAllowed(p Principal, pipe *release.Pipeline, channel string) bool {
	if deployScopeAllows(p, pipe, channel, false) != nil {
		return false
	}
	if rung, _ := release.Rung(channel); rung == release.RungBeta {
		return false
	}
	return holdWindow(pipe, channel) == 0
}

// signinLegacyMsg is this door's answer for a sign-in app. Copy id
// door.legacy_pass.
const signinLegacyMsg = "this app has a sign-in gate. update carlos to watch its deploys"

// signinLegacyPassRefusal is the gate-pass door's check, under its shared
// hold (spec §7): no v1 cookie for a record that carries signin, nor while
// the app's row is protected, which begins before the record is written and
// lasts until a clear has finished. A read that fails refuses with 503.
func (s *Server) signinLegacyPassRefusal(ctx context.Context, h signinHold, acct *Account, app string, rec provision.Record) *doorRefusal {
	ref := s.refuseIfSigninProtected(ctx, h, acct, app)
	if rec.SignIn != nil || ref != nil && ref.Status == http.StatusConflict {
		return &doorRefusal{Status: http.StatusConflict, Msg: signinLegacyMsg}
	}
	if ref != nil {
		log.Printf("console: gate pass %s/%s: the sign-in gate could not be read", acct.Sqid, app) // copy: NEW
	}
	return ref
}
