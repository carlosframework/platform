package console

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The doors that turn a sign-in gate on and off (#852, spec §5.3, §22): PUT
// and DELETE /api/cli/apps/{account}/{app}/signin-gate, for people only, and
// the settings form. On is any member's; off opens the app to everyone, so it
// is an owner's, behind a fresh passkey at the form.

const (
	signinFlashOnMsg  = "Turning on the sign-in gate for {app}."  // copy: settings.flash.on
	signinFlashOffMsg = "Turning off the sign-in gate for {app}." // copy: settings.flash.off
	signinActionMsg   = "action must be on or off"                // copy: NEW
)

// The doors' declared routes. signinRouteOf names them as the mux would, so
// the checks made before the mux agree with it: serveAdmitted does not admit
// them (a repeated set or clear answers while the console is starting, spec
// §4 "A repeated set"; clear writes no record; set admits itself in
// signinSet), and on a claims console signinFront answers their 409.
const (
	signinSetPattern   = "PUT /api/cli/apps/{account}/{app}/signin-gate"
	signinClearPattern = "DELETE /api/cli/apps/{account}/{app}/signin-gate"
	signinFormPattern  = "POST /a/{sqid}/apps/{app}/signin-gate"
)

// handleAPISigninGateSet turns the app's sign-in gate on.
func (s *Server) handleAPISigninGateSet(w http.ResponseWriter, r *http.Request) {
	by, acct, app, ok := s.signinGateAPI(w, r)
	if !ok {
		return
	}
	gate, ref := s.signinSet(r.Context(), acct, app, by)
	signinGateReply(w, r, gate, ref)
}

// handleAPISigninGateClear turns it off: an owner's act.
func (s *Server) handleAPISigninGateClear(w http.ResponseWriter, r *http.Request) {
	by, acct, app, ok := s.signinGateAPI(w, r)
	if !ok || !s.apiStepUpOwnerOnly(w, r, acct, "turn off a sign-in gate") {
		return
	}
	gate, ref := s.signinClear(r.Context(), acct, app, by)
	signinGateReply(w, r, gate, ref)
}

// signinGateAPI is both API doors' entry: the host-claim refusal before any
// app read (§22 item 5), a person (every service credential is refused by the
// registration, and here), the family's membership and app 404, then the
// instance doors' budget.
func (s *Server) signinGateAPI(w http.ResponseWriter, r *http.Request) (by string, acct *Account, app string, ok bool) {
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimSigninUnsupportedMsg)
		return "", nil, "", false
	}
	if !s.apiPerson(w, r) {
		return "", nil, "", false
	}
	if by, acct, app, ok = s.apiAccountApp(w, r); !ok {
		return "", nil, "", false
	}
	if !s.cli.instances.allow(hashToken(bearer(r)), time.Now()) {
		jsonError(w, http.StatusTooManyRequests, mainGateCopy().tooMany("instance"))
		return "", nil, "", false
	}
	return by, acct, app, true
}

func signinGateReply(w http.ResponseWriter, r *http.Request, gate signinGate, ref *signinRefusal) {
	if ref == nil {
		writeJSON(w, http.StatusOK, gate.answer())
		return
	}
	if ref.Status == http.StatusNotFound {
		http.NotFound(w, r) // as a non-member meets at the door
		return
	}
	if ref.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(ref.RetryAfter))
	}
	jsonError(w, ref.Status, ref.Msg)
}

// handleAppSigninGate is the settings form. The order is handleRemoveMember's
// and load-bearing: session and membership, CSRF, then for off the owner,
// whose refusal is owner()'s own 404, and the fresh passkey last, so nobody
// but an owner is ever asked for one. The host-claim refusal comes before all
// of it and reads nothing of the app.
func (s *Server) handleAppSigninGate(w http.ResponseWriter, r *http.Request) {
	if s.cfg.HostClaim {
		s.renderMessage(w, r, http.StatusConflict, "Refused", claimSigninUnsupportedMsg)
		return
	}
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if r.PathValue("sqid") != acct.Sqid {
		http.NotFound(w, r) // a mutation names its account exactly
		return
	}
	// From the POST body only: the step-up parks PostForm, so a query value
	// read here would not be the one replayed.
	action := r.PostFormValue("action")
	if action == signinOff && role != RoleOwner {
		http.NotFound(w, r) // owner()'s answer for a member
		return
	}
	if s.refuseAppNoBucket(w, r) {
		return
	}
	var ref *signinRefusal
	flash := signinFlashOnMsg
	switch action {
	case signinOn:
		_, ref = s.signinSet(r.Context(), acct, app, addr)
	case signinOff:
		// The confirm card comes after the owner's 404 and before the
		// passkey (confirm.go), and only while the gate is on.
		// A failed read stops the request with its refusal (below).
		if !confirmed(r) {
			var cv *ConfirmView
			if cv, ref = s.signinOffConfirm(r.Context(), acct, app, raw); cv != nil {
				s.renderConfirm(w, r, addr, raw, acct, role, app, cv)
				return
			}
			if ref != nil {
				break
			}
		}
		if !s.requireFreshAuth(w, r, addr, raw) {
			return
		}
		flash = signinFlashOffMsg
		_, ref = s.signinClear(r.Context(), acct, app, addr)
	default:
		http.Error(w, signinActionMsg, http.StatusBadRequest)
		return
	}
	if ref != nil && (ref.Status == http.StatusNotFound || ref.Status == http.StatusForbidden) {
		http.NotFound(w, r) // removed or demoted since: the gates' own answer above
		return
	}
	if ref != nil {
		s.setFlash(w, "err", ref.Msg)
	} else {
		s.setFlash(w, "ok", strings.ReplaceAll(flash, "{app}", app))
	}
	http.Redirect(w, r, appSettingsURL(acct.Sqid, app, "domains"), http.StatusSeeOther)
}
