package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The operator doors that act (spec §5): suspend an account or a person,
// take one app down, restore any of them, and list what was done. Each
// answers as soon as the action is recorded; the console then puts it in
// force, and GET .../actions/{id} says how far it has got.

const (
	actionReasonMax   = 500
	actionEvidenceMax = 4000
	actionsPageSize   = 50
	actionRunTimeout  = 5 * time.Minute
)

type operatorActionView struct {
	ID       int64      `json:"id"`
	Kind     string     `json:"kind"`
	Account  string     `json:"account,omitempty"`
	At       time.Time  `json:"at"`
	ByAgent  bool       `json:"by_agent"`
	Undone   *time.Time `json:"undone,omitempty"`
	Notice   string     `json:"notice"`    // the owner's email: held, queued, sent, dropped, failed or ""
	OpsEmail string     `json:"ops_email"` // the ops owners', when an agent acted
	// Parts is apps, email, push and storage: done or failed, and absent
	// before the first try. A person has none.
	Parts     map[string]string `json:"parts,omitempty"`
	Untrusted struct {
		Address      string `json:"address,omitempty"`
		App          string `json:"app,omitempty"`
		Reason       string `json:"reason"`
		Evidence     string `json:"evidence,omitempty"`
		By           string `json:"by"`
		UndoneBy     string `json:"undone_by,omitempty"`
		UndoneReason string `json:"undone_reason,omitempty"`
	} `json:"untrusted"`
}

// operatorActionDetail is one action with what only a look at it can say.
type operatorActionDetail struct {
	operatorActionView
	Hosts        []confirmedHost   `json:"hosts"`
	HostsMore    int               `json:"hosts_more,omitempty"`
	Elsewhere    []actionElsewhere `json:"elsewhere"`
	Subscription bool              `json:"subscription"`
	// Only and Credentials are a suspended person's: the accounts nobody
	// else is in, which are not stopped, and the credentials they made for
	// other accounts, which go on working.
	Only        []string           `json:"only,omitempty"`
	Credentials []actionCredential `json:"credentials,omitempty"`
}

type actionCredential struct {
	Account   string       `json:"account"`
	Untrusted operatorName `json:"untrusted"`
}

type operatorActionsAnswer struct {
	Actions []operatorActionView `json:"actions"`
	Next    string               `json:"next,omitempty"`
}

func actionView(a OperatorAction, mail []actionMail) operatorActionView {
	v := operatorActionView{ID: a.ID, Kind: a.Kind, Account: a.Account, At: a.At, ByAgent: a.Credential != "",
		Undone: opTime(a.UndoneAt), Notice: mailState(mail, opMailOwner), OpsEmail: mailState(mail, opMailOps), Parts: a.Parts}
	u := &v.Untrusted
	u.Address, u.App, u.Reason, u.Evidence, u.By = a.Address, a.App, a.Reason, a.Evidence, a.By
	u.UndoneBy, u.UndoneReason = a.UndoneBy, a.UndoneReason
	return v
}

func operatorSays(w http.ResponseWriter, status int, code string) {
	jsonErrorCode(w, status, code, operatorCopy["err."+code])
}

// handleAPIOperatorSuspendAccount is POST .../accounts/{account}/suspend.
func (s *Server) handleAPIOperatorSuspendAccount(w http.ResponseWriter, r *http.Request) {
	s.operatorStop(w, r, func() (*OperatorAction, string, error) {
		acct, err := s.store.AccountBySqid(r.PathValue("account"))
		if err != nil || acct == nil {
			return nil, "account", err
		}
		return &OperatorAction{Kind: actionAccount, AccountID: acct.ID, Account: acct.Sqid}, "", nil
	})
}

// handleAPIOperatorTakedown is POST .../accounts/{account}/apps/{app}/takedown.
func (s *Server) handleAPIOperatorTakedown(w http.ResponseWriter, r *http.Request) {
	s.operatorStop(w, r, func() (*OperatorAction, string, error) {
		acct, err := s.store.AccountBySqid(r.PathValue("account"))
		if err != nil || acct == nil {
			return nil, "account", err
		}
		app := r.PathValue("app")
		if ok, err := s.store.HasAppIn(acct.ID, app); err != nil || !ok {
			return nil, "app", err
		}
		return &OperatorAction{Kind: actionApp, AccountID: acct.ID, Account: acct.Sqid, App: app}, "", nil
	})
}

