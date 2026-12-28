package console

// The platform doors (platform accounts spec §6.1): a platform account
// creates, lists, shows and updates the customer accounts it runs.
//
// Every door is registered with svcrole.Exactly(svcrole.Platform), so the
// only service credential that reaches one is a platform credential (Admin
// is out on purpose); a person reaches them too, and platformGate admits an
// owner of the platform account only.
//
// Customer creation keeps one invariant (Astra r1-1): one live account per
// (platform, ref), and a promised account uses capacity from the moment it
// is promised until it exists. The promise (a pending mint) is written
// before the bucket is touched, the bucket write is idempotent on the
// promise's id (domains.MintLinkedAccount), and every path finishes
// promises before it reads capacity or refs. Creation and platform deletion
// share the platform lifecycle lock (lockPlatformLifecycle; Astra r1-3,
// r2-1), so a create never lands on a platform being deleted.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/svcrole"
)

// Account-level audit actions for customer creation and update, with app
// accountAuditSubject. A create writes one on the platform account's
// history and one on the customer's; a rename or a plan change writes the
// same row on both.
const (
	auditPlatformCustomerCreate  = "platform-customer-create"
	auditPlatformCustomerCreated = "platform-customer-created"
	auditPlatformCustomerRename  = "platform-customer-rename"
	auditPlatformCustomerPlan    = "platform-customer-plan"
)

// maxPlatformRef is the longest customer reference (decision D5).
const maxPlatformRef = 64

// platformCaller is who passed platformGate: the principal, the platform
// account it speaks for, and the grant it was admitted under.
type platformCaller struct {
	P        Principal
	Platform *Account
	Grant    *PlatformGrant
	Actor    string // auditActor(P, Platform)
	// failRow is the copy id of the door's own failure row (pre-flight
	// C10; list.failed and show.failed on the read doors).
	failRow string
	// read marks a read door: a pending mint it cannot finish is logged
	// and the request goes on, and a store failure is 500, not 502.
	read bool
}

// platformCustomerView is one customer account as the platform doors show
// it. Plan and PlanSource are empty for a customer with no plan row (a
// console with no plan catalog).
type platformCustomerView struct {
	Account    string              `json:"account"`
	Name       string              `json:"name"`
	Ref        string              `json:"ref,omitempty"`
	Plan       string              `json:"plan,omitempty"`
	PlanSource string              `json:"plan_source,omitempty"`
	Claimed    bool                `json:"claimed"`
	CreatedAt  time.Time           `json:"created_at"`
	Usage      []platformUsageView `json:"usage"`
}

// platformUsageView is one cap's usage in its current period.
type platformUsageView struct {
	Cap       string     `json:"cap"`
	Used      int64      `json:"used"`
	Limit     int64      `json:"limit"`
	Level     string     `json:"level"`
	GraceEnds *time.Time `json:"grace_ends,omitempty"`
}

// platformCustomerList is the list door's reply. Count is what counts
// against MaxCustomers: live customers and unfinished promises.
type platformCustomerList struct {
	Platform     string                 `json:"platform"`
	MaxCustomers int                    `json:"max_customers"`
	Count        int                    `json:"count"`
	Customers    []platformCustomerView `json:"customers"`
}

// platformCreateReply is the create door's reply: 201 with created true
// for a new account, 200 with created false for a ref already held.
type platformCreateReply struct {
	Created  bool                 `json:"created"`
	Customer platformCustomerView `json:"customer"`
}

