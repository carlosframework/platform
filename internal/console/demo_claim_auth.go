package console

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Tests can opt into protocol handlers without provisioning deployment readiness.
func (s *Server) demoClaimEnabled() bool {
	if !s.cfg.Demo.Enabled || s.cfg.HostClaim || s.store.claimGated() {
		return false
	}
	if s.demoClaimTestEnabled {
		return true
	}
	return s.cfg.Demo.ClaimEnabled && s.demoClaimReady(context.Background()) == nil
}

func (s *Server) demoClaimOrigin(r *http.Request) bool {
	siteAPI := s.cfg.DemoAPIOrigin != "" && r.Header.Get("Origin") == s.cfg.DemoAPIOrigin &&
		(r.URL.Path == "/api/demo/claims" || strings.HasPrefix(r.URL.Path, "/api/demo/claims/"))
	if !siteAPI && !s.sameOrigin(r) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		got, err := url.Parse(origin)
		originURL := s.cfg.Origin
		if siteAPI {
			originURL = s.cfg.DemoAPIOrigin
		}
		want, werr := url.Parse(originURL)
		if err != nil || werr != nil || got.Scheme != want.Scheme || got.User != nil || got.Path != "" || got.RawQuery != "" || got.Fragment != "" {
			return false
		}
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	return false
}

func (s *Server) demoClaimGate(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !s.demoClaimEnabled() {
		jsonError(w, 503, demoClaimUnavailable)
		return false
	}
	if !s.demoClaimOrigin(r) {
		jsonError(w, 403, demoClaimWrongSite)
		return false
	}
	return true
}

// All claim request members are exact, case-sensitive strings. Token walking
// rejects duplicates (including escaped spellings) before decoding values.
func demoClaimJSON(w http.ResponseWriter, r *http.Request, allowed ...string) (map[string]string, bool) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(b) > 4096 {
		jsonError(w, 400, demoClaimBadRequest)
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') {
		jsonError(w, 400, demoClaimBadRequest)
		return nil, false
	}
	fields := map[string]string{}
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		permitted := false
		for _, name := range allowed {
			if key == name {
				permitted = true
			}
		}
		_, duplicate := fields[key]
		if err != nil || !ok || !permitted || duplicate {
			jsonError(w, 400, demoClaimBadRequest)
			return nil, false
		}
		value, err := dec.Token()
		str, ok := value.(string)
		if err != nil || !ok {
			jsonError(w, 400, demoClaimBadRequest)
			return nil, false
		}
		fields[key] = str
	}
	last, err := dec.Token()
	if err != nil || last != json.Delim('}') {
		jsonError(w, 400, demoClaimBadRequest)
		return nil, false
	}
	if _, err = dec.Token(); err != io.EOF {
		jsonError(w, 400, demoClaimBadRequest)
		return nil, false
	}
	return fields, true
}

func demoClaimReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleDemoClaimStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireDemoAPIProof(w, r) {
		return
	}
	var ip string
	if s.cfg.DemoAPIOrigin != "" {
		// The body can outlive the proof; keep its admitted attribution.
		ip = s.clientIP(r)
	}
	if !s.demoClaimGate(w, r) {
		return
	}
	fields, ok := demoClaimJSON(w, r, "claimCode", "claimToken", "email", "flowToken")
	if !ok {
		return
	}
	address, ok := canonicalAddress(fields["email"])
	if !ok {
		jsonError(w, 400, demoClaimBadRequest)
		return
	}
	// claimCode is the claim link's fragment. claimToken is the older name for
	// the same field and carries the same value; send exactly one of them.
	// Neither accepts the update bearer, except from a demo created before
	// claim codes, whose link still carries it.
	credential, named := fields["claimCode"]
	if legacy, both := fields["claimToken"]; both == named {
		jsonError(w, 400, demoClaimBadRequest)
		return
	} else if !named {
		credential = legacy
	}
	d, err := s.store.LookupDemoClaim(r.Context(), credential)
	if err != nil {
		if errors.Is(err, ErrDemoToken) {
			demoTokenError(w, err)
		} else {
			demoError(w, ErrDemoToken)
		}
		return
	}
	now := time.Now()
	raw := fields["flowToken"]
	if raw != "" {
		f, err := s.store.demoClaimFlow(r.Context(), raw, now)
		if err != nil || f.DemoID != d.ID || f.Address != address || f.Person != "" {
			demoError(w, ErrDemoToken)
			return
		}
	}
	if s.cfg.DemoAPIOrigin == "" {
		ip = s.clientIP(r)
	}
	underCap := s.limits.submit(ip)
	if s.keymailAddress(r.Context(), address, underCap) {
		demoClaimReply(w, 200, map[string]any{"state": "browser_required", "claimUrl": s.cfg.Origin + "/demo/claim#" + credential})
		return
	}
	if !s.mailReady(r.Context()) {
		jsonError(w, 503, demoClaimUnavailable)
		return
	}
	fresh := raw == ""
	if fresh {
		raw, err = randomToken()
		if err != nil {
			jsonError(w, 503, demoClaimUnavailable)
			return
		}
	}
	// Match proof's lock key even for the email-link path, which holds only a hash.
	mu := s.flowLock(hashToken(raw))
	mu.Lock()
	defer mu.Unlock()
	var flow claimFlow
	var link, code string
	var sent bool
	err = s.withDemoLocked(r.Context(), d.ID, func(d DemoRow, life AppLife) error {
		var err error
		if fresh && !underCap {
			// Like sign-in's over-submit response, this token is never stored.
			// The shared submission cap must bound durable writes too.
			flow = newDemoClaimFlow(raw, address, d, life, now)
		} else if fresh {
			flow, err = s.store.createDemoClaimFlow(r.Context(), raw, address, d, life, now)
		} else {
			flow, err = s.store.demoClaimFlow(r.Context(), raw, now)
		}
		if err != nil {
			return err
		}
		if flow.DemoID != d.ID || flow.Address != address || flow.Person != "" {
			return ErrDemoToken
		}
		if !underCap {
			return nil
		}
		c := EmailChallenge{Purpose: ChallengeDemoClaim, FlowHash: flow.Hash, Address: flow.Address, ExpiresAt: flow.ExpiresAt}
		// The send limits' clock decides the repeat rule, as for sign-in.
		link, code, sent, err = s.store.CreateEmailChallenge(r.Context(), c, s.limits.clock(), func() bool { return s.limits.signinSend(address, ip) })
		return err
	})
	if err != nil {
		demoError(w, err)
		return
	}
	if sent {
		s.sendChallengeAsync(address, demoClaimEmailSubject, fmt.Sprintf(demoClaimEmailBody, code, s.cfg.Origin+"/auth/email/link?t="+link))
	}
	demoClaimReply(w, 202, map[string]any{"state": "email_required", "flowToken": raw, "expiresAt": flow.ExpiresAt})
}

func (s *Server) handleDemoClaimVerify(w http.ResponseWriter, r *http.Request) {
	if !s.requireDemoAPIProof(w, r) {
		return
	}
	var ip string
	if s.cfg.DemoAPIOrigin != "" {
		// The body can outlive the proof; keep its admitted attribution.
		ip = s.clientIP(r)
	}
	if !s.demoClaimGate(w, r) {
		return
	}
	fields, ok := demoClaimJSON(w, r, "flowToken", "code")
	if !ok {
		return
	}
	now := time.Now()
	flow, err := s.store.demoClaimFlow(r.Context(), fields["flowToken"], now)
	if err != nil || flow.Person != "" {
		jsonError(w, 401, demoClaimBadProof)
		return
	}
	c, ok := s.store.LiveEmailChallenge(ChallengeDemoClaim, flow.Hash, now)
	if !ok || c.Address != flow.Address {
		jsonError(w, 401, demoClaimBadProof)
		return
	}
	if s.cfg.DemoAPIOrigin == "" {
		ip = s.clientIP(r)
	}
	done, ok := s.limits.reserveCodeGuess(c, ip)
	if !ok {
		jsonError(w, 401, demoClaimBadProof)
		return
	}
	got, result := s.store.TakeEmailCode(c, strings.TrimSpace(fields["code"]), now)
	done(result == CodeOK)
	if result != CodeOK || got.Purpose != ChallengeDemoClaim || got.FlowHash != flow.Hash || got.Address != flow.Address {
		jsonError(w, 401, demoClaimBadProof)
		return
	}
	flow, err = s.proveDemoClaim(r.Context(), flow, MethodEmail, got.Address, ip, now)
	if err != nil {
		s.demoClaimProofError(w, err)
		return
	}
	s.demoClaimAccountChoice(w, r, flow, "", false)
}