// handleAPIOperatorSuspendPerson is POST .../people/{address}/suspend.
func (s *Server) handleAPIOperatorSuspendPerson(w http.ResponseWriter, r *http.Request) {
	s.operatorStop(w, r, func() (*OperatorAction, string, error) {
		p, err := s.operatorPersonNamed(r.Context(), r.PathValue("address"))
		if err != nil || p == nil {
			return nil, "person", err
		}
		return &OperatorAction{Kind: actionPerson, Address: p.Address}, "", nil
	})
}

// operatorStop is the three doors above. find names the target, or the
// refusal for one that isn't there.
func (s *Server) operatorStop(w http.ResponseWriter, r *http.Request, find func() (*OperatorAction, string, error)) {
	p, ok := s.admitOperatorAction(w, r)
	if !ok {
		return
	}
	a, missing, err := find()
	if err != nil {
		operatorReadFailed(w, "action's target", err)
		return
	}
	if a == nil {
		operatorSays(w, http.StatusNotFound, missing)
		return
	}
	var req struct {
		Reason     string `json:"reason"`
		Evidence   string `json:"evidence"`
		HoldNotice bool   `json:"hold_notice"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	a.Reason, a.Evidence = strings.TrimSpace(req.Reason), strings.TrimSpace(req.Evidence)
	a.By, a.Credential = p.Address, moderatorCredential(p)
	switch {
	case a.Reason == "":
		operatorSays(w, http.StatusBadRequest, "reason")
		return
	case utf8.RuneCountInString(a.Reason) > actionReasonMax || utf8.RuneCountInString(a.Evidence) > actionEvidenceMax:
		operatorSays(w, http.StatusBadRequest, "too_long")
		return
	case a.Kind != actionPerson && (s.cfg.PlanCatalog == nil || s.cfg.Releases == nil):
		// Boxes learn what is off from the limits records plans publish.
		operatorSays(w, http.StatusConflict, "no_plans")
		return
	}
	limit := 0
	if p.Kind == PrincipalService {
		err = s.moderatorMayAct(r.Context(), *a)
		if policy := s.cfg.ModeratorPolicy; policy != nil {
			limit = policy.DailyLimit
		}
	} else {
		err = s.personMayAct(r.Context(), *a)
	}
	switch {
	case errors.Is(err, errActNoPolicy):
		operatorSays(w, http.StatusForbidden, "no_limit")
		return
	case errors.Is(err, errActNoEvidence):
		operatorSays(w, http.StatusBadRequest, "evidence")
		return
	case errors.Is(err, errActProtected):
		operatorSays(w, http.StatusForbidden, "protected")
		return
	case errors.Is(err, ErrActionLimit):
		operatorSays(w, http.StatusTooManyRequests, "limit")
		return
	case err != nil:
		operatorReadFailed(w, "action's limits", err)
		return
	}
	mail, err := s.actionMailRows(r.Context(), *a, req.HoldNotice)
	if errors.Is(err, errNoOpsEmail) {
		operatorSays(w, http.StatusConflict, "no_ops_email")
		return
	}
	if err != nil {
		operatorReadFailed(w, "action's emails", err)
		return
	}
	id, err := s.store.OpenAction(r.Context(), *a, mail, limit, s.now())
	var open *ActionOpenError
	switch {
	case errors.As(err, &open):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "open", "id": open.ID,
			"error": strings.ReplaceAll(operatorCopy["err.open"], "{id}", strconv.FormatInt(open.ID, 10))})
		return
	case errors.Is(err, ErrActionLimit):
		operatorSays(w, http.StatusTooManyRequests, "limit")
		return
	case err != nil:
		operatorReadFailed(w, "action", err)
		return
	}
	a.ID = id
	s.auditOperatorAction(p, *a, "")
	s.runOperatorAction(r.Context(), *a)
	s.answerAction(w, r, http.StatusAccepted, id)
}

// handleAPIOperatorRestore is POST .../actions/{id}/restore.
func (s *Server) handleAPIOperatorRestore(w http.ResponseWriter, r *http.Request) {
	p, ok := s.admitOperatorAction(w, r)
	if !ok {
		return
	}
	a, ok := s.namedAction(w, r)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	reason := strings.TrimSpace(req.Reason)
	switch {
	case p.Kind == PrincipalService && (a.Credential == "" || a.Credential != moderatorCredential(p)):
		operatorSays(w, http.StatusForbidden, "not_yours")
		return
	case reason == "":
		operatorSays(w, http.StatusBadRequest, "reason")
		return
	case utf8.RuneCountInString(reason) > actionReasonMax:
		operatorSays(w, http.StatusBadRequest, "too_long")
		return
	}
	err := s.store.UndoAction(r.Context(), a.ID, p.Address, reason, s.now())
	if errors.Is(err, ErrActionUndone) {
		operatorSays(w, http.StatusConflict, "undone")
		return
	}
	if err != nil {
		operatorReadFailed(w, "restore", err)
		return
	}
	a.UndoneAt = s.now()
	s.auditOperatorAction(p, *a, reason)
	s.runOperatorAction(r.Context(), *a)
	s.answerAction(w, r, http.StatusAccepted, a.ID)
}

// handleAPIOperatorNotice is POST .../actions/{id}/notice: a person sends
// or drops the owner's email that was held. No credential reaches it.
func (s *Server) handleAPIOperatorNotice(w http.ResponseWriter, r *http.Request) {
	p, ok := s.admitOperatorAction(w, r)
	if !ok {
		return
	}
	if p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return
	}
	a, ok := s.namedAction(w, r)
	if !ok {
		return
	}
	var req struct {
		Do string `json:"do"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	state := map[string]string{"send": opMailQueued, "drop": opMailDropped}[req.Do]
	if state == "" {
		operatorSays(w, http.StatusBadRequest, "notice_do")
		return
	}
	if state == opMailQueued && !a.UndoneAt.IsZero() {
		operatorSays(w, http.StatusConflict, "undone")
		return
	}
	changed, err := s.store.decideNotice(r.Context(), a.ID, state, s.now())
	if err != nil {
		operatorReadFailed(w, "notice", err)
		return
	}
	if !changed {
		operatorSays(w, http.StatusConflict, "no_notice")
		return
	}
	if state == opMailQueued {
		s.inBackground(r.Context(), func(ctx context.Context) { s.operatorMailPass(ctx) })
	}
	s.answerAction(w, r, http.StatusAccepted, a.ID)
}

// handleAPIOperatorActions is GET .../actions, newest first.
func (s *Server) handleAPIOperatorActions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.operatorDoorCaller(w, r); !ok {
		return
	}
	q := r.URL.Query()
	after, ok := opWholeNumber(q.Get("after"))
	if !ok {
		operatorSays(w, http.StatusBadRequest, "after")
		return
	}
	acts, more, err := s.store.OperatorActionsPage(r.Context(), q.Get("open") == "1", after, actionsPageSize)
	if err != nil {
		operatorReadFailed(w, "actions", err)
		return
	}
	v := operatorActionsAnswer{Actions: []operatorActionView{}}
	for _, a := range acts {
		mail, err := s.store.actionMailWhere(r.Context(), `action_id = ?`, a.ID)
		if err != nil {
			operatorReadFailed(w, "actions' emails", err)
			return
		}
		v.Actions = append(v.Actions, actionView(a, mail))
	}
	if more {
		v.Next = strconv.FormatInt(acts[len(acts)-1].ID, 10)
	}
	writeJSON(w, http.StatusOK, v)
}

