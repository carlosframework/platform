package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/svcrole"
)

// Who may stop an account, a person or an app, and what a moderator
// credential may stop (spec §7). The console enforces these, so an agent
// that has been talked into something still can't get past them.

// ModeratorPolicy is CONSOLE_MODERATOR_POLICY, a private setting: how many
// actions moderator credentials may take in 24 hours, together, and the
// accounts and people they may never act on. Nil is no setting, and then
// they can't act at all.
type ModeratorPolicy struct {
	DailyLimit int      `json:"daily_limit"`
	Protected  []string `json:"protected"` // account ids and addresses
}

// ParseModeratorPolicy reads the setting; "" is nil. Its errors never
// repeat the value, which is private.
func ParseModeratorPolicy(raw string) (*ModeratorPolicy, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var p ModeratorPolicy
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return nil, errors.New("it is not the JSON object expected")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("there is something after the JSON object")
	}
	if p.DailyLimit < 0 {
		return nil, errors.New("daily_limit is negative")
	}
	for _, x := range p.Protected {
		if strings.TrimSpace(x) == "" {
			return nil, errors.New("protected has an empty entry")
		}
	}
	return &p, nil
}

func (p *ModeratorPolicy) protects(x string) bool {
	x = strings.TrimSpace(x)
	return x != "" && slices.ContainsFunc(p.Protected, func(y string) bool { return strings.EqualFold(strings.TrimSpace(y), x) })
}

var (
	errActNoPolicy   = errors.New("no moderator limit is set")
	errActNoEvidence = errors.New("no evidence")
	errActProtected  = errors.New("the target is protected")
)

// admitOperatorAction admits who may act: an owner of the ops account, and a
// moderator credential whose minter still is one. A fleet operator who is
// neither is told so; everyone else gets the bare 404. It answers the
// refusal itself.
func (s *Server) admitOperatorAction(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	p, ok := s.operatorDoorCaller(w, r)
	if !ok || p.Kind == PrincipalService {
		return p, ok
	}
	role, err := s.store.RoleContext(r.Context(), OpsAccountID, p.Address)
	if err != nil {
		operatorReadFailed(w, "actor", err)
		return Principal{}, false
	}
	if role != RoleOwner {
		jsonError(w, http.StatusForbidden, operatorCopy["err.not_owner"])
		return Principal{}, false
	}
	return p, true
}

// operatorDoorCaller is operatorReader that also admits an ops owner
// without the operator bit.
func (s *Server) operatorDoorCaller(w http.ResponseWriter, r *http.Request) (Principal, bool) {
	p, _ := principalFrom(r.Context())
	if p.Kind == PrincipalUser {
		role, err := s.store.RoleContext(r.Context(), OpsAccountID, p.Address)
		if err != nil {
			log.Printf("console: operator door: %v", err)
			http.NotFound(w, r)
			return Principal{}, false
		}
		if role == RoleOwner {
			w.Header().Set("Cache-Control", "no-store")
			return p, true
		}
	}
	return s.operatorReader(w, r)
}

// personMayAct refuses a person only what would lock out the people who run
// the platform: themself, an ops owner, and the ops account.
func (s *Server) personMayAct(ctx context.Context, a OperatorAction) error {
	if a.Kind != actionPerson {
		if a.AccountID == OpsAccountID {
			return errActProtected
		}
		return nil
	}
	if a.Address == a.By {
		return errActProtected
	}
	role, err := s.store.RoleContext(ctx, OpsAccountID, a.Address)
	if err != nil {
		return err
	}
	if role == RoleOwner {
		return errActProtected
	}
	return nil
}

