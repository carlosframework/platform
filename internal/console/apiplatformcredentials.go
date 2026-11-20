package console

// The per-customer credential door (platform accounts spec §6.2):
// POST /api/cli/platform/{account}/customers/{customer}/credentials mints a
// short-lived credential bound to one customer account of the platform.
// The store side, and why this credential mint reached by a credential is
// the one allowed, is platform_credentials.go.

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// auditPlatformCustomerCredential is the customer account's audit action for
// a per-customer credential mint, with app accountAuditSubject.
const auditPlatformCustomerCredential = "platform-customer-credential"

type platformCredentialMintRequest struct {
	Role       string   `json:"role"`
	App        string   `json:"app"`
	Rungs      []string `json:"rungs"`
	TTLSeconds int64    `json:"ttl_seconds"`
}

// platformCredentialReply is the mint's 201. Account and Name are the
// customer account's (pre-flight C5: the CLI's Minted line names it).
type platformCredentialReply struct {
	Token     string    `json:"token"`
	Account   string    `json:"account"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	App       string    `json:"app"`
	Rungs     []string  `json:"rungs"`
	ExpiresAt time.Time `json:"expires_at"`
}

// handlePlatformCredentialMint answers POST .../customers/{customer}/credentials.
//
// A refused mint writes nothing (Astra r1-4, ruling B): every refusal comes
// before the platform's pending mints are finished. In order: authorization
// (platformAuthorize), the customer (the stdlib 404), the write budget
// (429 door.rate), the body's shape, the role, app and rungs (400 cred.role,
// or the services door's rung refusals), the lifetime (400 cred.ttl), and a
// Deploy credential's app, which the customer must hold (the stdlib 404).
// Then the gate's second half finishes pending mints (a held one is passed
// over, Task 8 ruling C), and the mint runs under the generation the caller
// was admitted with. The mint re-checks the authority inside its insert
// transaction: a revoke, a re-grant, or the minter's own credential revoked
// meanwhile is 403 door.revoked with nothing written. A store failure is
// 500 cred.failed (pre-flight C10). The customer's history records the mint
// (audit.credential).
func (s *Server) handlePlatformCredentialMint(w http.ResponseWriter, r *http.Request) {
	c, ok := s.platformAuthorize(w, r, "cred.failed")
	if !ok {
		return
	}
	lc, cust, ok := s.platformCustomer(w, r, c)
	if !ok {
		return
	}
	if !s.allowWrite(c.P, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, platformCopy["door.rate"])
		return
	}
	var req platformCredentialMintRequest
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	role, _ := svcrole.Parse(req.Role) // an unknown role is the zero Role, which the shape refuses
	app := strings.TrimSpace(req.App)
	ttl, ok := platformCredentialTTL(req.TTLSeconds)
	if !ok {
		jsonError(w, http.StatusBadRequest, platformCopy["cred.ttl"])
		return
	}
	rungs, ttl, err := platformCredentialShape(role, app, req.Rungs, ttl)
	if err != nil {
		s.platformCredentialRefused(w, r, c, err)
		return
	}
	ctx := r.Context()
	if app != "" {
		found, err := s.store.HasAppInContext(ctx, cust.ID, app)
		if err != nil {
			s.platformCredentialRefused(w, r, c, fmt.Errorf("customer %s: has-app %s: %w", cust.Sqid, app, err))
			return
		}
		if !found {
			http.NotFound(w, r)
			return
		}
	}
	// The gate's second half, now that nothing below refuses up front.
	if !s.platformFinishPending(w, r, c) {
		return
	}
	if s.platformCredentialBeforeInsert != nil {
		s.platformCredentialBeforeInsert()
	}

	name := c.P.Name
	minterHash := ""
	if c.P.Kind == PrincipalUser {
		name = c.P.Address
	} else {
		// The secret this request authenticated with: the mint commits
		// only while the minter's row still holds it (platformMinterHolds).
		minterHash = hashToken(bearer(r))
	}
	raw, expires, err := s.store.NewPlatformCustomerCredential(ctx, PlatformCredentialRequest{
		CustomerID: cust.ID, PlatformAccountID: c.Platform.ID, Generation: c.Grant.Generation, Minter: c.P,
		Name: name, MintedBy: c.Actor, Role: role, App: app, Rungs: req.Rungs, TTL: ttl, MinterTokenHash: minterHash,
	}, time.Now())
	if err != nil {
		s.platformCredentialRefused(w, r, c, err)
		return
	}

	until := expires.Format("2 January 2006 15:04 UTC")
	detail := fmt.Sprintf(platformCopy["audit.credential_publish"], lc.Name, cust.Sqid, until)
	if role == svcrole.Deploy {
		detail = fmt.Sprintf(platformCopy["audit.credential_deploy"], app, lc.Name, cust.Sqid, until)
	}
	s.audit(cust, accountAuditSubject, c.Actor, auditPlatformCustomerCredential, detail)
	reply := platformCredentialReply{Token: raw, Account: cust.Sqid, Name: lc.Name, Role: string(role), App: app,
		Rungs: []string{}, ExpiresAt: expires}
	if rungs != "" {
		reply.Rungs = strings.Split(rungs, ",")
	}
	writeJSON(w, http.StatusCreated, reply)
}

// platformCredentialTTL is the requested lifetime: 0 seconds is the
// default, anything negative or past the maximum is refused before it is
// multiplied (so a huge value cannot wrap into range).
func platformCredentialTTL(seconds int64) (time.Duration, bool) {
	if seconds < 0 || seconds > int64(PlatformCredentialMaxTTL/time.Second) {
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

// platformCredentialRefused answers a refused or failed mint. The rung
// refusals are the services door's (rungMintRefusal, apiservices.go).
func (s *Server) platformCredentialRefused(w http.ResponseWriter, r *http.Request, c platformCaller, err error) {
	if msg, ok := rungMintRefusal(err); ok {
		jsonError(w, http.StatusBadRequest, msg)
		return
	}
	switch {
	case errors.Is(err, ErrPlatformCredentialRole):
		jsonError(w, http.StatusBadRequest, platformCopy["cred.role"])
	case errors.Is(err, ErrPlatformCredentialTTL):
		jsonError(w, http.StatusBadRequest, platformCopy["cred.ttl"])
	case errors.Is(err, ErrPlatformAuthorityEnded):
		jsonError(w, http.StatusForbidden, platformCopy["door.revoked"])
	case errors.Is(err, errPlatformCredentialNoApp):
		http.NotFound(w, r)
	default:
		log.Printf("console: platform %s: mint customer credential: %v", c.Platform.Sqid, err)
		jsonError(w, http.StatusInternalServerError, platformCopy["cred.failed"])
	}
}