// handleAPIOperatorAction is GET .../actions/{id}. It asks each platform
// address what it answers now.
func (s *Server) handleAPIOperatorAction(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.operatorDoorCaller(w, r); !ok {
		return
	}
	a, ok := s.namedAction(w, r)
	if !ok {
		return
	}
	mail, err := s.store.actionMailWhere(r.Context(), `action_id = ?`, a.ID)
	if err != nil {
		operatorReadFailed(w, "action's emails", err)
		return
	}
	v := operatorActionDetail{operatorActionView: actionView(*a, mail)}
	if a.Kind == actionPerson {
		only, creds, err := s.store.SuspendedPersonReach(r.Context(), a.Address, s.now())
		if err != nil {
			operatorReadFailed(w, "person's reach", err)
			return
		}
		for _, x := range only {
			v.Only = append(v.Only, x.Sqid)
		}
		for _, c := range creds {
			acct, err := s.store.AccountByIDContext(r.Context(), c.AccountID)
			if err != nil {
				operatorReadFailed(w, "person's credentials", err)
				return
			}
			if acct != nil {
				v.Credentials = append(v.Credentials, actionCredential{Account: acct.Sqid, Untrusted: operatorName{c.Name}})
			}
		}
	} else {
		if v.Subscription, err = s.accountSubscribed(r.Context(), a.AccountID); err != nil {
			operatorReadFailed(w, "subscription", err)
			return
		}
	}
	routes, err := s.actionRoutes(r.Context(), *a)
	if err != nil {
		operatorReadFailed(w, "action's hosts", err)
		return
	}
	v.Elsewhere = s.actionElsewhere(r.Context(), routes)
	staysOff, err := s.staysOff(r.Context(), *a)
	if err != nil {
		operatorReadFailed(w, "account's hosts", err)
		return
	}
	v.Hosts, v.HostsMore = s.confirmHosts(r.Context(), routes, staysOff)
	writeJSON(w, http.StatusOK, v)
}