// Only call after an atomic email take or authenticated browser proof. Reload
// every binding and resolve the proved address here; callers supply no person ID.
func (s *Server) proveDemoClaim(ctx context.Context, flow claimFlow, method, address, ip string, now time.Time) (claimFlow, error) {
	if !s.demoClaimEnabled() {
		return claimFlow{}, ErrDemoToken
	}
	// The proved subject is used exactly as proved (identity.go): a
	// non-canonical one is refused, never lower-cased into another person.
	// Email proofs are canonical already (the challenge was made from
	// canonicalAddress), and Keymail's are canonical when its KEYMAIL_HOST
	// is lowercase ASCII (a deployment prerequisite).
	addr := address
	if !isCanonicalIdentity(addr) || (method != MethodEmail && method != MethodKeymail) {
		return claimFlow{}, ErrDemoToken
	}
	mu := s.flowLock(flow.Hash)
	mu.Lock()
	defer mu.Unlock()
	var proved claimFlow
	err := s.withDemoLocked(ctx, flow.DemoID, func(d DemoRow, life AppLife) error {
		f, err := s.store.demoClaimFlowByHash(ctx, flow.Hash, now)
		if err != nil {
			return err
		}
		if f.DemoID != flow.DemoID || f.Lifetime != flow.Lifetime || f.Generation != flow.Generation || (f.Address != addr && !s.store.isDemoClaimBrowser(ctx, f.Hash)) || f.Person != "" {
			return ErrDemoToken
		}
		fresh, err := s.store.PersonWouldBeNew(method, addr)
		if err != nil {
			return err
		}
		if fresh && !s.limits.newPerson(ip) {
			return errDemoClaimSignupBusy
		}
		resolved, created, err := s.store.ResolveSignIn(method, addr, now)
		if err != nil {
			return err
		}
		if created {
			s.auditSignInRow(resolved.Address, true)
		}
		if err := s.personOff(ctx, resolved.Address); err != nil {
			return err
		}
		tx, err := s.store.demoTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		// Recheck lifetime and generation in the write as well as under the lock.
		res, err := tx.ExecContext(ctx, `UPDATE demo_claim_flows SET address=?,person=?,method=? WHERE hash=? AND person='' AND expires_at>?
  AND EXISTS (SELECT 1 FROM demo_apps d JOIN apps a ON a.account_id=d.account_id AND a.app=d.app
  WHERE d.demo_id=demo_claim_flows.demo_id AND a.demo_id=d.demo_id AND a.lifetime=demo_claim_flows.lifetime
  AND d.generation=demo_claim_flows.generation AND a.expires_at>? AND a.deleted_at=0 AND a.restoring=0 AND d.state='anonymous' AND d.purged_at=0 AND d.claim_token_hash IS NOT NULL)`,
			addr, resolved.Address, method, f.Hash, time.Now().Unix(), time.Now().Unix())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDemoToken
		}
		if err = deleteBound(tx, ChallengeDemoClaim, f.Hash); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		f.Address, f.Person, f.Method = addr, resolved.Address, method
		proved = f
		return nil
	})
	return proved, err
}

func (s *Server) demoClaimProofError(w http.ResponseWriter, err error) {
	if errors.Is(err, errDemoClaimSignupBusy) {
		jsonError(w, 429, demoClaimSignupBusy)
		return
	}
	if errors.Is(err, errPersonSuspended) {
		jsonErrorCode(w, http.StatusForbidden, "suspended", operatorCopy["signin.off"])
		return
	}
	jsonError(w, 401, demoClaimBadProof)
}

func (s *Server) demoClaimAccountChoice(w http.ResponseWriter, r *http.Request, flow claimFlow, accountID string, explicit bool) {
	if explicit && accountID == "" {
		http.NotFound(w, r)
		return
	}
	acct, choices, err := s.chooseDemoClaimAccount(r.Context(), flow, accountID)
	if err != nil {
		s.demoClaimAccountError(w, r, err)
		return
	}
	if acct == nil {
		accounts := make([]map[string]string, 0, len(choices))
		for _, a := range choices {
			accounts = append(accounts, map[string]string{"id": a.Sqid, "name": a.Name, "role": a.Role})
		}
		demoClaimReply(w, 200, map[string]any{"state": "account_required", "accounts": accounts})
		return
	}
	rq, ref := s.newAppRegionReq(r, "", "")
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	op, err := s.reserveDemoClaimWithKept(r.Context(), flow, acct, rq, true)
	if err != nil {
		s.demoClaimAccountError(w, r, err)
		return
	}
	if op.keptToken != "" {
		demoClaimReply(w, 202, map[string]any{"state": "claiming", "phase": op.Phase, "retryAfter": 2, "recoveryPending": false,
			"kept_url": strings.TrimRight(s.cfg.Origin, "/") + "/demo/claim/kept#k=" + op.keptToken})
		return
	}
	s.demoClaimStatusReply(w, r, op)
}

func (s *Server) handleDemoClaimSelect(w http.ResponseWriter, r *http.Request) {
	if !s.requireDemoAPIProof(w, r) {
		return
	}
	if !s.demoClaimGate(w, r) {
		return
	}
	fields, ok := demoClaimJSON(w, r, "flowToken", "accountId")
	if !ok {
		return
	}
	flow, err := s.store.demoClaimFlow(r.Context(), fields["flowToken"], time.Now())
	if err != nil || flow.Person == "" {
		demoError(w, ErrDemoToken)
		return
	}
	s.demoClaimAccountChoice(w, r, flow, fields["accountId"], true)
}

