package console

// The instance-sender doors (instance senders design §5, decision 12): an
// app's backend, holding a `mail` service credential, gives one instance
// of the app its own email sender and exact addresses. Every door is
// Allow(svcrole.Mail) (Admin reaches them through the union). Per-instance
// mode is Admin's own door. All mutations go through internal/mail, which
// serializes them per app (applock.go) and decides every refusal before
// its first write.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
)

// instanceSenderTimeout bounds one door's store work.
const instanceSenderTimeout = 30 * time.Second

// apiInstanceSenderReply is one instance sender, as the doors and the
// status reply's sender entries show it.
type apiInstanceSenderReply struct {
	Host      string          `json:"host"`
	ID        string          `json:"id"`
	Addresses []string        `json:"addresses"`
	Pending   []string        `json:"pending,omitempty"`
	Removing  *time.Time      `json:"removing,omitempty"`
	State     string          `json:"state"`
	Pause     *mailwire.Pause `json:"pause,omitempty"`
	DailyCap  int             `json:"daily_cap"`
	Counts    map[string]int  `json:"counts"`
	// Notice is who was emailed about a raised cap (the operator door only).
	Notice *limitNoticeResult `json:"notice,omitempty"`
}

// The instance-sender states (CLI renders them).
const (
	instanceStateSending  = "sending"
	instanceStatePaused   = "paused"
	instanceStateHeld     = "held"
	instanceStateRemoving = "removing"
)

// instanceSenderState is one sender's state: removing, its own pause, the
// app sender's hold over every instance, or sending.
func instanceSenderState(sn, appSender *mail.Sender) (string, *mailwire.Pause) {
	if sn.Removing != nil {
		return instanceStateRemoving, nil
	}
	if pz := mail.EffectivePause(sn); pz != nil {
		return instanceStatePaused, pz
	}
	if appSender != nil && appSender.InstancesPause != nil {
		return instanceStateHeld, appSender.InstancesPause
	}
	return instanceStateSending, nil
}

// instanceSenderReply builds the reply for one sender, with today's counts.
func (s *Server) instanceSenderReply(ctx context.Context, acct, app string, sn, appSender *mail.Sender, now time.Time) (apiInstanceSenderReply, error) {
	c, err := s.store.MailCounts(ctx, acct, app, sn.ID, now.UTC().Format("2006-01-02"))
	if err != nil {
		return apiInstanceSenderReply{}, err
	}
	state, pz := instanceSenderState(sn, appSender)
	out := apiInstanceSenderReply{
		Host: sn.Host, ID: sn.ID, Addresses: []string{}, Removing: sn.Removing, State: state, Pause: pz,
		DailyCap: mailCapFor(sn.Grant),
		Counts: map[string]int{"sends": int(c.Sends), "bounces": int(c.Bounces), "complaints": int(c.Complaints),
			"rejects": int(c.Rejects), "deliveries": int(c.Deliveries)},
	}
	if sn.Grant != nil {
		out.Addresses = append(out.Addresses, sn.Grant.Addresses...)
	}
	out.Pending = append(slices.Clone(sn.Reserving), sn.Releasing...)
	return out, nil
}

// mailDoorGates is the instance-sender doors' shared front: the principal
// and app (apiAccountApp's resolution, including a service credential's
// app binding), the write budget of the principal's kind, and the mail
// backend. read skips the budget.
func (s *Server) mailDoorGates(w http.ResponseWriter, r *http.Request, write bool) (*Account, string, bool) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return nil, "", false
	}
	if write {
		p, _ := principalFrom(r.Context())
		if !s.allowWrite(p, time.Now()) {
			jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
			return nil, "", false
		}
	}
	if !s.mailAvailable(w) {
		return nil, "", false
	}
	return acct, app, true
}

// instanceSenderHost validates {host} by shape (never by today's manifest, so
// status and removal outlive it, as instance delete does).
func instanceSenderHost(w http.ResponseWriter, r *http.Request) (string, bool) {
	host := r.PathValue("host")
	if !provision.ValidHostShape(host) {
		jsonError(w, http.StatusBadRequest, mailInstanceCopy.InvalidHost)
		return "", false
	}
	return host, true
}

