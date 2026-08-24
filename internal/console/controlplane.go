// Control-plane apps: the flag that says "this app IS the platform".
//
// It gates DESTRUCTION, not promotion, and the asymmetry is the whole design.
// Deploying the console should be as ordinary as deploying any app — that is
// what this slice exists to make true — so a promote gate would defeat it:
// `stable`'s fresh-auth 403 has no API-side step-up, and `carlos deploy`
// log.Fatalfs on a failed promote AFTER the ship has already landed
// (deploy.go), so any gate there would leave every console deploy half-done.
// Destroying the console is the act that deserves a wall, and it had none:
// handlePurgeApp will delete apps/<sqid>/console/** — the release history the
// fleet is currently running — behind an owner check, a typed name and a
// passkey, none of which knows what this app is.
//
// Refused OUTRIGHT rather than behind fresh auth. A gesture proves intent,
// and intent is not the thing in doubt: an operator who means to delete the
// console can clear the flag first, which is a separate, deliberate act with
// its own record.
//
// The one promote-side restriction is about WHO, not whether: a person with
// ops membership may roll the control plane, a service credential may not.
package console

import (
	"log"
	"net/http"
)

// controlPlaneRefusal answers "may this door proceed?" for a destructive verb.
// msg is "" when the app is not the control plane and the caller may carry on;
// otherwise msg is the sentence to show and status the code a JSON door should
// send with it.
//
// Callers MUST be past their own membership gate first — the byte-identical
// 404 protects account membership, and consulting the flag before it would
// turn this refusal into an oracle for which accounts hold a control-plane
// app.
//
// A lookup failure REFUSES too, with a 503 rather than a 403: the alternative
// — treating an unreadable row as "not the control plane" — makes a database
// blip the way past the guard. The error itself is logged, never returned:
// the caller gets one fixed sentence, as with every other store failure here.
func (s *Server) controlPlaneRefusal(accountID int64, app, verb string) (msg string, status int) {
	cp, _, err := s.store.AppFlags(accountID, app)
	if err != nil {
		log.Printf("console: control-plane check %s in account %d: %v", app, accountID, err)
		return "Could not check whether " + app + " is the control plane — nothing was changed. Try again.",
			http.StatusServiceUnavailable
	}
	if !cp {
		return "", 0
	}
	return app + " is marked as the control plane, so it cannot be " + verb +
		" — clear the control-plane flag first if you really mean to.", http.StatusForbidden
}

// refuseControlPlane is controlPlaneRefusal for the JSON doors: it writes the
// refusal and returns true when the caller must stop. Browser doors render
// pages and set flashes, so they call controlPlaneRefusal directly and hand
// msg to their own back()/fail() closure.
func (s *Server) refuseControlPlane(w http.ResponseWriter, accountID int64, app, verb string) bool {
	msg, status := s.controlPlaneRefusal(accountID, app, verb)
	if msg == "" {
		return false
	}
	jsonError(w, status, msg)
	return true
}

// refuseServiceControlPlane is the promote pair's gate, and the whole of what
// the flag does on the promote path: a service credential cannot move a
// control-plane app's channel pointer; a PERSON with ops membership can, and
// must be able to — gating a person here would break `carlos deploy -app
// console`, the command this work exists to make ordinary.
//
// The flag is only read for a service, so a person's promote does not grow a
// database round trip it has no use for.
func (s *Server) refuseServiceControlPlane(w http.ResponseWriter, p Principal, accountID int64, app, verb string) bool {
	if p.Kind == PrincipalUser {
		return false
	}
	cp, _, err := s.store.AppFlags(accountID, app)
	if err != nil {
		log.Printf("console: control-plane check %s in account %d: %v", app, accountID, err)
		jsonError(w, http.StatusServiceUnavailable,
			"could not check this app's control-plane status — nothing was changed")
		return true
	}
	if !cp {
		return false
	}
	jsonError(w, http.StatusForbidden,
		app+" is the control plane — a service credential cannot "+verb+" it; a person must")
	return true
}
