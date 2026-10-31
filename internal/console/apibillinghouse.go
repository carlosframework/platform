package console

import (
	"log"
	"net/http"
	"strings"
	"time"
)

// The house flag (plans 6b, Task 14): an operator marks an account as a
// house account. Its checkout carries the configured house coupon (see
// billingcheckout.go), so it pays nothing. The mark is the operator's call,
// kept with who set it and why.

// handleAPIBillingHouse is POST /api/cli/billing/house, body
// {"account":"<sqid>","on":true,"note":"..."}. It goes through billingDoor
// (signed in, operator, billing configured). An empty note is 400, an
// unknown account 404, and the exempt ops account 409 (planExempt). It writes an audit line. Clearing an account that is
// not marked is not an error.
func (s *Server) handleAPIBillingHouse(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.billingDoor(w, r)
	if !ok {
		return
	}
	var req struct {
		Account string `json:"account"`
		On      bool   `json:"on"`
		Note    string `json:"note"`
	}
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	note := strings.TrimSpace(req.Note)
	if note == "" {
		jsonError(w, http.StatusBadRequest, billingCopyHouseNote)
		return
	}
	acct, err := s.store.AccountBySqid(req.Account)
	if err != nil {
		log.Printf("console: api billing house: account lookup: %v", err)
		jsonError(w, http.StatusInternalServerError, billingCopyFailed)
		return
	}
	if acct == nil {
		http.NotFound(w, r)
		return
	}
	if s.store.planExempt(acct.ID) {
		jsonError(w, http.StatusConflict, planCopyExempt)
		return
	}
	if err := s.store.SetBillingHouse(acct.ID, req.On, addr, note, time.Now()); err != nil {
		log.Printf("console: api billing house %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, billingCopyFailed)
		return
	}
	state := "off"
	if req.On {
		state = "on"
	}
	log.Printf("console: billing house %s %s by %s: %s", acct.Sqid, state, addr, note)
	writeJSON(w, http.StatusOK, map[string]any{"account": acct.Sqid, "house": req.On})
}