// writeInstanceSenderError maps internal/mail's refusals to answers.
func (s *Server) writeInstanceSenderError(w http.ResponseWriter, app, host string, err error) {
	var inUse *mail.AddressesInUseError
	switch {
	case errors.Is(err, mailwire.ErrAddressSyntax):
		jsonError(w, http.StatusBadRequest, fmt.Sprintf(mailInstanceCopy.AddressSyntax, addressOf(err)))
	case errors.Is(err, mailwire.ErrAddressNotASCII):
		jsonError(w, http.StatusBadRequest, fmt.Sprintf(mailInstanceCopy.AddressNotASCII, addressOf(err)))
	case errors.Is(err, mailwire.ErrAddressTooLong):
		jsonError(w, http.StatusBadRequest, fmt.Sprintf(mailInstanceCopy.AddressTooLong, addressOf(err)))
	case errors.Is(err, mailwire.ErrAddressDomain):
		jsonError(w, http.StatusBadRequest, fmt.Sprintf(mailInstanceCopy.AddressDomain, addressOf(err)))
	case errors.Is(err, mail.ErrInvalidHost):
		jsonError(w, http.StatusBadRequest, mailInstanceCopy.InvalidHost)
	case errors.Is(err, mail.ErrAddressTaken):
		jsonError(w, http.StatusConflict, mailInstanceCopy.AddressTaken)
	case errors.Is(err, mail.ErrAddressDomainShared):
		jsonError(w, http.StatusConflict, fmt.Sprintf(mailInstanceCopy.DomainShared, refusalDomainOf(err)))
	case errors.Is(err, mail.ErrAddressDomainNotApp):
		d := refusalDomainOf(err)
		jsonError(w, http.StatusConflict, fmt.Sprintf(mailInstanceCopy.DomainNotApp, d, app, d))
	case errors.Is(err, mail.ErrTooManyAddresses):
		jsonError(w, http.StatusConflict, mailInstanceCopy.TooMany)
	case errors.Is(err, mail.ErrSenderRemoving):
		jsonError(w, http.StatusConflict, mailInstanceCopy.SenderRemoving)
	case errors.Is(err, mail.ErrAddressPending):
		jsonError(w, http.StatusConflict, mailInstanceCopy.AddressPending)
	case errors.Is(err, mail.ErrSubmissionOff):
		jsonError(w, http.StatusConflict, fmt.Sprintf(mailInstanceCopy.SubmissionOff, app))
	case errors.Is(err, mail.ErrInstanceSendersExist):
		jsonError(w, http.StatusConflict, mailInstanceCopy.InstanceSendersExist)
	case errors.Is(err, mail.ErrAppUserNotReaped):
		jsonError(w, http.StatusConflict, mailInstanceCopy.AppUserNotReaped)
	case errors.As(err, &inUse):
		jsonError(w, http.StatusConflict, domainInUseMessage(inUse))
	case errors.Is(err, mail.ErrSenderInventory):
		jsonError(w, http.StatusBadGateway, mailInstanceCopy.SenderInventory)
	case errors.Is(err, mail.ErrNoSuchSender), errors.Is(err, mail.ErrNotProvisioned):
		http.Error(w, "404 page not found", http.StatusNotFound)
	default:
		if mail.IsAddressConcurrent(err) {
			jsonError(w, http.StatusConflict, mailInstanceCopy.AddressConcurrent)
			return
		}
		log.Printf("console: instance sender %s/%s: %v", app, host, err)
		jsonError(w, http.StatusBadGateway, mailInstanceCopy.WriteFailed)
	}
}

// domainInUseMessage names the count, or the pin when nothing is counted.
func domainInUseMessage(e *mail.AddressesInUseError) string {
	if e.Count <= 0 {
		return fmt.Sprintf(mailInstanceCopy.DomainHeld, e.Domain)
	}
	return fmt.Sprintf(mailInstanceCopy.DomainInUse, e.Count, e.Domain)
}

// addressOf and domainOf read the subject internal/mail puts first in its
// wrapped refusals ("<subject>: <reason>"), for the message.
func addressOf(err error) string { return mail.RefusalSubject(err) }
func refusalDomainOf(err error) string {
	sub := mail.RefusalSubject(err)
	if at := lastAt(sub); at >= 0 {
		return sub[at+1:]
	}
	return sub
}