// namedAction is the path's action, answering the 404 itself.
func (s *Server) namedAction(w http.ResponseWriter, r *http.Request) (*OperatorAction, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		operatorSays(w, http.StatusNotFound, "action")
		return nil, false
	}
	a, err := s.store.OperatorActionByID(r.Context(), id)
	if err != nil {
		operatorReadFailed(w, "action", err)
		return nil, false
	}
	if a == nil {
		operatorSays(w, http.StatusNotFound, "action")
		return nil, false
	}
	return a, true
}

func (s *Server) answerAction(w http.ResponseWriter, r *http.Request, status int, id int64) {
	a, err := s.store.OperatorActionByID(r.Context(), id)
	if err == nil && a == nil {
		err = sql.ErrNoRows
	}
	var mail []actionMail
	if err == nil {
		mail, err = s.store.actionMailWhere(r.Context(), `action_id = ?`, id)
	}
	if err != nil {
		operatorReadFailed(w, "action", err)
		return
	}
	writeJSON(w, status, actionView(*a, mail))
}

// OperatorActionsPage is actions newest first, those before the id after
// (0 is the start), open ones alone when open is set.
func (s *Store) OperatorActionsPage(ctx context.Context, open bool, after int64, n int) (acts []OperatorAction, more bool, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+operatorActionColumns+` FROM operator_actions
 WHERE (? = 0 OR id < ?) AND (NOT ? OR undone_at = 0) ORDER BY id DESC LIMIT ?`, after, after, open, n+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanOperatorAction(rows)
		if err != nil {
			return nil, false, err
		}
		acts = append(acts, *a)
	}
	if len(acts) > n {
		acts, more = acts[:n], true
	}
	return acts, more, rows.Err()
}

// runOperatorAction puts a, or its restore, in force and sends its emails,
// after the door has answered. The minute pass finishes whatever this
// doesn't.
func (s *Server) runOperatorAction(ctx context.Context, a OperatorAction) {
	s.inBackground(ctx, func(ctx context.Context) {
		if a.Kind != actionPerson {
			acct, err := s.store.AccountByIDContext(ctx, a.AccountID)
			if err == nil && acct != nil {
				err = s.convergeActions(ctx, acct, s.now())
			}
			if err != nil {
				log.Printf("console: operator action %d: %v; trying again within a minute", a.ID, err)
			}
		}
		s.operatorMailPass(ctx)
	})
}

func (s *Server) inBackground(ctx context.Context, do func(context.Context)) {
	ctx = context.WithoutCancel(ctx)
	s.actionRuns.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, actionRunTimeout)
		defer cancel()
		_ = runRecovered(ctx, "operator action", func(ctx context.Context) error { do(ctx); return nil })
	})
}

// auditOperatorAction writes the operators' row, with the reason and the
// evidence, and the account's own, which says only that the platform did
// it. restored is why it was undone, "" when it is being taken.
func (s *Server) auditOperatorAction(p Principal, a OperatorAction, restored string) {
	ops := Activity{Action: auditOperatorStopped, TargetType: a.Kind, Target: a.target(),
		Detail: fmt.Sprintf("Action %d. %s", a.ID, a.Reason)}
	if a.Evidence != "" {
		ops.Detail += "\n" + a.Evidence
	}
	own := Activity{Action: auditPlatformStopped, Detail: operatorCopy["history.stopped."+a.Kind]}
	if !a.UndoneAt.IsZero() {
		ops.Action, ops.Detail = auditOperatorRestored, fmt.Sprintf("Action %d. %s", a.ID, restored)
		own = Activity{Action: auditPlatformRestored, Detail: operatorCopy["history.restored."+a.Kind]}
	}
	who := p.Address
	if p.Kind == PrincipalService {
		if acct, err := s.store.AccountByID(OpsAccountID); err == nil && acct != nil {
			who = auditActor(p, acct)
		}
	}
	s.auditAccount(OpsAccountID, who, ops)
	if a.Kind == actionPerson {
		return
	}
	if err := s.store.RecordActivity(a.AccountID, a.App, "platform", own, time.Now()); err != nil {
		log.Printf("console: operator action %d: the account's history: %v", a.ID, err)
	}
}
