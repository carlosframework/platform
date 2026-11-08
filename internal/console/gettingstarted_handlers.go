package console

import (
	"crypto/subtle"
	"log"
	"net/http"
	"time"
)

// The Getting started preference handlers are POST
// /a/{sqid}/getting-started/{hide,show,skip,done}: any member, CSRF, the
// person always the session's address (never a form field), so a member
// can only change their own checklist. The marks are personal preferences
// that grant nothing, so a demo account takes them like any other.

// gsMarkFor is the mark Skip or Mark done records for step; only the
// secrets and domain steps take one.
var gsMarkFor = map[string]map[string]gsMark{
	"skip": {"secrets": gsSecretsSkip, "domain": gsDomainSkip},
	"done": {"secrets": gsSecretsDone, "domain": gsDomainDone},
}

// gettingStartedRequest gates a preference POST: session, membership and
// CSRF. It answers the refusal itself when ok is false.
func (s *Server) gettingStartedRequest(w http.ResponseWriter, r *http.Request) (addr string, acct *Account, ok bool) {
	addr, raw, acct, _, ok := s.account(w, r)
	if !ok {
		return "", nil, false
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return "", nil, false
	}
	return addr, acct, true
}

// gettingStartedSaved finishes a preference POST: back to the account home,
// or the save-failed message.
func (s *Server) gettingStartedSaved(w http.ResponseWriter, r *http.Request, acct *Account, what string, err error) {
	if err != nil {
		log.Printf("console: getting started %s %s: %v", what, acct.Sqid, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", approvedGettingStartedCopy.SaveFailed)
		return
	}
	http.Redirect(w, r, accountHomeURL(acct.Sqid, ""), http.StatusSeeOther)
}

// handleGettingStartedHide is POST /a/{sqid}/getting-started/hide.
func (s *Server) handleGettingStartedHide(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.gettingStartedRequest(w, r)
	if !ok {
		return
	}
	s.gettingStartedSaved(w, r, acct, "hide", s.store.SetGettingStartedMark(acct.ID, addr, gsHidden, time.Now()))
}

// handleGettingStartedShow is POST /a/{sqid}/getting-started/show: it
// clears every mark the person has in the account.
func (s *Server) handleGettingStartedShow(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.gettingStartedRequest(w, r)
	if !ok {
		return
	}
	s.gettingStartedSaved(w, r, acct, "show", s.store.ResetGettingStarted(acct.ID, addr))
}

// handleGettingStartedSkip is POST /a/{sqid}/getting-started/skip.
func (s *Server) handleGettingStartedSkip(w http.ResponseWriter, r *http.Request) {
	s.gettingStartedStep(w, r, "skip")
}

// handleGettingStartedDone is POST /a/{sqid}/getting-started/done.
func (s *Server) handleGettingStartedDone(w http.ResponseWriter, r *http.Request) {
	s.gettingStartedStep(w, r, "done")
}

// gettingStartedStep records Skip or Mark done for step=secrets|domain;
// any other step is refused with nothing written.
func (s *Server) gettingStartedStep(w http.ResponseWriter, r *http.Request, action string) {
	addr, acct, ok := s.gettingStartedRequest(w, r)
	if !ok {
		return
	}
	m, ok := gsMarkFor[action][r.FormValue("step")]
	if !ok {
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", "That request could not be read.")
		return
	}
	s.gettingStartedSaved(w, r, acct, action, s.store.SetGettingStartedMark(acct.ID, addr, m, time.Now()))
}