func lastAt(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '@' {
			return i
		}
	}
	return -1
}

// handleAPIInstanceSenderCreate answers POST .../instances/{host}/email
// {"addresses": [...]}: create (or return) the instance's sender.
func (s *Server) handleAPIInstanceSenderCreate(w http.ResponseWriter, r *http.Request) {
	acct, app, ok := s.mailDoorGates(w, r, true)
	if !ok {
		return
	}
	host, ok := instanceSenderHost(w, r)
	if !ok {
		return
	}
	var req struct {
		Addresses []string `json:"addresses"`
	}
	if !readJSONAllowEmpty(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceSenderTimeout)
	defer cancel()
	// The record check runs under the app lock that instance delete also
	// holds, so a sender is never created for an instance being retired.
	exists := func(ctx context.Context) (bool, error) {
		// The judged read (lifetimes_read.go): a stale or tombstoned
		// record reads as absent, like a retired instance.
		rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return rec != nil, err
	}
	p, _ := principalFrom(r.Context())
	sn, err := mail.CreateInstanceSenderIf(ctx, s.claimMailStore(), acct.Sqid, app, host, req.Addresses, principalKey(p), time.Now(), exists)
	if errors.Is(err, mail.ErrNoInstance) {
		jsonError(w, http.StatusNotFound, fmt.Sprintf(mailInstanceCopy.NoInstance, host))
		return
	}
	if err != nil {
		s.writeInstanceSenderError(w, app, host, err)
		return
	}
	sn = s.startOnPlanCap(ctx, acct, app, sn)
	s.answerInstanceSender(ctx, w, acct.Sqid, app, sn)
}

// planCapReplyReserve is the time startOnPlanCap leaves of the request's own
// to answer the create that already succeeded.
const planCapReplyReserve = instanceSenderTimeout / 3

// startOnPlanCap puts a new instance sender on the plan's daily cap at once.
// A failure leaves it on the default until the hourly pass
// (convergeSenderCap), so it is logged and the create still stands; the
// sender returned names the cap in force either way. With host claims on
// the hourly pass does it all: a claim's release can outlast the time this
// request has left.
func (s *Server) startOnPlanCap(ctx context.Context, acct *Account, app string, sn *mail.Sender) *mail.Sender {
	if _, claims := s.claimMailStore().(mail.ClaimMailStore); claims {
		return sn
	}
	if by, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, by.Add(-planCapReplyReserve))
		defer cancel()
	}
	wrote, err := 0, ctx.Err()
	if err == nil {
		wrote, err = s.settlePlanCap(ctx, acct, app, sn.ID)
	}
	if err != nil {
		log.Printf("console: instance sender %s/%s: plan cap: %v", app, sn.Host, err)
	}
	// Read again: the hourly pass may have set the cap first.
	if fresh, _, err := mail.GetSender(ctx, s.cfg.Releases, acct.Sqid, app, sn.ID); err == nil && fresh != nil {
		return fresh
	}
	if wrote == 0 || sn.Grant == nil {
		return sn
	}
	set, grant := *sn, *sn.Grant
	grant.DailyCap, grant.Source = wrote, mail.GrantSourcePlan
	set.Grant = &grant
	return &set
}

func (s *Server) answerInstanceSender(ctx context.Context, w http.ResponseWriter, acct, app string, sn *mail.Sender) {
	s.answerInstanceSenderNotice(ctx, w, acct, app, sn, noNotice)
}