// validPlatformRef reports whether ref is a customer reference: 1 to 64 of
// A-Z a-z 0-9 . _ : - (decision D5). Case-sensitive.
func validPlatformRef(ref string) bool {
	if len(ref) < 1 || len(ref) > maxPlatformRef {
		return false
	}
	for i := 0; i < len(ref); i++ {
		switch c := ref[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}

// platformGate is a read door's gate: platformAuthorize, then, when the
// platform has pending mints, they are finished under the platform
// lifecycle lock, released before the handler runs (the lock is not
// re-entrant). A held promise is passed over and the door goes on (fix
// round 2), and a finish that fails for any other reason is logged and the
// door goes on too. failRow is the door's own failure row for a store
// error (list.failed, show.failed). One indexed query when there are none.
//
// Create runs platformAuthorize alone and finishes under its own hold of
// the lock, after it has validated its body, so a refused create writes
// nothing (Astra P2-4). Update runs platformAuthorize, its refusals, then
// platformFinishPending (ruling B, Task 9 fix round 1).
func (s *Server) platformGate(w http.ResponseWriter, r *http.Request, failRow string) (platformCaller, bool) {
	c, ok := s.platformAuthorizeDoor(w, r, failRow, true)
	if !ok || !s.platformFinishPending(w, r, c) {
		return platformCaller{}, false
	}
	return c, true
}

// platformAuthorize is who may use a platform door, in order, writing
// nothing:
//
//   - apiPrincipalAccount: the platform credential's own account, or an
//     account the person belongs to; anything else is the family's 404;
//   - a person who is not an owner, or a platform credential whose minter
//     is not one now, is 403 door.not_owner;
//   - no grant is 403 door.not_platform, and a grant whose generation is not
//     live is 403 door.revoked. It authorizes on PlatformGenerationLive,
//     never on the grant row's state alone: a deleted platform's grant row
//     can still read active. A platform credential is held to the
//     generation it was minted in, which resolution already checked (Task
//     7); a revoke landing since then is caught here.
//
// failRow is the door's own failure row, for a store error.
func (s *Server) platformAuthorize(w http.ResponseWriter, r *http.Request, failRow string) (platformCaller, bool) {
	return s.platformAuthorizeDoor(w, r, failRow, false)
}

// platformAuthorizeDoor is platformAuthorize for a read door (read) or a
// write door.
func (s *Server) platformAuthorizeDoor(w http.ResponseWriter, r *http.Request, failRow string, read bool) (platformCaller, bool) {
	p, acct, ok := s.apiPrincipalAccount(w, r)
	if !ok {
		return platformCaller{}, false
	}
	ctx := r.Context()
	gen := int64(0)
	switch p.Kind {
	case PrincipalUser:
		if acct.Role != RoleOwner {
			jsonError(w, http.StatusForbidden, platformCopy["door.not_owner"])
			return platformCaller{}, false
		}
	case PrincipalService:
		// The role gate admitted only the platform role, and resolution
		// bound it to its own account. Fail closed if either ever changed.
		if p.Role != svcrole.Platform || p.PlatformAccountID != acct.ID || p.PlatformGeneration == 0 {
			http.NotFound(w, r)
			return platformCaller{}, false
		}
		// A platform credential is held to its minter's role now, as a
		// person is above and as every owner gate holds a service
		// credential (ownerAuthority): an owner who steps down to member
		// takes the platform doors from what they minted (review round 3,
		// Astra P2). The mint re-checks it in its insert transaction
		// (platformMinterHolds).
		if !s.ownerAuthority(p, acct) {
			jsonError(w, http.StatusForbidden, platformCopy["door.not_owner"])
			return platformCaller{}, false
		}
		gen = p.PlatformGeneration
	default:
		http.NotFound(w, r)
		return platformCaller{}, false
	}
	c := platformCaller{P: p, Platform: acct, Actor: auditActor(p, acct), failRow: failRow, read: read}
	g, err := s.store.PlatformGrant(ctx, acct.ID)
	if err != nil {
		log.Printf("console: platform %s: read grant: %v", acct.Sqid, err)
		s.platformDoorFailed(w, c)
		return platformCaller{}, false
	}
	if g == nil {
		jsonError(w, http.StatusForbidden, platformCopy["door.not_platform"])
		return platformCaller{}, false
	}
	if gen == 0 {
		gen = g.Generation
	}
	if _, live := s.store.PlatformGenerationLive(ctx, s.store.db, acct.ID, gen); !live || gen != g.Generation {
		jsonError(w, http.StatusForbidden, platformCopy["door.revoked"])
		return platformCaller{}, false
	}
	c.Grant = g
	return c, true
}

// platformFinishPending is the gate's second half: when the platform has
// pending mints, they are finished under the platform lifecycle lock,
// released before it returns. It answers whether the door goes on: on a
// write door a failed finish is answered with the door's row (pre-flight
// C10); on a read door it is logged and the door goes on. A
// write door that validates its request first (create, update; ruling B)
// runs platformAuthorize, its refusals, then this.
func (s *Server) platformFinishPending(w http.ResponseWriter, r *http.Request, c platformCaller) bool {
	ctx := r.Context()
	acct := c.Platform
	pending, err := s.store.PendingPlatformMints(ctx, acct.Sqid)
	// With nothing pending but a held promise still backed off (an operator
	// removed it), finishPendingMints drops its entry: it re-reads the
	// pending mints under the lock, as every backoff is set under it. This
	// snapshot, read outside the lock, may be stale and must never prune
	// (Astra, follow-ups review): it could erase a backoff set since.
	if err == nil && (len(pending) > 0 || s.mintBackoffFor(acct.Sqid)) {
		unlock := s.lockPlatformLifecycle(acct.Sqid)
		err = s.finishPendingMints(ctx, acct)
		unlock()
	}
	if err != nil {
		log.Printf("console: platform %s: finish pending customer creates: %v", acct.Sqid, err)
		if !c.read {
			s.platformDoorFailed(w, c)
			return false
		}
	}
	return true
}

// platformDoorFailed answers a store or bucket failure with the door's own
// failure row: 502 on a write door (pre-flight C10), 500 on a read door.
func (s *Server) platformDoorFailed(w http.ResponseWriter, c platformCaller) {
	if c.read {
		jsonError(w, http.StatusInternalServerError, platformCopy[c.failRow])
		return
	}
	jsonError(w, http.StatusBadGateway, platformCopy[c.failRow])
}

// platformCustomer resolves the {customer} segment to a live customer of
// the caller's platform. Anything else (unknown, deleted, unlinked, or
// another platform's) is the stdlib 404, byte-identical whatever the
// reason. The *Account is the customer's, for the doors that act on it.
func (s *Server) platformCustomer(w http.ResponseWriter, r *http.Request, c platformCaller) (*LinkedCustomer, *Account, bool) {
	cust, err := s.store.LinkedCustomer(r.Context(), c.Platform.Sqid, r.PathValue("customer"))
	if err != nil {
		log.Printf("console: platform %s: read customer: %v", c.Platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return nil, nil, false
	}
	if cust == nil {
		http.NotFound(w, r)
		return nil, nil, false
	}
	// A platform reads a suspended customer and changes nothing of it.
	if r.Method != http.MethodGet && r.Method != http.MethodHead && s.refuseSuspended(w, r, &Account{ID: cust.ID}, "") {
		return nil, nil, false
	}
	return cust, &Account{ID: cust.ID, Sqid: cust.Sqid, Name: cust.Name, CreatedAt: cust.CreatedAt.UTC()}, true
}

// handlePlatformCustomerList answers GET .../customers: every live customer
// with its plan and usage, or with ?ref= the one holding that reference.
func (s *Server) handlePlatformCustomerList(w http.ResponseWriter, r *http.Request) {
	c, ok := s.platformGate(w, r, "list.failed")
	if !ok {
		return
	}
	ctx := r.Context()
	now := time.Now()
	views := []platformCustomerView{}
	if ref := r.URL.Query().Get("ref"); ref != "" {
		cust, err := s.store.LinkedCustomerByRef(ctx, c.Platform.Sqid, ref)
		if err != nil {
			log.Printf("console: platform %s: customer by ref: %v", c.Platform.Sqid, err)
			s.platformDoorFailed(w, c)
			return
		}
		if cust != nil {
			v, err := s.customerView(ctx, *cust, now)
			if err != nil {
				log.Printf("console: platform %s: customer %s: %v", c.Platform.Sqid, cust.Sqid, err)
				s.platformDoorFailed(w, c)
				return
			}
			views = append(views, v)
		}
	} else {
		customers, err := s.store.LinkedCustomers(ctx, c.Platform.Sqid)
		if err != nil {
			log.Printf("console: platform %s: list customers: %v", c.Platform.Sqid, err)
			s.platformDoorFailed(w, c)
			return
		}
		planRows, capRows, err := s.store.LinkedCustomerPlans(ctx, c.Platform.Sqid)
		if err != nil {
			log.Printf("console: platform %s: customer plans: %v", c.Platform.Sqid, err)
			s.platformDoorFailed(w, c)
			return
		}
		for _, cust := range customers {
			var plan *AccountPlanRow
			if row, ok := planRows[cust.ID]; ok {
				plan = &row
			}
			views = append(views, platformView(cust, plan, s.withoutPaidBoxes(ctx, cust.ID, capRows[cust.ID]), now))
		}
	}
	count, err := s.store.LinkedCustomerCount(ctx, c.Platform.Sqid)
	if err != nil {
		log.Printf("console: platform %s: count customers: %v", c.Platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	writeJSON(w, http.StatusOK, platformCustomerList{Platform: c.Platform.Sqid, MaxCustomers: c.Grant.MaxCustomers,
		Count: count, Customers: views})
}

// handlePlatformCustomerShow answers GET .../customers/{customer}.
func (s *Server) handlePlatformCustomerShow(w http.ResponseWriter, r *http.Request) {
	c, ok := s.platformGate(w, r, "show.failed")
	if !ok {
		return
	}
	cust, _, ok := s.platformCustomer(w, r, c)
	if !ok {
		return
	}
	v, err := s.customerView(r.Context(), *cust, time.Now())
	if err != nil {
		log.Printf("console: platform %s: customer %s: %v", c.Platform.Sqid, cust.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// customerView reads one customer's plan row and cap rows and builds its
// view.
func (s *Server) customerView(ctx context.Context, cust LinkedCustomer, now time.Time) (platformCustomerView, error) {
	plan, err := s.store.AccountPlanContext(ctx, cust.ID)
	if err != nil {
		return platformCustomerView{}, err
	}
	caps, err := s.currentCapStates(ctx, cust.ID)
	if err != nil {
		return platformCustomerView{}, err
	}
	return platformView(cust, plan, caps, now), nil
}

// platformView is the customer's view: its usage is the cap rows of the
// current period only, in capOrder (caps arrive in it).
func platformView(cust LinkedCustomer, plan *AccountPlanRow, caps []capState, now time.Time) platformCustomerView {
	v := platformCustomerView{Account: cust.Sqid, Name: cust.Name, Ref: cust.Ref, Claimed: cust.Owners > 0,
		CreatedAt: cust.CreatedAt.UTC(), Usage: []platformUsageView{}}
	if plan != nil {
		v.Plan, v.PlanSource = plan.Plan, plan.Source
	}
	for _, st := range caps {
		if st.Period != capPeriod(st.Cap, now) {
			continue
		}
		u := platformUsageView{Cap: string(st.Cap), Used: st.Used, Limit: st.Limit, Level: string(st.Level)}
		if !st.GraceEnds.IsZero() {
			g := st.GraceEnds.UTC()
			u.GraceEnds = &g
		}
		v.Usage = append(v.Usage, u)
	}
	return v
}

type createPlatformCustomerRequest struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
	Plan string `json:"plan"`
}

// handlePlatformCustomerCreate answers POST .../customers. The steps, in
// order (platform accounts plan, Task 8):
//
//  1. authorize (platformAuthorize, which writes nothing), then validate
//     the body: name, ref, and a plan within the grant. A refusal here
//     writes nothing, not even the finish of an earlier promise;
//  2. take the platform lifecycle lock (no other lock held) and re-read the
//     platform and its grant under it: a platform deleted or revoked while
//     this request waited gets nothing, and the plan and the cap are the
//     grant's as it stands now;
//  3. finish the requested ref's own pending mint, alone, so a retry after
//     a failed finish lands on the account the first attempt minted, and a
//     held one is refused before anything else is written; then the
//     platform's other pending mints;
//  4. a ref a live customer holds answers 200 with it, spending nothing;
//  5. the create budget, then the cap, pending mints included;
//  6. promise the customer (ReservePlatformMint) before the bucket is
//     touched;
//  7. mint into the bucket and finish the promise (finishPlatformMint).
//
// A failure in step 7 leaves the promise in place, still counting against
// the cap and holding its ref, and the next platform request finishes it.
func (s *Server) handlePlatformCustomerCreate(w http.ResponseWriter, r *http.Request) {
	// platformAuthorize, not the gate: pending mints are finished in step
	// 3, after the body is validated, so a refused create writes nothing.
	c, ok := s.platformAuthorize(w, r, "create.failed")
	if !ok {
		return
	}
	var req createPlatformCustomerRequest
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	if !domains.ValidAccountName(req.Name) {
		jsonError(w, http.StatusBadRequest, platformCopy["create.name"])
		return
	}
	if req.Ref != "" && !validPlatformRef(req.Ref) {
		jsonError(w, http.StatusBadRequest, platformCopy["create.ref"])
		return
	}
	// The plan itself is taken again under the lock, from the grant as it
	// stands then; this early pass only refuses.
	if _, refusal := s.platformCreatePlan(c.Grant, req.Plan); refusal != "" {
		jsonError(w, http.StatusBadRequest, refusal)
		return
	}
	ctx := r.Context()
	if s.cfg.Releases == nil {
		log.Printf("console: platform %s: create customer: no deployment bucket", c.Platform.Sqid)
		s.platformDoorFailed(w, c)
		return
	}

	// Step 2. Platform deletion takes this lock too (Astra r1-3, r2-1).
	if err := s.platformStep("lock"); err != nil {
		log.Printf("console: platform %s: create customer: %v", c.Platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	defer s.lockPlatformLifecycle(c.Platform.Sqid)()
	platform, err := s.store.AccountByIDContext(ctx, c.Platform.ID)
	if err != nil {
		log.Printf("console: platform %s: create customer: re-read platform: %v", c.Platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	if platform == nil || platform.Sqid != c.Platform.Sqid {
		http.NotFound(w, r)
		return
	}
	if _, live := s.store.PlatformGenerationLive(ctx, s.store.db, platform.ID, c.Grant.Generation); !live {
		jsonError(w, http.StatusForbidden, platformCopy["door.revoked"])
		return
	}
	// The grant as it stands under the lock: an operator may have changed
	// its plans or its max since the gate read it.
	grant, err := s.store.PlatformGrant(ctx, platform.ID)
	if err != nil || grant == nil {
		log.Printf("console: platform %s: create customer: re-read grant: %+v %v", platform.Sqid, grant, err)
		s.platformDoorFailed(w, c)
		return
	}
	plan, refusal := s.platformCreatePlan(grant, req.Plan)
	if refusal != "" {
		jsonError(w, http.StatusBadRequest, refusal)
		return
	}

	// The requested ref's own promise first, alone (fix round 3): a retry
	// after a failed finish lands on the account its first attempt minted,
	// and a held promise refuses here, before anything else is finished, so
	// the refused create writes nothing.
	if req.Ref != "" {
		pending, err := s.store.PendingPlatformMints(ctx, platform.Sqid)
		if err != nil {
			log.Printf("console: platform %s: create customer: pending creates: %v", platform.Sqid, err)
			s.platformDoorFailed(w, c)
			return
		}
		for _, m := range pending {
			if m.Ref != req.Ref {
				continue
			}
			if _, err := s.finishPlatformMintPaced(ctx, platform, m); err != nil && !errors.Is(err, errPlatformMintEnded) {
				// Inside a held promise's backoff window the refusal is not
				// logged again: it was logged with the try that held it.
				if !errors.Is(err, errMintBackedOff) {
					log.Printf("console: platform %s: create customer for ref %q refused: its pending create %s "+
						"did not finish: %v", platform.Sqid, req.Ref, m.MintID, err)
				}
				s.platformDoorFailed(w, c)
				return
			}
			break
		}
	}

	// Step 3. The platform's other promises; a held one is passed over
	// (fix round 2) and fails only a create for its own ref, above.
	if err := s.finishPendingMints(ctx, platform); err != nil {
		log.Printf("console: platform %s: create customer: finish pending creates: %v", platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}

	// Step 4.
	if req.Ref != "" {
		held, err := s.store.LinkedCustomerByRef(ctx, platform.Sqid, req.Ref)
		if err != nil {
			log.Printf("console: platform %s: create customer: ref: %v", platform.Sqid, err)
			s.platformDoorFailed(w, c)
			return
		}
		if held != nil {
			s.writePlatformCreated(ctx, w, c, *held, false)
			return
		}
	}

	// Step 5.
	now := time.Now()
	if !s.allowCreate(c.P, now) {
		jsonError(w, http.StatusTooManyRequests, platformCopy["create.rate"])
		return
	}
	count, err := s.store.LinkedCustomerCount(ctx, platform.Sqid)
	if err != nil {
		log.Printf("console: platform %s: create customer: count: %v", platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	if count >= grant.MaxCustomers {
		jsonError(w, http.StatusConflict, fmt.Sprintf(platformCopy["create.cap"], count))
		return
	}

	// Step 6.
	mintID, err := newCredentialID()
	if err != nil {
		log.Printf("console: platform %s: create customer: mint id: %v", platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	m := PendingMint{MintID: mintID, Platform: platform.Sqid, Ref: req.Ref, Name: req.Name, Plan: plan,
		PlanReason: fmt.Sprintf("platform %s", platform.Sqid), By: c.Actor, CreatedAt: now}
	if err := s.store.ReservePlatformMint(ctx, m); err != nil {
		log.Printf("console: platform %s: create customer: reserve: %v", platform.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}

	// Step 7.
	cust, err := s.finishPlatformMintPaced(ctx, platform, m)
	if err != nil {
		if errors.Is(err, errMintNotWritten) {
			// Refused before anything named it in the bucket: this
			// request's own promise is withdrawn, so a refused create
			// leaves nothing behind and holds no slot.
			if uerr := s.store.unreservePlatformMint(ctx, platform.Sqid, m.MintID); uerr != nil {
				log.Printf("console: platform %s: create customer: withdraw pending create %s: %v", platform.Sqid, m.MintID, uerr)
			} else {
				s.forgetMint(m.MintID)
			}
		}
		s.platformDoorFailed(w, c)
		return
	}
	created, err := s.store.LinkedCustomer(ctx, platform.Sqid, cust.Sqid)
	if err != nil || created == nil {
		log.Printf("console: platform %s: created customer %s but could not read it back: %v", platform.Sqid, cust.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	s.writePlatformCreated(ctx, w, c, *created, true)
}

// platformCreatePlan is the plan a new customer goes on, or the refusal's
// text. Empty means the grant's default. A named plan must be one of the
// grant's. With no plan catalog there is no plan at all: a named one is
// refused, and the customer gets no plan row (decision D8).
func (s *Server) platformCreatePlan(g *PlatformGrant, plan string) (string, string) {
	if s.cfg.PlanCatalog == nil {
		if plan != "" {
			return "", platformCopy["create.no_catalog_plan"]
		}
		return "", ""
	}
	if plan == "" {
		return g.DefaultPlan, ""
	}
	if !slices.Contains(g.Plans, plan) {
		return "", fmt.Sprintf(platformCopy["create.plan"], strings.Join(g.Plans, ", "))
	}
	return plan, ""
}

// writePlatformCreated answers a create: 201 for a new account, 200 for a
// ref already held.
func (s *Server) writePlatformCreated(ctx context.Context, w http.ResponseWriter, c platformCaller, cust LinkedCustomer, created bool) {
	v, err := s.customerView(ctx, cust, time.Now())
	if err != nil {
		log.Printf("console: platform %s: customer %s: %v", c.Platform.Sqid, cust.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, platformCreateReply{Created: created, Customer: v})
}

// errPlatformMintEnded is a pending mint that reached its end state without
// an account: the store dropped it because the customer it would have
// finished was deleted. It holds no capacity and no ref.
var errPlatformMintEnded = errors.New("console: the pending customer create ended without an account")

// errPlatformMintHeld is a pending mint this console refuses to finish
// because the bucket and the console disagree about it: the id the bucket
// would give it is held by another account, or its ref by another live
// customer. The promise stays, holding its slot and ref, until an operator
// repairs the bucket or the database. It fails only requests about itself
// (Task 8 fix round 2): finishPendingMints passes over it, and only a
// create for its ref is refused.
var errPlatformMintHeld = errors.New("console: the pending customer create is held until an operator repairs the bucket")

// errMintNotWritten marks a held refusal made before the mint wrote
// anything to the bucket, so nothing outside the database names the
// promise. Create withdraws its own fresh promise on it.
var errMintNotWritten = errors.New("console: nothing was written for the pending customer create")

// platformMintHeldOtherID is the held line's reason when the manifest
// carrying a mint sits at an id whose row is another account's.
const platformMintHeldOtherID = "is another account in this console, and the manifest carrying this create sits at its id"

// finishPendingMints finishes every pending mint of the platform, oldest
// first. The caller holds s.lockPlatformLifecycle(platform.Sqid). A mint
// that ended without an account (errPlatformMintEnded) is past, and a held
// one (errPlatformMintHeld, its operator line already logged) is passed
// over: one bad record must not stop the platform's other writes (Task 8
// fix round 2). A held one is tried at most once per platformMintHeldRetry
// (finishPlatformMintPaced). Any other failure stops it, and is returned
// (Astra r1-1).
func (s *Server) finishPendingMints(ctx context.Context, platform *Account) error {
	pending, err := s.store.PendingPlatformMints(ctx, platform.Sqid)
	if err != nil {
		return err
	}
	s.pruneMintBackoff(platform.Sqid, pending)
	for _, m := range pending {
		if _, err := s.finishPlatformMintPaced(ctx, platform, m); err != nil &&
			!errors.Is(err, errPlatformMintEnded) && !errors.Is(err, errPlatformMintHeld) {
			return err
		}
	}
	return nil
}

// errMintBackedOff marks an errPlatformMintHeld answered from the backoff,
// without a try: nothing was read or logged, and its caller logs nothing
// either.
var errMintBackedOff = errors.New("console: the held pending customer create was not tried again yet")

// finishPlatformMintPaced is finishPlatformMint for the platform's
// requests, paced for a held promise. Trying one again scans every account
// manifest in the bucket and logs the operator's line, and nothing changes
// until an operator repairs it, so once a mint is found held it is not tried
// again for platformMintHeldRetry: within that window it answers
// errPlatformMintHeld (and errMintBackedOff) at once, touching neither the
// bucket nor the log. The
// promise is untouched, so it still counts against capacity and holds its
// ref, and a create for that ref is still refused. The first request after
// the window tries it again, finishing it if it was repaired. The caller
// holds the platform lifecycle lock.
func (s *Server) finishPlatformMintPaced(ctx context.Context, platform *Account, m PendingMint) (*Account, error) {
	if s.mintBackedOff(m.MintID) {
		return nil, fmt.Errorf("%w (%w): mint %s: found held less than %s ago", errPlatformMintHeld, errMintBackedOff,
			m.MintID, platformMintHeldRetry)
	}
	cust, err := s.finishPlatformMint(ctx, platform, m)
	if errors.Is(err, errPlatformMintHeld) {
		s.backOffMint(platform.Sqid, m.MintID)
	}
	return cust, err
}

// finishPlatformMint finishes one pending mint, or refuses to and leaves it
// pending. The caller holds the platform lifecycle lock.
//
// The mint writes the customer's manifest (MintLinkedAccountIfFree,
// idempotent on the mint id, so the account a first attempt wrote is found
// again rather than minted twice), turns its analytics on, and records it
// (CreateLinkedAccount, which deletes the promise in the same transaction,
// over a row materialization already made if there is one). A finished
// create is audited on both accounts here, so a create finished by a later
// request is audited too.
//
// It finishes only an account that is this mint's: a row at the id must
// carry the mint's id (mint identity), and a live customer holding the ref
// must be this mint's account. Anything else means the bucket and the
// console disagree (a manifest missing from the bucket, or one written
// outside this console), and it refuses up front with errPlatformMintHeld:
// no manifest and no row are written, one line for an operator names the
// mint id, the account id and the reason, and the promise stays, holding
// its slot and ref. Repairing silently is how an identity, a deletion or a
// ref gets lost. A held promise fails only requests about itself:
// finishPendingMints passes over it, and create refuses only a create for
// its ref (fix round 2). A refusal made before the mint wrote anything is
// also errMintNotWritten, on which create withdraws its own fresh promise,
// so a refused create leaves nothing behind. The cases:
//
//   - the id the bucket would give the mint is held by an account in this
//     console (live or deleted, any platform): MintLinkedAccountIfFree asks
//     before it writes and nothing is written;
//   - the ref is held by a live customer that is not this mint's;
//   - a manifest already carrying this mint id sits at an id whose row is
//     another account's: asked before any effect (linkedIDHeldByAnother,
//     so analytics is not turned on for that account), and again in
//     CreateLinkedAccount's transaction (errLinkedIDTaken).
//
// A bucket that cannot be read, or a database or analytics failure, keeps
// the promise too, and the next platform request tries again. The one end
// without an account is this mint's own account deleted before the finish
// (ErrAccountGone): the store has dropped the promise.
func (s *Server) finishPlatformMint(ctx context.Context, platform *Account, m PendingMint) (*Account, error) {
	if s.cfg.Releases == nil {
		return nil, fmt.Errorf("pending customer create %s: no deployment bucket", m.MintID)
	}
	held := func(id int64, written bool, reason string) error {
		// The operator's line, as docs/site/cli.md quotes it (approved copy).
		log.Printf("console: platform %s: pending customer create %s held for account %d: %s; repair the bucket or console",
			platform.Sqid, m.MintID, id, reason)
		err := fmt.Errorf("%w: mint %s, account %d: %s", errPlatformMintHeld, m.MintID, id, reason)
		if !written {
			err = fmt.Errorf("%w (%w)", err, errMintNotWritten)
		}
		return err
	}
	if m.Ref != "" {
		holder, holderMint, ok, err := s.store.refHolder(ctx, platform.Sqid, m.Ref)
		if err != nil {
			log.Printf("console: platform %s: pending customer create %s: ref: %v", platform.Sqid, m.MintID, err)
			return nil, err
		}
		if ok && holderMint != m.MintID {
			return nil, held(holder, false, fmt.Sprintf("holds ref %q and was not made by this create", m.Ref))
		}
	}
	if err := s.platformStep("mint"); err != nil {
		log.Printf("console: platform %s: pending customer create %s (%q): mint: %v", platform.Sqid, m.MintID, m.Name, err)
		return nil, err
	}
	var heldID int64
	id, sqid, _, err := domains.MintLinkedAccountIfFree(ctx, s.cfg.Releases, m.Name, platform.Sqid, m.Ref, m.MintID, m.CreatedAt,
		func(id int64) error {
			taken, err := s.store.accountIDHeld(ctx, id)
			if err != nil {
				return err
			}
			if taken {
				heldID = id
				return errLinkedIDTaken
			}
			return nil
		})
	if errors.Is(err, errLinkedIDTaken) {
		return nil, held(heldID, false, "is in this console with no manifest in the bucket, and the bucket gives its id to this create")
	}
	if err != nil {
		log.Printf("console: platform %s: pending customer create %s (%q): mint: %v", platform.Sqid, m.MintID, m.Name, err)
		return nil, err
	}
	a := NewLinkedAccount{ID: id, Sqid: sqid, Name: m.Name, Platform: platform.Sqid, Ref: m.Ref, MintID: m.MintID,
		Plan: m.Plan, PlanReason: m.PlanReason, By: m.By}
	// A manifest found by its mint id was returned without free being
	// asked: before any effect (analytics, the row), the id must not be
	// another account's (final review, Astra I1). CreateLinkedAccount asks
	// again in its transaction.
	if taken, err := s.store.linkedIDHeldByAnother(ctx, a); err != nil {
		log.Printf("console: platform %s: pending customer create %s: account %d: %v", platform.Sqid, m.MintID, id, err)
		return nil, err
	} else if taken {
		return nil, held(id, true, platformMintHeldOtherID)
	}
	if err := s.startNewAccountAnalytics(ctx, sqid); err != nil {
		log.Printf("console: platform %s: minted customer %s (id %d, pending create %s) into the bucket but "+
			"could not turn analytics on: %v; the next platform request finishes it", platform.Sqid, sqid, id, m.MintID, err)
		return nil, err
	}
	if err := s.platformStep("finish"); err != nil {
		log.Printf("console: platform %s: minted customer %s (id %d, pending create %s) into the bucket but "+
			"could not record it: %v; the next platform request finishes it", platform.Sqid, sqid, id, m.MintID, err)
		return nil, err
	}
	err = s.store.CreateLinkedAccount(ctx, a, m.CreatedAt)
	switch {
	case err == nil:
	case errors.Is(err, ErrAccountGone):
		log.Printf("console: platform %s: pending customer create %s ended: customer %s was deleted before it was finished",
			platform.Sqid, m.MintID, sqid)
		return nil, fmt.Errorf("%w: %w", errPlatformMintEnded, err)
	case errors.Is(err, errLinkedIDTaken):
		return nil, held(id, true, platformMintHeldOtherID)
	case errors.Is(err, ErrPlatformRefTaken):
		return nil, held(id, true, fmt.Sprintf("would take ref %q, which another live customer holds", m.Ref))
	default:
		log.Printf("console: platform %s: minted customer %s (id %d, pending create %s) into the bucket but "+
			"could not record it: %v; the next platform request finishes it", platform.Sqid, sqid, id, m.MintID, err)
		return nil, err
	}
	cust := &Account{ID: id, Sqid: sqid, Name: m.Name, CreatedAt: m.CreatedAt.UTC()}
	s.audit(platform, accountAuditSubject, m.By, auditPlatformCustomerCreate,
		fmt.Sprintf(platformCopy["audit.customer_create"], m.Name, sqid))
	s.audit(cust, accountAuditSubject, m.By, auditPlatformCustomerCreated,
		fmt.Sprintf(platformCopy["audit.customer_created_by"], platform.Sqid))
	return cust, nil
}

// ---- update -------------------------------------------------------------------

// errPlanSetByOperator is a platform's plan change refused because the
// customer's plan row is an operator's (source operator or sponsored):
// a platform cannot change a plan an operator set (decision D11).
var errPlanSetByOperator = errors.New("console: an operator set this account's plan")

type updatePlatformCustomerRequest struct {
	Name   string `json:"name"`
	Plan   string `json:"plan"`
	Reason string `json:"reason"`
}

// handlePlatformCustomerUpdate answers PATCH .../customers/{customer}: a
// new name, a new plan within the grant, or both, and the customer's view.
//
// A refused update writes nothing (Astra r1-4, and ruling B as for create):
// every refusal comes before the platform's pending mints are finished and
// before the update's own first write. In order: authorization
// (platformAuthorize), the write budget (door.rate), the customer (the
// stdlib 404), the body's shape, an empty change (update.empty), the name
// (create.name), the plan (create.plan, or create.no_catalog_plan with no
// catalog), and an operator's plan row (update.operator_plan). Then the
// gate's second half finishes pending mints (a held one is passed over,
// Task 8 ruling C), and the writes run, the plan before the name:
//
//   - the plan change runs through the plan transition, under the lapse lock
//     an operator's assignment also takes (transitionAccountPlan), and its
//     closure re-checks the operator row there. An operator who assigned a
//     plan after the pre-check is caught before anything is written, so the
//     409 leaves the plan, the name and the audit untouched (Task 9 fix
//     round 1);
//   - then the rename, bucket first (renamePlatformCustomer).
//
// A store or bucket failure is 502 update.failed (pre-flight C10); a rename
// failing after the plan changed leaves the plan changed, and a retry
// converges (the same plan is no change). A name or plan the customer
// already has is no change: nothing is written or audited for it. The
// update takes no platform lifecycle lock.
func (s *Server) handlePlatformCustomerUpdate(w http.ResponseWriter, r *http.Request) {
	c, ok := s.platformAuthorize(w, r, "update.failed")
	if !ok {
		return
	}
	if !s.allowWrite(c.P, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, platformCopy["door.rate"])
		return
	}
	lc, cust, ok := s.platformCustomer(w, r, c)
	if !ok {
		return
	}
	var req updatePlatformCustomerRequest
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	if req.Name == "" && req.Plan == "" {
		jsonError(w, http.StatusBadRequest, platformCopy["update.empty"])
		return
	}
	if req.Name != "" && !domains.ValidAccountName(req.Name) {
		jsonError(w, http.StatusBadRequest, platformCopy["create.name"])
		return
	}
	ctx := r.Context()
	replan := false
	if req.Plan != "" {
		if _, refusal := s.platformCreatePlan(c.Grant, req.Plan); refusal != "" {
			jsonError(w, http.StatusBadRequest, refusal)
			return
		}
		row, err := s.store.AccountPlanContext(ctx, cust.ID)
		if err != nil {
			log.Printf("console: platform %s: update customer %s: read plan: %v", c.Platform.Sqid, cust.Sqid, err)
			s.platformDoorFailed(w, c)
			return
		}
		if planSetByOperator(row) {
			jsonError(w, http.StatusConflict, platformCopy["update.operator_plan"])
			return
		}
		replan = !platformPlanIs(row, req.Plan)
	}
	rename := req.Name != "" && req.Name != lc.Name
	if rename && s.cfg.Releases == nil {
		log.Printf("console: platform %s: rename customer %s: no deployment bucket", c.Platform.Sqid, cust.Sqid)
		s.platformDoorFailed(w, c)
		return
	}
	// The gate's second half, now that nothing below refuses up front.
	if !s.platformFinishPending(w, r, c) {
		return
	}

	if replan {
		if s.updateBeforePlan != nil {
			s.updateBeforePlan()
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = fmt.Sprintf("platform %s", c.Platform.Sqid)
		}
		if err := s.applyPlatformPlan(ctx, cust, req.Plan, reason, c.Actor, time.Now()); err != nil {
			s.platformUpdateFailed(w, r, c, cust, "plan", err)
			return
		}
		detail := fmt.Sprintf(platformCopy["audit.customer_plan"], lc.Name, req.Plan)
		s.audit(c.Platform, accountAuditSubject, c.Actor, auditPlatformCustomerPlan, detail)
		s.audit(cust, accountAuditSubject, c.Actor, auditPlatformCustomerPlan, detail)
	}
	if rename {
		if err := s.renamePlatformCustomer(ctx, cust, req.Name); err != nil {
			s.platformUpdateFailed(w, r, c, cust, "rename", err)
			return
		}
		detail := fmt.Sprintf(platformCopy["audit.customer_rename"], lc.Name, req.Name)
		s.audit(c.Platform, accountAuditSubject, c.Actor, auditPlatformCustomerRename, detail)
		s.audit(cust, accountAuditSubject, c.Actor, auditPlatformCustomerRename, detail)
	}

	updated, err := s.store.LinkedCustomer(ctx, c.Platform.Sqid, cust.Sqid)
	if err != nil {
		log.Printf("console: platform %s: updated customer %s but could not read it back: %v", c.Platform.Sqid, cust.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	if updated == nil {
		http.NotFound(w, r) // gone meanwhile, whatever the reason
		return
	}
	v, err := s.customerView(ctx, *updated, time.Now())
	if err != nil {
		log.Printf("console: platform %s: customer %s: %v", c.Platform.Sqid, cust.Sqid, err)
		s.platformDoorFailed(w, c)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// platformUpdateFailed answers a failed rename or plan change: the stdlib
// 404 for a customer deleted meanwhile, 409 update.operator_plan for an
// operator's row the transition found under its lock, else 502
// update.failed.
func (s *Server) platformUpdateFailed(w http.ResponseWriter, r *http.Request, c platformCaller, cust *Account, what string, err error) {
	switch {
	case errors.Is(err, ErrAccountGone):
		http.NotFound(w, r)
	case errors.Is(err, errPlanSetByOperator):
		jsonError(w, http.StatusConflict, platformCopy["update.operator_plan"])
	default:
		log.Printf("console: platform %s: update customer %s: %s: %v", c.Platform.Sqid, cust.Sqid, what, err)
		s.platformDoorFailed(w, c)
	}
}

// renamePlatformCustomer renames the customer in the bucket first, where
// account identity lives, then its row, under the customer's account lock
// so two renames cannot leave the manifest and the row disagreeing. The
// lock is taken with no other held (applocks.go's order).
func (s *Server) renamePlatformCustomer(ctx context.Context, cust *Account, name string) error {
	defer s.lockAccount(cust.Sqid)()
	if err := domains.RenameAccountManifest(ctx, s.cfg.Releases, cust.Sqid, name); err != nil {
		return err
	}
	return s.store.RenameAccount(ctx, cust.ID, name)
}

// planSetByOperator reports whether the plan row is an operator's: set by
// the operator door, or sponsored. A platform never changes one.
func planSetByOperator(row *AccountPlanRow) bool {
	return row != nil && (row.Source == PlanSourceOperator || planRowSponsored(row))
}

// platformPlanIs reports whether the row is already plan, set by the
// platform with no packs: writing it again would change nothing but the
// revision, and drop a throttle the grace pass set.
func platformPlanIs(row *AccountPlanRow, plan string) bool {
	return row != nil && row.Source == PlanSourcePlatform && row.Plan == plan && len(row.Packs) == 0
}

// applyPlatformPlan is a platform's plan change for one of its customers,
// through the transition every plan change shares (transitionAccountPlan),
// so a fall from a paid plan starts a lapse and its grace as an owner's or
// operator's change does. Under the lapse lock it refuses an old row that
// is an operator's (errPlanSetByOperator), writes nothing when the row is
// already this plan from the platform, and otherwise writes the plan with
// source platform (writePlanChange, shared with applyAccountPlan).
func (s *Server) applyPlatformPlan(ctx context.Context, cust *Account, plan, reason, by string, now time.Time) error {
	return s.transitionAccountPlan(ctx, cust, now, func(old *AccountPlanRow) (bool, error) {
		if planSetByOperator(old) {
			return false, errPlanSetByOperator
		}
		if platformPlanIs(old, plan) {
			return false, nil
		}
		return s.writePlanChange(cust, old, plan, nil, PlanSourcePlatform, nil, reason, by, now)
	})
}