// moderatorMayAct is nil when a moderator credential may do a. A fact that
// can't be read refuses it.
func (s *Server) moderatorMayAct(ctx context.Context, a OperatorAction) error {
	policy := s.cfg.ModeratorPolicy
	if policy == nil || policy.DailyLimit <= 0 {
		return errActNoPolicy
	}
	if strings.TrimSpace(a.Evidence) == "" {
		return errActNoEvidence
	}
	// Asked before anything about the target, so a credential past its limit
	// can't go on learning who is protected. OpenAction counts again.
	if n, err := s.store.agentActions(ctx, s.now()); err != nil {
		return err
	} else if n >= policy.DailyLimit {
		return ErrActionLimit
	}
	if a.Kind != actionPerson {
		acct, err := s.store.AccountByIDContext(ctx, a.AccountID)
		if err != nil {
			return err
		}
		if acct == nil {
			return fmt.Errorf("account %d: not found", a.AccountID)
		}
		return s.moderatorMayTouch(ctx, policy, acct)
	}
	if err := s.moderatorMayTouchPerson(ctx, policy, a.Address); err != nil {
		return err
	}
	accts, err := s.store.AccountsForContext(ctx, a.Address)
	if err != nil {
		return err
	}
	for i := range accts {
		if err := s.moderatorMayTouch(ctx, policy, &accts[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) moderatorMayTouchPerson(ctx context.Context, policy *ModeratorPolicy, address string) error {
	if policy.protects(address) || s.systemOperator(address) {
		return errActProtected
	}
	op, err := s.store.IsOperator(address)
	if err != nil {
		return err
	}
	role, err := s.store.RoleContext(ctx, OpsAccountID, address)
	if err != nil {
		return err
	}
	if op || role != "" {
		return errActProtected
	}
	return nil
}

// moderatorMayTouch is moderatorMayAct's account half: not the ops account,
// a paying or sponsored one, a platform account or its customer, a
// protected one, or one with a member the agent may not act on.
func (s *Server) moderatorMayTouch(ctx context.Context, policy *ModeratorPolicy, acct *Account) error {
	if acct.ID == OpsAccountID || policy.protects(acct.Sqid) {
		return errActProtected
	}
	row, err := s.store.AccountPlanContext(ctx, acct.ID)
	if err != nil {
		return err
	}
	if row != nil {
		if planRowSponsored(row) {
			return errActProtected
		}
		if cat := s.cfg.PlanCatalog; cat != nil {
			// A plan the catalogue no longer has may have been paid for.
			if p, ok := cat.Plans[row.Plan]; !ok || p.Paid {
				return errActProtected
			}
		}
	}
	live, err := s.accountSubscribed(ctx, acct.ID)
	if err != nil {
		return err
	}
	if live {
		return errActProtected
	}
	grant, err := s.store.PlatformGrant(ctx, acct.ID)
	if err != nil {
		return err
	}
	platform, _, err := s.store.AccountPlatform(ctx, acct.ID)
	if err != nil {
		return err
	}
	if platform != "" || (grant != nil && grant.State == PlatformGrantActive) {
		return errActProtected
	}
	members, err := s.store.Members(acct.ID)
	if err != nil {
		return err
	}
	for _, m := range members {
		if err := s.moderatorMayTouchPerson(ctx, policy, m.Name); err != nil {
			return err
		}
	}
	return nil
}

// accountSubscribed is whether the account pays for something: its plan or
// its boxes are live as the console last read them, or an open billing
// problem names a subscription, which may be one it pays for and the console
// didn't recognise.
func (s *Server) accountSubscribed(ctx context.Context, accountID int64) (bool, error) {
	b, err := s.store.BillingAccount(accountID)
	if err != nil {
		return false, err
	}
	if b != nil && b.Subscription != "" && (b.Live || b.Collecting || liveState(b.State)) {
		return true, nil
	}
	box, err := s.store.BoxBilling(ctx, accountID)
	if err != nil || (box != nil && box.Live) {
		return err == nil, err
	}
	return s.store.OpenSubscriptionProblem(ctx, accountID)
}

// moderatorCredential is the credential a service principal acts with.
func moderatorCredential(p Principal) string {
	if p.Kind == PrincipalService && p.Role == svcrole.Moderator {
		return p.CredentialID
	}
	return ""
}