// answerInstanceSenderNotice is answerInstanceSender with who was emailed.
// notice runs once the answer is in hand, so slow mail never costs the
// status its deadline.
func (s *Server) answerInstanceSenderNotice(ctx context.Context, w http.ResponseWriter, acct, app string, sn *mail.Sender, notice func() *limitNoticeResult) {
	// The app sender carries the hold over every instance: without it the
	// state cannot be known, and "sending" must never stand in for unknown.
	appSender, _, err := mail.GetSender(ctx, s.cfg.Releases, acct, app, mail.SenderAppID)
	if err != nil {
		log.Printf("console: instance sender %s/%s: app sender: %v", app, sn.Host, err)
		notice()
		jsonError(w, http.StatusBadGateway, mailInstanceCopy.SenderInventory)
		return
	}
	out, err := s.instanceSenderReply(ctx, acct, app, sn, appSender, time.Now())
	out.Notice = notice()
	if err != nil {
		log.Printf("console: instance sender %s/%s: counts: %v", app, sn.Host, err)
		jsonError(w, http.StatusBadGateway, mailInstanceCopy.WriteFailed)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAPIInstanceSenderStatus answers GET .../instances/{host}/email.
func (s *Server) handleAPIInstanceSenderStatus(w http.ResponseWriter, r *http.Request) {
	acct, app, ok := s.mailDoorGates(w, r, false)
	if !ok {
		return
	}
	host, ok := instanceSenderHost(w, r)
	if !ok {
		return
	}
	id, err := mail.InstanceSenderID(host)
	if err != nil {
		jsonError(w, http.StatusBadRequest, mailInstanceCopy.InvalidHost)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceSenderTimeout)
	defer cancel()
	sn, _, err := mail.GetSender(ctx, s.cfg.Releases, acct.Sqid, app, id)
	if err != nil {
		s.writeInstanceSenderError(w, app, host, err)
		return
	}
	if sn == nil || sn.Scope != mail.ScopeInstance {
		http.NotFound(w, r)
		return
	}
	s.answerInstanceSender(ctx, w, acct.Sqid, app, sn)
}

// handleAPIInstanceSenderRemove answers DELETE .../instances/{host}/email.
func (s *Server) handleAPIInstanceSenderRemove(w http.ResponseWriter, r *http.Request) {
	acct, app, ok := s.mailDoorGates(w, r, true)
	if !ok {
		return
	}
	host, ok := instanceSenderHost(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceSenderTimeout)
	defer cancel()
	if err := mail.RemoveInstanceSender(ctx, s.claimMailStore(), acct.Sqid, app, host, time.Now()); err != nil {
		s.writeInstanceSenderError(w, app, host, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"host": host, "removed": true})
}

// handleAPIInstanceAddressGrant answers PUT
// .../instances/{host}/email/addresses/{address}.
func (s *Server) handleAPIInstanceAddressGrant(w http.ResponseWriter, r *http.Request) {
	s.instanceAddressChange(w, r, true)
}

// handleAPIInstanceAddressRevoke answers DELETE
// .../instances/{host}/email/addresses/{address}.
func (s *Server) handleAPIInstanceAddressRevoke(w http.ResponseWriter, r *http.Request) {
	s.instanceAddressChange(w, r, false)
}

func (s *Server) instanceAddressChange(w http.ResponseWriter, r *http.Request, grant bool) {
	acct, app, ok := s.mailDoorGates(w, r, true)
	if !ok {
		return
	}
	host, ok := instanceSenderHost(w, r)
	if !ok {
		return
	}
	// Canonicalised before anything else reads it (decision 6).
	address, err := mailwire.CanonicalAddress(r.PathValue("address"))
	if err != nil {
		s.writeInstanceSenderError(w, app, host, fmt.Errorf("%s: %w", r.PathValue("address"), err))
		return
	}
	id, err := mail.InstanceSenderID(host)
	if err != nil {
		jsonError(w, http.StatusBadRequest, mailInstanceCopy.InvalidHost)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceSenderTimeout)
	defer cancel()
	var sn *mail.Sender
	if grant {
		sn, err = mail.GrantAddress(ctx, s.claimMailStore(), acct.Sqid, app, id, address, time.Now())
	} else {
		sn, err = mail.RevokeAddress(ctx, s.claimMailStore(), acct.Sqid, app, id, address, time.Now())
	}
	if err != nil {
		s.writeInstanceSenderError(w, app, host, err)
		return
	}
	if sn == nil {
		http.NotFound(w, r)
		return
	}
	s.answerInstanceSender(ctx, w, acct.Sqid, app, sn)
}

// handleAPIEmailPerInstance answers POST .../email/per-instance {"on":
// bool}: Admin only (decision 2).
func (s *Server) handleAPIEmailPerInstance(w http.ResponseWriter, r *http.Request) {
	acct, app, ok := s.mailDoorGates(w, r, true)
	if !ok {
		return
	}
	var req struct {
		On *bool `json:"on"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.On == nil {
		jsonError(w, http.StatusBadRequest, submissionCopy.SayOnOrOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceSenderTimeout)
	defer cancel()
	p, _ := principalFrom(r.Context())
	sn, err := mail.SetPerInstance(ctx, s.claimMailStore(), acct.Sqid, app, *req.On, principalKey(p), time.Now())
	if err != nil {
		s.writeInstanceSenderError(w, app, "", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"app": app, "per_instance": sn.PerInstance})
}

// refuseInstanceDeleteWithSender is instance delete's refusal while the
// instance still has an email sender (decision 13). True when it answered.
func (s *Server) refuseInstanceDeleteWithSender(ctx context.Context, w http.ResponseWriter, acct, app, host string) bool {
	if s.cfg.Releases == nil {
		return false
	}
	has, err := mail.HasInstanceSender(ctx, s.cfg.Releases, acct, app, host)
	if errors.Is(err, mail.ErrInvalidHost) {
		return false
	}
	if err != nil {
		log.Printf("console: instance delete %s/%s: email sender: %v", app, host, err)
		jsonError(w, http.StatusBadGateway, mailInstanceCopy.SenderInventory)
		return true
	}
	if has {
		jsonError(w, http.StatusConflict, fmt.Sprintf(mailInstanceCopy.InstanceDeleteHasSender, app, host))
		return true
	}
	return false
}

// pauseInstanceSender is the operator pause door's --host form: pause,
// resume and/or set the cap of one instance's sender, leaving the app
// sender and every sibling as they are.
func (s *Server) pauseInstanceSender(ctx context.Context, w http.ResponseWriter, acct *Account, app, addr, host string, paused *bool, dailyCap int, notify bool) {
	id, err := mail.InstanceSenderID(host)
	if err != nil {
		jsonError(w, http.StatusBadRequest, mailInstanceCopy.InvalidHost)
		return
	}
	cur, _, err := mail.GetSender(ctx, s.cfg.Releases, acct.Sqid, app, id)
	switch {
	case err != nil:
		log.Printf("console: instance sender pause %s/%s: %v", app, host, err)
		jsonError(w, http.StatusBadGateway, mailInstanceCopy.SenderInventory)
		return
	case cur == nil || cur.Scope != mail.ScopeInstance:
		http.Error(w, "404 page not found", http.StatusNotFound)
		return
	case cur.Removing != nil:
		jsonError(w, http.StatusConflict, mailInstanceCopy.SenderRemoving)
		return
	}
	var sn *mail.Sender
	notice := noNotice
	if dailyCap > 0 {
		var was mail.GrantBlock
		sn, was, err = mail.SetInstanceSenderCap(ctx, s.claimMailStore(), acct.Sqid, app, host, dailyCap, addr, time.Now())
		// A sender beside an error is a cap that landed before the store's
		// cleanup failed. Audited at once, and told whatever comes next: the
		// cap is in place either way.
		if sn != nil {
			s.audit(acct, app, addr, "email-pause", fmt.Sprintf("%s: daily cap set to %d (cli)", host, dailyCap))
			if notify {
				notice = func() *limitNoticeResult {
					return s.noticeEmailCap(ctx, acct, app, host, mailCapFor(&was), dailyCap)
				}
			}
		}
		if err != nil {
			notice()
			s.writeInstanceSenderError(w, app, host, err)
			return
		}
	}
	if paused != nil {
		if !*paused && !s.restartMailRates(ctx, w, acct, app, id) {
			notice()
			return
		}
		if sn, err = mail.SetSenderPaused(ctx, s.claimMailStore(), s.cfg.MailProvisioner, acct.Sqid, app, id, *paused, "", time.Now()); err != nil {
			notice()
			s.writeInstanceSenderError(w, app, host, err)
			return
		}
		s.audit(acct, app, addr, "email-pause", fmt.Sprintf("%s: %s (cli)", host,
			map[bool]string{true: "email paused", false: "email resumed"}[*paused]))
	}
	if sn == nil || sn.Scope != mail.ScopeInstance {
		http.Error(w, "404 page not found", http.StatusNotFound)
		return
	}
	s.answerInstanceSenderNotice(ctx, w, acct.Sqid, app, sn, notice)
}