func (s *Server) handleDemoClaimStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireDemoAPIProof(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.HostClaim || s.store.claimGated() {
		jsonError(w, 503, demoClaimUnavailable)
		return
	}
	if !s.demoClaimOrigin(r) {
		jsonError(w, 403, demoClaimWrongSite)
		return
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		demoError(w, ErrDemoToken)
		return
	}
	flow, err := s.store.demoClaimStatusFlow(r.Context(), strings.TrimPrefix(auth, "Bearer "), time.Now())
	if err != nil {
		demoError(w, ErrDemoToken)
		return
	}
	if op, err := s.store.demoClaimOpForFlow(r.Context(), flow.Hash); err == nil {
		s.demoClaimStatusReply(w, r, op)
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		jsonError(w, 503, demoClaimUnavailable)
		return
	}
	state := "email_required"
	if flow.Person != "" {
		state = "account_required"
	}
	demoClaimReply(w, 200, map[string]any{"state": state, "expiresAt": flow.ExpiresAt})
}

func (s *Server) demoClaimLinkPage(w http.ResponseWriter, r *http.Request, link string, c *EmailChallenge) {
	// Email links arrive from other sites. GET only prepares a nonce; the
	// redemption POST still requires the existing nonce and origin checks.
	w.Header().Set("Cache-Control", "no-store")
	if !s.demoClaimEnabled() {
		jsonError(w, http.StatusServiceUnavailable, demoClaimUnavailable)
		return
	}
	f, err := s.store.demoClaimFlowByHash(r.Context(), c.FlowHash, time.Now())
	if err != nil || f.Person != "" || f.Address != c.Address {
		s.renderLinkExpired(w, r)
		return
	}
	nonce, err := randomToken()
	if err != nil {
		jsonError(w, 503, demoClaimUnavailable)
		return
	}
	s.setCookie(w, linkConfirmCookie, nonce, int(ConfirmationTTL.Seconds()))
	w.Header().Set("Referrer-Policy", "origin")
	w.Header().Set("Content-Security-Policy", emailLinkCSP)
	s.render(w, http.StatusOK, "email_link", page{
		Title:      demoClaimLinkTitle,
		LinkToken:  link,
		LinkNonce:  nonce,
		LinkButton: demoClaimLinkButton,
	})
}

// emailLinkCSP is the demo claim's email page: the doorway card's own inline
// style and scripts, its font and mark, and the one form.
const emailLinkCSP = "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; font-src 'self'; img-src 'self' data:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func (s *Server) demoClaimLink(w http.ResponseWriter, r *http.Request, link string, peek *EmailChallenge, now time.Time) {
	if !s.demoClaimGate(w, r) {
		return
	}
	flow, err := s.store.demoClaimFlowByHash(r.Context(), peek.FlowHash, now)
	if err != nil || flow.Person != "" || flow.Address != peek.Address {
		jsonError(w, 401, demoClaimBadProof)
		return
	}
	c, ok := s.store.TakeEmailLink(link, now)
	if !ok || c.Purpose != ChallengeDemoClaim || c.FlowHash != flow.Hash || c.Address != flow.Address {
		jsonError(w, 401, demoClaimBadProof)
		return
	}
	if flow, err = s.proveDemoClaim(r.Context(), flow, MethodEmail, c.Address, s.clientIP(r), now); err != nil {
		s.demoClaimProofError(w, err)
		return
	}
	if s.store.isDemoClaimBrowser(r.Context(), flow.Hash) {
		if !s.attachDemoClaimBrowser(w, r, flow) {
			return
		}
		s.finishSignin(w, r, c.Address, "", MethodEmail, "/demo/claim")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintln(w, demoClaimLinkDone)
}

func (s *Server) demoClaimStatusReply(w http.ResponseWriter, r *http.Request, op claimOp) {
	switch op.Phase {
	case "done":
		// The URL as the platform shows it (canonical.go).
		demoClaimReply(w, 200, map[string]any{"state": "claimed", "accountId": op.Target.Sqid, "app": op.Target.App, "url": "https://" + s.canon(r.Context()).host(op.Target.Host), "next": "cli_login"})
	case "aborted":
		demoClaimReply(w, 200, map[string]any{"state": "aborted"})
	default:
		demoClaimReply(w, 202, map[string]any{"state": "claiming", "phase": op.Phase, "retryAfter": 2, "recoveryPending": op.Phase == "aborting" || op.Phase == "committed"})
	}
}
