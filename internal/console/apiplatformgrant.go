package console

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The platform grant door (platform accounts spec §5.1, §9.3): a fleet
// operator shows, grants, re-grants and revokes an account's platform
// status. Everyone else gets the stdlib 404, the plan door's convention, and
// no service credential reaches it at all (the zero Set at the mux): granting
// platform status is an operator's act. Unlike the plan door it works with no
// plan catalog; a grant then names no plans.

// Account-level audit actions for the grant, on the platform account's
// history with app accountAuditSubject.
const (
	auditPlatformGrant  = "platform-grant"
	auditPlatformRevoke = "platform-revoke"
)

// maxPlatformCustomers bounds a grant's max_customers (decision D8).
const maxPlatformCustomers = 10000

// platformGrantReply is the grant as the door shows it. Generation is the
// grant's current generation: a revoke moves it on, a re-grant keeps it.
type platformGrantReply struct {
	Account      string     `json:"account"`
	Platform     bool       `json:"platform"`
	State        string     `json:"state"`
	Generation   int64      `json:"generation"`
	MaxCustomers int        `json:"max_customers"`
	Customers    int        `json:"customers"`
	Plans        []string   `json:"plans,omitempty"`
	DefaultPlan  string     `json:"default_plan,omitempty"`
	Reason       string     `json:"reason"`
	GrantedBy    string     `json:"granted_by"`
	GrantedAt    *time.Time `json:"granted_at,omitempty"`
	RevokedBy    string     `json:"revoked_by,omitempty"`
	RevokeReason string     `json:"revoke_reason,omitempty"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
}

// platformRevokeReply is the revoke's answer: the grant, and how many
// credentials that still worked the revoke ended.
type platformRevokeReply struct {
	platformGrantReply
	CredentialsEnded int `json:"credentials_ended"`
}

type putPlatformGrantRequest struct {
	MaxCustomers int      `json:"max_customers"`
	Plans        []string `json:"plans"`
	DefaultPlan  string   `json:"default_plan"`
	Reason       string   `json:"reason"`
}

type revokePlatformGrantRequest struct {
	Reason string `json:"reason"`
}

// platformGrantDoor is the shared gate: an operator and a live account. It
// is accountPlanDoor's gate without the catalog requirement, and it writes
// the refusal itself.
func (s *Server) platformGrantDoor(w http.ResponseWriter, r *http.Request) (addr string, acct *Account, ok bool) {
	addr, ok = s.cliUser(w, r)
	if !ok {
		return "", nil, false
	}
	isOperator, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api platform grant: is-operator: %v", err)
		http.NotFound(w, r)
		return "", nil, false
	}
	if !isOperator {
		http.NotFound(w, r)
		return "", nil, false
	}
	acct, err = s.store.AccountBySqid(r.PathValue("account"))
	if err != nil {
		log.Printf("console: api platform grant: account lookup: %v", err)
		http.NotFound(w, r)
		return "", nil, false
	}
	if acct == nil {
		http.NotFound(w, r)
		return "", nil, false
	}
	return addr, acct, true
}

func (s *Server) handleAPIPlatformGrantGet(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.platformGrantDoor(w, r)
	if !ok {
		return
	}
	reply, found, err := s.platformGrantReplyFor(r, acct)
	if err != nil {
		log.Printf("console: api platform grant %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, platformCopy["grant.failed"])
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, map[string]bool{"platform": false})
		return
	}
	writeJSON(w, http.StatusOK, reply)
}

func (s *Server) handleAPIPlatformGrantPut(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.platformGrantDoor(w, r)
	if !ok {
		return
	}
	if !s.allowWrite(Principal{Address: addr}, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, platformCopy["door.rate"])
		return
	}
	var req putPlatformGrantRequest
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		jsonError(w, http.StatusBadRequest, platformCopy["grant.reason"])
		return
	}
	if acct.ID == OpsAccountID {
		jsonError(w, http.StatusConflict, platformCopy["grant.ops"])
		return
	}
	linkedTo, _, err := s.store.AccountPlatform(r.Context(), acct.ID)
	if err != nil {
		log.Printf("console: api platform grant %s: link: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, platformCopy["grant.failed"])
		return
	}
	if linkedTo != "" {
		jsonError(w, http.StatusConflict, platformCopy["grant.linked"])
		return
	}
	if req.MaxCustomers < 1 || req.MaxCustomers > maxPlatformCustomers {
		jsonError(w, http.StatusBadRequest, platformCopy["grant.max"])
		return
	}
	if id := s.grantPlansProblem(req); id != "" {
		jsonError(w, http.StatusBadRequest, platformCopy[id])
		return
	}
	g := PlatformGrant{AccountID: acct.ID, MaxCustomers: req.MaxCustomers, Plans: grantPlans(req.Plans),
		DefaultPlan: req.DefaultPlan, Reason: reason, GrantedBy: addr}
	if err := s.store.PutPlatformGrant(r.Context(), g, time.Now()); err != nil {
		if errors.Is(err, ErrAccountGone) {
			http.NotFound(w, r)
			return
		}
		log.Printf("console: api platform grant %s: save: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, platformCopy["grant.failed"])
		return
	}
	// The audit row is this write's own values, recorded as soon as the
	// write has committed: a read-back that fails, or a second operator's
	// grant landing in between, cannot lose it or change what it says.
	s.audit(acct, accountAuditSubject, addr, auditPlatformGrant, grantAuditDetail(g))
	reply, found, err := s.platformGrantReplyFor(r, acct)
	if err != nil || !found {
		log.Printf("console: api platform grant %s: read back: found %v, %v", acct.Sqid, found, err)
		jsonError(w, http.StatusInternalServerError, platformCopy["grant.failed"])
		return
	}
	writeJSON(w, http.StatusOK, reply)
}

// grantAuditDetail is the audit text for the grant g writes:
// audit.grant_no_plans for a grant with no plans (pre-flight C17).
func grantAuditDetail(g PlatformGrant) string {
	if len(g.Plans) == 0 {
		return fmt.Sprintf(platformCopy["audit.grant_no_plans"], g.MaxCustomers, g.Reason)
	}
	return fmt.Sprintf(platformCopy["audit.grant"], g.MaxCustomers, strings.Join(g.Plans, ", "), g.DefaultPlan, g.Reason)
}

// grantPlansProblem is the copy id that refuses req's plans, or "". With a
// catalog a grant names at least one of its plans and a default among them;
// without one it names none (decision D8, pre-flight C17).
func (s *Server) grantPlansProblem(req putPlatformGrantRequest) string {
	cat := s.cfg.PlanCatalog
	if cat == nil {
		if len(req.Plans) > 0 || req.DefaultPlan != "" {
			return "grant.no_catalog"
		}
		return ""
	}
	if len(req.Plans) == 0 || !slices.Contains(req.Plans, req.DefaultPlan) {
		return "grant.plans"
	}
	for _, p := range req.Plans {
		if _, ok := cat.Plans[p]; !ok {
			return "grant.plans"
		}
	}
	return ""
}

func (s *Server) handleAPIPlatformGrantRevoke(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.platformGrantDoor(w, r)
	if !ok {
		return
	}
	var req revokePlatformGrantRequest
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		jsonError(w, http.StatusBadRequest, platformCopy["grant.reason"])
		return
	}
	ended, err := s.store.RevokePlatformGrant(r.Context(), acct.ID, addr, reason, time.Now())
	if errors.Is(err, ErrNotPlatform) {
		jsonError(w, http.StatusConflict, platformCopy["grant.not_platform"])
		return
	}
	if err != nil {
		log.Printf("console: api platform revoke %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, platformCopy["grant.failed"])
		return
	}
	s.audit(acct, accountAuditSubject, addr, auditPlatformRevoke, fmt.Sprintf(platformCopy["audit.revoke"], ended, reason))
	reply, found, err := s.platformGrantReplyFor(r, acct)
	if err != nil || !found {
		log.Printf("console: api platform revoke %s: read back: found %v, %v", acct.Sqid, found, err)
		jsonError(w, http.StatusInternalServerError, platformCopy["grant.failed"])
		return
	}
	writeJSON(w, http.StatusOK, platformRevokeReply{platformGrantReply: reply, CredentialsEnded: ended})
}

// platformGrantReplyFor reads acct's grant and its customer count. found is
// false when the account has no grant row. The state is the row's, for an
// operator to read: this door shows the grant and never authorizes on it.
func (s *Server) platformGrantReplyFor(r *http.Request, acct *Account) (platformGrantReply, bool, error) {
	g, err := s.store.PlatformGrant(r.Context(), acct.ID)
	if err != nil || g == nil {
		return platformGrantReply{}, false, err
	}
	customers, err := s.store.LinkedCustomerCount(r.Context(), acct.Sqid)
	if err != nil {
		return platformGrantReply{}, false, err
	}
	granted := g.GrantedAt.UTC()
	reply := platformGrantReply{Account: acct.Sqid, Platform: true, State: g.State, Generation: g.Generation,
		MaxCustomers: g.MaxCustomers, Customers: customers, Plans: g.Plans, DefaultPlan: g.DefaultPlan,
		Reason: g.Reason, GrantedBy: g.GrantedBy, GrantedAt: &granted}
	if g.State == PlatformGrantRevoked {
		reply.RevokedBy, reply.RevokeReason = g.RevokedBy, g.RevokeReason
		if !g.RevokedAt.IsZero() {
			revoked := g.RevokedAt.UTC()
			reply.RevokedAt = &revoked
		}
	}
	return reply, true, nil
}
