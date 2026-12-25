package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const demoClaimBrowserCookie = "carlos_demo_claim_flow"

var demoClaimPageTemplate = template.Must(template.New("demo_claim.html").Funcs(template.FuncMap{"asset": assetURL, "icon": icon}).ParseFS(tmplFS, "templates/demo_claim.html", "templates/console_chrome.html", "templates/units.html", "templates/fiesta.html", "templates/carloku.html"))

// demoClaimStyleHashFor hashes the page's inline style as sent. The footer and
// the brand add CSS only when they render, so each state has its own hash and
// the CSP carries the one that matches. With neither, the style (and its hash)
// is exactly the plain one.
func demoClaimStyleHashFor(p demoClaimPageData) string {
	// Hash the style in its HTML context: html/template removes CSS comments
	// inside <style>, so the standalone template's bytes are not the sent bytes.
	var rendered bytes.Buffer
	if err := demoClaimPageTemplate.ExecuteTemplate(&rendered, "demo_claim.html", p); err != nil {
		panic(err)
	}
	_, rest, _ := strings.Cut(rendered.String(), "<style>")
	css, _, _ := strings.Cut(rest, "</style>")
	sum := sha256.Sum256([]byte(css))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// demoClaimStyle is what decides the page's inline style.
type demoClaimStyle struct {
	theme  string
	footer bool
}

var demoClaimStyleHashes = func() map[demoClaimStyle]string {
	hashes := map[demoClaimStyle]string{}
	for _, theme := range []string{"", "carloku"} {
		p := demoClaimPageData{Chrome: page{Theme: theme}}
		hashes[demoClaimStyle{theme, false}] = demoClaimStyleHashFor(p)
		p.Footer = demoClaimFooter{TermsURL: "https://example.com/"}
		hashes[demoClaimStyle{theme, true}] = demoClaimStyleHashFor(p)
	}
	return hashes
}()

type demoClaimPageData struct {
	SourceSteps                                  []claimSourceStep
	AccountName, AccountSqid                     string
	Reveal, AutoSubmit                           bool
	SelectedAccount                              string
	Chrome                                       page
	Copy                                         map[string]string
	Nonce, CSRF, Address, State, App, URL, Error string
	Accounts                                     []demoClaimAccountChoice
	Single                                       *demoClaimAccountChoice
	Eligible                                     int
	DemoName, DemoHost, Permanent                string
	ExpiresAt                                    int64
	TimeLeft, TimeLeftAccessible, EndTime        string
	Step                                         int
	CanClaim, HasIntent, EmailPending            bool
	// Searchable shows the account filter above a long list.
	Searchable bool
	// ConsoleURL is the claimed app's page in the console, for a reader who
	// can open it; empty otherwise.
	ConsoleURL string
	// DeadlineIn is the seconds from render to the operation's server
	// deadline (negative once past; empty with no operation). Past it the
	// coordinator undoes an unfinished claim, so a claim that still reports
	// progress well after it is stuck. Relative, so the browser's clock
	// does not matter.
	DeadlineIn string
	// CommittedFor is set for a claim past its irreversible commit and still
	// finishing: the seconds since the commit ("0" when unknown). Such a
	// claim is never judged by the rollback deadline.
	CommittedFor string
	Footer       demoClaimFooter
}

func (s *Server) demoClaimPageHeaders(w http.ResponseWriter, keymailOrigin string) {
	styleHash := demoClaimStyleHashes[demoClaimStyle{s.consoleTheme, s.demoClaimFooter().On()}]
	brand := ""
	if s.consoleTheme != "" {
		brand = " font-src 'self'; img-src 'self';" // the brand's face and mark
	}
	formAction := "'self'"
	if keymailOrigin != "" {
		formAction += " " + keymailOrigin
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src "+styleHash+";"+brand+" form-action "+formAction+"; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
}

// renderDemoClaimPage is the one way this flow writes the page, so the footer
// and the brand follow the same configuration that picked the CSP style hash.
func (s *Server) renderDemoClaimPage(w io.Writer, p demoClaimPageData) error {
	p.Footer = s.demoClaimFooter()
	p.Chrome.Theme = s.consoleTheme
	return demoClaimPageTemplate.ExecuteTemplate(w, "demo_claim.html", p)
}

func (s *Server) demoClaimBrowserError(w http.ResponseWriter, status int, message string) {
	s.demoClaimPageHeaders(w, "")
	w.WriteHeader(status)
	_ = s.renderDemoClaimPage(w, demoClaimPageData{Chrome: page{Brand: s.brandName()}, Copy: demoClaimBrowserCopy(), Error: message})
}

func setDemoClaimCookie(w http.ResponseWriter, raw string, expiry time.Time) {
	age := int(time.Until(expiry).Seconds())
	if age < 1 {
		age = 1
	}
	http.SetCookie(w, &http.Cookie{Name: demoClaimBrowserCookie, Value: raw, Path: "/demo/claim", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: age, Expires: expiry})
}
func demoClaimCookie(r *http.Request) string {
	c, err := r.Cookie(demoClaimBrowserCookie)
	if err != nil {
		return ""
	}
	return c.Value
}
func demoClaimNonce(cookie, session string) string {
	return hashToken("demo-claim-csrf:" + cookie + ":" + session)
}

func (s *Server) attachDemoClaimBrowser(w http.ResponseWriter, r *http.Request, f claimFlow) bool {
	raw, err := randomToken()
	if err == nil {
		err = s.store.attachDemoClaimBrowser(r.Context(), raw, f)
	}
	if err != nil {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return false
	}
	expiry := f.ExpiresAt
	if op, err := s.store.demoClaimOpForFlow(r.Context(), f.Hash); err == nil {
		expiry = demoClaimResultExpiry(op)
	} else if !errors.Is(err, sql.ErrNoRows) {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return false
	}
	setDemoClaimCookie(w, raw, expiry)
	return true
}

// A render may read existing work with admission off. It never proves identity,
// chooses an account, or starts a reservation, including on OAuth return.
func (s *Server) handleDemoClaimPage(w http.ResponseWriter, r *http.Request) {
	s.demoClaimPageHeaders(w, s.km.Origin())
	if s.cfg.HostClaim || s.store.claimGated() {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return
	}
	cookie := demoClaimCookie(r)
	if cookie == "" {
		var err error
		cookie, err = randomToken()
		if err != nil {
			s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
			return
		}
		setDemoClaimCookie(w, cookie, time.Now().Add(15*time.Minute))
	}
	address, session, _ := s.session(r)
	p := demoClaimPageData{Chrome: s.basePage(r), Copy: demoClaimBrowserCopy(), Nonce: demoClaimNonce(cookie, session), CSRF: csrfToken(session), Address: address, State: "missing"}
	selection, resume := s.takeDemoClaimSelection(w, r, session, p.Nonce)
	s.chrome(&p.Chrome)
	p.Copy["next"] = fmt.Sprintf(demoClaimCLINext, s.cfg.Origin)
	hash, err := s.store.demoClaimBrowserHash(r.Context(), cookie, time.Now())
	keptOp, keptExpiry, keptErr := s.store.demoClaimKeptOperation(r.Context(), cookie, time.Now())
	if err == nil || keptErr == nil {
		op, opErr := keptOp, keptErr
		if keptErr != nil {
			op, opErr = s.store.demoClaimOpForFlow(r.Context(), hash)
		}
		if opErr == nil {
			expiry := demoClaimResultExpiry(op)
			if keptErr == nil {
				expiry = keptExpiry
				if r.Method == http.MethodGet {
					p.Reveal = s.store.takeDemoClaimKeptReveal(r.Context(), cookie, op.ID) && op.Phase == "done"
				}
			}
			setDemoClaimCookie(w, cookie, expiry)
			p.State, p.Step = demoClaimProgressStep(op.Phase)
			p.ExpiresAt = op.SourceExpiresAt
			p.DeadlineIn = fmt.Sprint(op.Deadline.Unix() - time.Now().Unix())
			if op.Phase == "committed" {
				var at int64
				_ = s.store.db.QueryRowContext(r.Context(), `SELECT committed_at FROM demo_claim_commits WHERE operation_id=?`, op.ID).Scan(&at)
				p.CommittedFor = fmt.Sprint(max(0, time.Now().Unix()-at))
				if at == 0 {
					p.CommittedFor = "0"
				}
			}
			p.App = op.Target.App
			if d, err := s.store.demoByID(r.Context(), op.DemoID); err == nil {
				p.DemoName, p.DemoHost = d.Name, d.Host
			}
			if op.Phase == "done" {
				p.State = "claimed"
				p.App = op.Target.App
				p.URL = "https://" + s.canon(r.Context()).host(op.Target.Host) // shown as the platform shows it (canonical.go)
				canContinue := keptErr != nil && err == nil && hash == op.FlowHash && op.Person != ""
				if !canContinue && address != "" {
					role, roleErr := s.store.Role(op.Target.AccountID, address)
					canContinue = roleErr == nil && (role == RoleOwner || role == RoleMember)
				}
				if canContinue {
					if acct, err := s.store.AccountByID(op.Target.AccountID); err == nil && acct != nil && acct.Sqid == op.Target.Sqid {
						p.AccountName, p.AccountSqid = acct.Name, acct.Sqid
						p.ConsoleURL = s.demoClaimConsoleURL(address, acct, p.App)
						p.Copy["sameChat"] = "Still in the chat where you built it?"
						p.Copy["sameChatLine"] = fmt.Sprintf("Tell your agent: “I kept %s. It now lives at %s in my account %s.”", p.App, p.URL, acct.Name)
						p.Copy["agentHeading"] = "Starting fresh, in a new chat or with another agent?"
						p.Copy["agentDetail"] = "Give your agent this prompt so it can help you sign in, fetch the source, and deploy changes to this app."
						p.Copy["agentLine"] = fmt.Sprintf("Continue app %s in account %s (ID %s) on console %s. Follow https://carlosframework.com/start#after-you-keep-it to help me sign in, fetch its claimed source, then build and deploy my changes to that existing app.", p.App, acct.Name, acct.Sqid, s.cfg.Origin)
						p.Copy["sourceNote"] = "Source was saved when you kept this app. Later deployments do not update it."
						if has, err := s.store.hasClaimedSource(r.Context(), acct.ID, p.App); err == nil && has {
							p.SourceSteps = claimSourceSteps(p.App, acct.Sqid, s.cfg.Origin)
						} else {
							p.Copy["sourceNote"] = "No saved source for this app."
							p.Copy["agentLine"] = ""
						}
					}
				}
			}
			if op.Phase == "aborted" {
				p.State = "aborted"
			}
		} else if !errors.Is(opErr, sql.ErrNoRows) {
			s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
			return
		} else if f, ferr := s.store.demoClaimFlowByHash(r.Context(), hash, time.Now()); ferr == nil {
			d, derr := s.store.demoByID(r.Context(), f.DemoID)
			if derr != nil {
				s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
				return
			}
			p.DemoName, p.DemoHost = d.Name, d.Host
			if life, err := s.store.AppLife(d.AccountID, d.App); err == nil && life != nil {
				p.ExpiresAt = life.ExpiresAt
			}
			p.Copy["codeIntro"] = strings.ReplaceAll(demoClaimUX17, "{address}", f.Address)
			p.Permanent = fmt.Sprintf(demoClaimPermanent, s.cfg.AppsDomain)
			p.HasIntent = true
			p.State = "proof"
			p.CanClaim = s.demoClaimEnabled()
			if !p.CanClaim {
				p.State = "disabled"
			}
			_, p.EmailPending = s.store.LiveEmailChallenge(ChallengeDemoClaim, hash, time.Now())
			if address != "" {
				// A different signed-in person cannot take over an already proved flow.
				if f.Person != "" && f.Person != address {
					p.State = "missing"
					p.HasIntent = false
					p.DemoName, p.DemoHost, p.Permanent = "", "", ""
					p.CanClaim = false
				} else if p.CanClaim {
					var accounts []Account
					accounts, err = s.store.AccountsFor(address)
					if err != nil {
						s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
						return
					}
					roomCtx, cancelRoom := context.WithTimeout(r.Context(), 2*time.Second)
					defer cancelRoom()
					for i, a := range accounts {
						choice := s.demoClaimAccountView(roomCtx, a, r.Method == http.MethodGet && i < 20)
						p.Accounts = append(p.Accounts, choice)
						if choice.Reason == "" {
							p.Eligible++
							if resume && !selection.Create && selection.Account == a.Sqid {
								p.AutoSubmit = p.CanClaim
								p.SelectedAccount = a.Sqid
							}
						}
					}
					// Accounts that can take the demo come first, each group in
					// its original order. Sort before Single points into the slice.
					sort.SliceStable(p.Accounts, func(i, j int) bool { return p.Accounts[i].Reason == "" && p.Accounts[j].Reason != "" })
					if p.Eligible == 1 {
						for i := range p.Accounts {
							if p.Accounts[i].Reason == "" {
								p.Single = &p.Accounts[i]
								p.Copy["destination"] = fmt.Sprintf(demoClaimDestination, p.Single.Name)
								p.Copy["confirm"] = p.Single.Button
							}
						}
					}
					if resume && selection.Create && len(accounts) == 0 {
						p.AutoSubmit = p.CanClaim
					}
					p.Searchable = p.Single == nil && len(p.Accounts) > demoClaimSearchFrom
					if len(accounts) > 0 && p.Eligible == 0 {
						p.State, p.CanClaim = "no_accounts", false
					}
					if len(accounts) == 0 && !s.offersNewAccount(address) {
						p.State, p.CanClaim, p.AutoSubmit = "no_accounts", false, false
						p.Copy["noAccounts"] = copyText("closed.demo")
					}
				}
			}
		}
	}
	if p.ExpiresAt > 0 {
		remaining := int64(time.Until(time.Unix(p.ExpiresAt, 0)) / time.Second)
		p.TimeLeft, p.TimeLeftAccessible = demoClaimCountdown(remaining)
		p.EndTime = time.Unix(p.ExpiresAt, 0).UTC().Format(time.RFC3339)
	}
	p.Copy["completeHeading"] = strings.ReplaceAll(demoClaimUX43, "{app}", p.App)

	p.Copy["accountsIntro"] = strings.ReplaceAll(demoClaimUX25, "{used}", fmt.Sprint(len(p.Accounts)))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err = s.renderDemoClaimPage(w, p); err != nil {
		return
	}
}

// The nonce is bound to both the private flow cookie and the current session.
// Session CSRF is checked separately so ordinary fresh-auth replay cannot
// substitute another browser or person. Body fields alone authorize nothing.
func (s *Server) demoClaimBrowserGate(w http.ResponseWriter, r *http.Request) bool {
	if !s.demoClaimBrowserAdmission(w, r) {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil {
		s.demoClaimBrowserError(w, 400, demoClaimBadRequest)
		return false
	}
	cookie := demoClaimCookie(r)
	_, session, _ := s.session(r)
	nonce := r.PostForm.Get("nonce")
	if cookie == "" || nonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(demoClaimNonce(cookie, session))) != 1 || (session != "" && !csrfFormOK(r, session)) {
		s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
		return false
	}
	// Intent uses the posted demo token and rotates the cookie. Other actions
	// cannot mutate through a reserved status capability.
	hash, err := s.store.demoClaimBrowserHash(r.Context(), cookie, time.Now())
	if err == nil && r.URL.Path != "/demo/claim/intent" {
		if _, err = s.store.demoClaimOpForFlow(r.Context(), hash); err == nil {
			s.demoClaimBrowserError(w, 401, demoClaimIntentExpired)
			return false
		} else if !errors.Is(err, sql.ErrNoRows) {
			s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
			return false
		}
	}
	return true
}
func (s *Server) demoClaimBrowserAdmission(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !s.demoClaimEnabled() {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return false
	}
	if !s.demoClaimOrigin(r) {
		s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
		return false
	}
	return true
}
func (s *Server) browserDemoClaimFlow(w http.ResponseWriter, r *http.Request) (claimFlow, bool) {
	hash, err := s.store.demoClaimBrowserHash(r.Context(), demoClaimCookie(r), time.Now())
	var f claimFlow
	if err == nil {
		f, err = s.store.demoClaimFlowByHash(r.Context(), hash, time.Now())
	}
	if err != nil {
		s.demoClaimBrowserError(w, 401, demoClaimIntentExpired)
		return claimFlow{}, false
	}
	return f, true
}
func (s *Server) handleDemoClaimBrowserIntent(w http.ResponseWriter, r *http.Request) {
	if !s.demoClaimBrowserGate(w, r) {
		return
	}
	// The form field keeps its name; it carries the claim link's fragment, a
	// claim code (or, for a demo created before claim codes, the old token).
	d, err := s.store.LookupDemoClaim(r.Context(), r.PostForm.Get("claimToken"))
	if err != nil {
		if errors.Is(err, ErrDemoToken) {
			reason, _ := demoTokenRefusal(err)
			demoClaimReply(w, http.StatusUnauthorized, map[string]string{"reason": reason})
		} else {
			demoError(w, ErrDemoToken)
		}
		return
	}
	if !s.limits.submit(s.clientIP(r)) {
		s.demoClaimBrowserError(w, 429, demoClaimUnavailable)
		return
	}
	// Rotate instead of rebinding an existing cookie, so old forms fail closed.
	raw, err := randomToken()
	if err != nil {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return
	}
	var f claimFlow
	err = s.withDemoLocked(r.Context(), d.ID, func(d DemoRow, life AppLife) error {
		var err error
		f, err = s.store.createDemoClaimFlow(r.Context(), raw, "", d, life, time.Now())
		return err
	})
	if err != nil {
		demoError(w, err)
		return
	}
	if !s.attachDemoClaimBrowser(w, r, f) {
		return
	}
	http.Redirect(w, r, "/demo/claim", http.StatusSeeOther)
}

func (s *Server) handleDemoClaimBrowserProof(w http.ResponseWriter, r *http.Request) {
	if !s.demoClaimBrowserGate(w, r) {
		return
	}
	f, ok := s.browserDemoClaimFlow(w, r)
	if !ok {
		return
	}
	if f.Person != "" {
		s.demoClaimBrowserError(w, 401, demoClaimBadProof)
		return
	}
	now := time.Now()
	ip := s.clientIP(r)
	if code := strings.TrimSpace(r.PostForm.Get("code")); code != "" {
		c, ok := s.store.LiveEmailChallenge(ChallengeDemoClaim, f.Hash, now)
		if !ok || c.Address != f.Address {
			s.demoClaimBrowserError(w, 401, demoClaimBadProof)
			return
		}
		done, ok := s.limits.reserveCodeGuess(c, ip)
		if !ok {
			s.demoClaimBrowserError(w, 401, demoClaimBadProof)
			return
		}
		got, result := s.store.TakeEmailCode(c, code, now)
		done(result == CodeOK)
		if result != CodeOK || got.FlowHash != f.Hash || got.Purpose != ChallengeDemoClaim || got.Address != f.Address {
			s.demoClaimBrowserError(w, 401, demoClaimBadProof)
			return
		}
		if _, err := s.proveDemoClaim(r.Context(), f, MethodEmail, got.Address, ip, now); err != nil {
			s.demoClaimBrowserProofError(w, err)
			return
		}
		s.finishSignin(w, r, got.Address, "", MethodEmail, "/demo/claim")
		return
	}
	address, ok := canonicalAddress(r.PostForm.Get("email"))
	if !ok {
		s.demoClaimBrowserError(w, 400, demoClaimBadRequest)
		return
	}
	underCap := s.limits.submit(ip)
	keymail := s.keymailAddress(r.Context(), address, underCap)
	if !keymail && !s.mailReady(r.Context()) {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return
	}
	if !underCap {
		// The configured Keymail host needs no lookup or durable email write.
		if keymail {
			s.continueDemoClaimKeymail(w, r)
		} else {
			http.Redirect(w, r, "/demo/claim", http.StatusSeeOther)
		}
		return
	}
	mu := s.flowLock(f.Hash)
	mu.Lock()
	var link, code string
	sent := false
	err := s.withDemoLocked(r.Context(), f.DemoID, func(_ DemoRow, _ AppLife) error {
		fresh, err := s.store.demoClaimFlowByHash(r.Context(), f.Hash, now)
		if err != nil || fresh.Person != "" {
			return ErrDemoToken
		}
		if fresh.Address != "" && fresh.Address != address {
			f, err = s.store.replaceDemoClaimBrowserFlow(r.Context(), fresh, address, now)
			if err != nil {
				return err
			}
		} else {
			f = fresh
		}
		res, err := s.store.db.ExecContext(r.Context(), `UPDATE demo_claim_flows SET address=? WHERE hash=? AND person='' AND (address='' OR address=?)`, address, f.Hash, address)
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
		if keymail {
			return nil
		}
		c := EmailChallenge{Purpose: ChallengeDemoClaim, FlowHash: f.Hash, Address: address, ExpiresAt: f.ExpiresAt}
		// The send limits' clock decides the repeat rule, as for sign-in.
		link, code, sent, err = s.store.CreateEmailChallenge(r.Context(), c, s.limits.clock(), func() bool { return s.limits.signinSend(address, ip) })
		return err
	})
	mu.Unlock()
	if err != nil {
		s.demoClaimBrowserError(w, 401, demoClaimBadProof)
		return
	}
	if keymail {
		s.continueDemoClaimKeymail(w, r)
		return
	}
	if sent {
		s.sendChallengeAsync(address, demoClaimEmailSubject, fmt.Sprintf(demoClaimBrowserEmailBody, code, s.cfg.Origin+"/auth/email/link?t="+link))
	}
	http.Redirect(w, r, "/demo/claim", http.StatusSeeOther)
}

func (s *Server) handleDemoClaimBrowserSelect(w http.ResponseWriter, r *http.Request) {
	if !s.demoClaimBrowserAdmission(w, r) {
		return
	}
	if _, _, err := s.store.demoClaimKeptOperation(r.Context(), demoClaimCookie(r), time.Now()); err == nil {
		s.demoClaimBrowserError(w, 401, demoClaimIntentExpired)
		return
	}
	person, session, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/?next="+url.QueryEscape("/demo/claim"), http.StatusSeeOther)
		return
	}
	if !s.demoClaimBrowserGate(w, r) {
		return
	}
	f, ok := s.browserDemoClaimFlow(w, r)
	if !ok {
		return
	}
	if f.Person != "" && f.Person != person {
		http.NotFound(w, r)
		return
	}
	accounts, err := s.store.AccountsFor(person)
	if err != nil {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return
	}
	selected := r.PostForm.Get("accountId")
	member := false
	for _, a := range accounts {
		if a.Sqid == selected && demoClaimCanCreate(a) {
			member = true
		}
	}
	if (!member && len(accounts) > 0) || (len(accounts) == 0 && (selected != "" || r.PostForm.Get("create") != "1")) {
		http.NotFound(w, r)
		return
	}
	// Membership and all browser checks precede the fresh-auth redirect.
	if !s.requireFreshAuth(w, r, person, session) {
		return
	}
	if f.Person == "" {
		subject, method, ok := s.demoClaimSessionIdentity(session, person)
		if !ok {
			http.NotFound(w, r)
			return
		}
		f, err = s.proveDemoClaim(r.Context(), f, method, subject, s.clientIP(r), time.Now())
		if err != nil {
			s.demoClaimBrowserProofError(w, err)
			return
		}
		if f.Person != person {
			http.NotFound(w, r)
			return
		}
	}
	acct, choices, err := s.chooseDemoClaimAccountForBrowser(r.Context(), f, selected, len(accounts) == 0)
	if err != nil {
		s.demoClaimBrowserAccountError(w, r, err)
		return
	}
	// A concurrent membership addition requires another explicit selection.
	if acct == nil || len(choices) > 0 {
		http.Redirect(w, r, "/demo/claim", http.StatusSeeOther)
		return
	}
	rq, ref := s.newAppRegionReq(r, "", "")
	if ref != nil {
		s.demoClaimBrowserError(w, ref.Status, ref.Msg)
		return
	}
	op, err := s.reserveDemoClaim(r.Context(), f, acct, rq)
	if err != nil {
		s.demoClaimBrowserAccountError(w, r, err)
		return
	}
	setDemoClaimCookie(w, demoClaimCookie(r), demoClaimResultExpiry(op))
	http.Redirect(w, r, "/demo/claim", http.StatusSeeOther)
}

// Resolve the exact method subject that authenticated this session, including
// linked identities whose subject differs from the canonical person address.
func (s *Server) demoClaimSessionIdentity(raw, person string) (string, string, bool) {
	address, method, ok := s.store.SessionInfo(raw, time.Now())
	if !ok || address != person {
		return "", "", false
	}
	id, ok := s.store.SessionMethodID(raw, time.Now())
	if !ok {
		return "", "", false
	}
	methods, err := s.store.SignInMethodsFor(person)
	if err != nil {
		return "", "", false
	}
	for _, m := range methods {
		if m.ID == id && m.Kind == method {
			return m.Subject, method, true
		}
	}
	// Older sessions did not retain method IDs. Only the exact same subject
	// may serve as the fallback, never another linked method.
	if id == 0 {
		m, found, err := s.store.LookupSignIn(method, person)
		if err == nil && found && m.Address == person {
			return person, method, true
		}
	}
	return "", "", false
}

func demoClaimBrowserCopy() map[string]string {
	return map[string]string{
		"heading": demoClaimUX02, "emailHint": demoClaimUX05, "emailWorking": demoClaimUX07,
		"keymailHeading": demoClaimUX10, "keymailIntro": demoClaimUX11, "keymailDetail": demoClaimUX12,
		"keymailContinue": demoClaimUX13, "keymailWorking": demoClaimUX14, "changeEmail": demoClaimUX15,
		"codeHeading": demoClaimUX16, "codeWorking": demoClaimUX20, "codeRecovery": demoClaimUX21, "changeAddress": demoClaimUX22,
		"accountsHeading": demoClaimUX24, "accountsLabel": demoClaimUX26, "selectWorking": demoClaimUX34,
		"copyingDetail": demoClaimUX38, "startingDetail": demoClaimUX40,
		"completeDetail": demoClaimUX44, "keepGoing": demoClaimUX47, "agentHeading": demoClaimUX48, "agentDetail": demoClaimUX49,
		"cliHeading": demoClaimUX52, "failureHeading": demoClaimUX61,
		"expiredHeading": demoClaimUX72, "newDemo": demoClaimUX74, "newDemoLine": demoClaimUX75,
		"keptHeading": demoClaimUX77, "consoleSignin": demoClaimUX80, "opening": demoClaimOpening,
		"expired":             demoClaimExpired,
		"kept":                demoClaimAlreadyKept,
		"takenDown":           demoClaimTakenDown,
		"invalid":             demoClaimLinkBroken,
		"unavailableAccounts": demoClaimUnavailableAccounts,
		"saved":               demoClaimSaved,
		"oldAddress":          demoClaimOldAddress,
		"copying":             demoClaimCopying,
		"starting":            demoClaimStarting,
		"done":                demoClaimDone,
		"pollFailed":          demoClaimPollFailed,
		"resuming":            demoClaimResuming,
		"back":                demoClaimBack,
		"noAccounts":          demoClaimNoEligibleAccount,
		"title":               demoClaimPageTitle,
		"missing":             demoClaimIntentExpired,
		"failed":              demoClaimExchangeFailed,
		"noscript":            demoClaimNeedsScript,
		"identity":            demoClaimIdentityLabel,
		"email":               demoClaimEmailLabel,
		"emailIntro":          demoClaimEmailIntro,
		"codeIntro":           demoClaimCodeIntro,
		"signinPrompt":        demoClaimSigninPrompt,
		"cliCommandLabel":     demoClaimCLICommandLabel,
		"copy":                demoClaimCopy,
		"copied":              demoClaimCopied,
		"continue":            demoClaimEmailContinue,
		"code":                demoClaimCodeLabel,
		"prove":               demoClaimCodeConfirm,
		"sent":                demoClaimEmailSent,
		"signin":              demoClaimSignin,
		"choose":              demoClaimChooseAccount,
		"new":                 demoClaimNewAccount,
		"confirm":             demoClaimConfirm,
		"reload":              demoClaimReload,
		"complete":            demoClaimComplete,
		"stopping":            demoClaimStopping,
		"aborted":             demoClaimAborted,
		"disabled":            demoClaimUnavailable,
		"footerTerms":         demoClaimFooterTerms,
		"footerAbuse":         demoClaimFooterAbuse,
		"searchLabel":         demoClaimSearchLabel,
		"searchEmpty":         demoClaimSearchEmpty,
		"progressLabel":       demoClaimProgressLabel,
		"elapsed":             demoClaimElapsed,
		"stuckHeading":        demoClaimStuckHeading,
		"stuckDetail":         demoClaimStuckDetail,
		"stuckAction":         demoClaimStuckAction,
		"finishingHeading":    demoClaimFinishingHeading,
		"finishingDetail":     demoClaimFinishingDetail,
		"openConsole":         demoClaimOpenConsole,
		"opensNewTab":         demoClaimOpensNewTab,
		// Rotating lines travel as one attribute each, a line per hint.
		"hintsCopying":  strings.Join(demoClaimHintsCopying, "\n"),
		"hintsStarting": strings.Join(demoClaimHintsStarting, "\n"),
	}
}

func demoClaimCanCreate(a Account) bool { return a.Role == RoleOwner || a.Role == RoleMember }

func (s *Server) demoClaimBrowserProofError(w http.ResponseWriter, err error) {
	if errors.Is(err, errDemoClaimSignupBusy) {
		s.demoClaimBrowserError(w, 429, demoClaimSignupBusy)
		return
	}
	if errors.Is(err, errPersonSuspended) {
		s.demoClaimBrowserError(w, http.StatusForbidden, operatorCopy["signin.off"])
		return
	}
	s.demoClaimBrowserError(w, 401, demoClaimBadProof)
}

func (s *Server) demoClaimBrowserAccountError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrDemoToken):
		s.demoClaimBrowserError(w, 401, demoClaimIntentExpired)
	case errors.Is(err, errDemoClaimAccount):
		http.NotFound(w, r)
	case errors.Is(err, errPersonSuspended):
		s.demoClaimBrowserError(w, http.StatusForbidden, operatorCopy["signin.off"])
	case errors.Is(err, errSuspended):
		s.demoClaimBrowserError(w, http.StatusForbidden, operatorCopy["off.account"])
	case isPlanCap(err):
		s.demoClaimBrowserError(w, 409, demoClaimAccountCap)
	case errors.Is(err, errSignupsClosed):
		s.demoClaimBrowserError(w, 403, copyText("closed.demo"))
	case errors.Is(err, errDemoClaimPlacement):
		s.demoClaimBrowserError(w, 409, demoClaimPlacement)
	case errors.Is(err, errAppRegionsPending):
		s.demoClaimBrowserError(w, 503, msgAppRegionsPending)
	case errors.Is(err, ErrDemoBusy):
		s.demoClaimBrowserError(w, 409, demoClaimPending)
	default:
		s.demoClaimBrowserError(w, 503, demoClaimReserveFailed)
	}
}

func (s *Server) continueDemoClaimKeymail(w http.ResponseWriter, r *http.Request) {
	// Discovery is not proof; the OAuth session supplies the actual identity.
	flow := s.requestFlow(r)
	if flow == "" {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return
	}
	s.continueKeymailSignin(w, r, flow, "/demo/claim")
}

// demoClaimConsoleURL is the claimed app's console page, only when the
// current session can open it: the signed-in person is a member (any role,
// as the console's app pages ask) of the destination account and the app
// exists there. The claim's status cookie shows progress and the live
// address; it never establishes console access.
func (s *Server) demoClaimConsoleURL(address string, acct *Account, app string) string {
	if address == "" || acct == nil {
		return ""
	}
	if role, err := s.store.Role(acct.ID, address); err != nil || role == "" {
		return ""
	}
	if has, err := s.store.HasAppIn(acct.ID, app); err != nil || !has {
		return ""
	}
	return "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app)
}

// demoClaimSearchFrom is the list length above which the picker offers a
// search box: past it the list no longer fits a phone screen.
const demoClaimSearchFrom = 6

// Room is a GET-only hint. Reservation still checks under its account lock.
// Reason is the status chip of an account that cannot take the demo (empty
// when it can); Room is the chip of one that can, when it was counted.
// Status and StatusClass are the chip the row shows, Note a short muted line
// for an ineligible row, and Usage the running count, never the "unlimited"
// sentinel.
type demoClaimAccountChoice struct {
	Sqid, Name, Plan, Room, Reason, Button string
	Status, StatusClass, Note, Usage       string
	Used, Limit                            int
}

// demoClaimUsageText is the row's running figure: "3 of 5 running" under a
// cap, "17 running" when the plan has none (sponsorMost, as the billing page
// treats it). A zero limit (not counted) shows nothing.
func demoClaimUsageText(used, limit int) string {
	switch {
	case limit <= 0:
		return ""
	case int64(limit) >= sponsorMost:
		return fmt.Sprintf(demoClaimUsage, used)
	default:
		return fmt.Sprintf(demoClaimUsageOf, used, limit)
	}
}

func (s *Server) demoClaimAccountView(ctx context.Context, a Account, count bool) demoClaimAccountChoice {
	c := s.demoClaimAccountCount(ctx, a, count)
	c.Usage = demoClaimUsageText(c.Used, c.Limit)
	switch {
	case c.Reason == demoClaimRoleDenied:
		// The plan does not matter to someone who cannot add apps.
		c.Plan = ""
		c.Status, c.StatusClass, c.Note = c.Reason, "chip-env", demoClaimRoleDeniedNote
	case c.Reason != "":
		c.Status, c.StatusClass = c.Reason, "chip-stale"
	case c.Room != "":
		c.Status, c.StatusClass = c.Room, "chip-health-ok"
	}
	return c
}

func (s *Server) demoClaimAccountCount(ctx context.Context, a Account, count bool) demoClaimAccountChoice {
	c := demoClaimAccountChoice{Sqid: a.Sqid, Name: a.Name, Button: fmt.Sprintf(demoClaimKeepIn, a.Name)}
	if !demoClaimCanCreate(a) {
		c.Reason = demoClaimRoleDenied
	}
	if cat := s.cfg.PlanCatalog; cat != nil && !s.store.planExempt(a.ID) {
		name := cat.DefaultPlan
		row, err := s.store.AccountPlan(a.ID)
		if err == nil {
			if row != nil {
				name = row.Plan
			}
			c.Plan = cat.DisplayName(name)
		}
	}
	if !count || c.Reason != "" || ctx.Err() != nil {
		return c
	}
	limits, err := s.EffectiveLimits(&a)
	if err != nil || limits == nil {
		return c
	}
	n, err := s.runningThings(ctx, &a)
	if err != nil || ctx.Err() != nil {
		return c
	}
	c.Used, c.Limit = n, limits.RunningThings
	// A claim brings one app and its instance: one place (placesUsed).
	if n >= limits.RunningThings {
		c.Reason = demoClaimFull
	} else {
		c.Room = demoClaimHasRoom
	}
	return c
}

type claimSourceStep struct{ ID, Label, Instruction, Command string }

func sourceShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func claimSourceSteps(app, sqid, origin string) []claimSourceStep {
	a, c, o := sourceShellQuote(app), sourceShellQuote(sqid), sourceShellQuote(origin)
	return []claimSourceStep{
		{"claim-cli-command", "Sign in", "Sign in to the console with the CLI.", "carlos auth login --console " + o},
		{"claim-source-command", "Fetch the source", "Download the saved source and unpack it into a new folder.", "carlos apps source pull --console " + o + " --account-id " + c + " --app " + a + "\nmkdir " + a + "\ntar --no-same-owner --no-same-permissions -xzf " + sourceShellQuote(app+"-source.tar.gz") + " -C " + a + "\ncd " + a},
		{"claim-deploy-command", "Deploy changes", "Inspect and edit the source, then build and deploy changes to this app.", "CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false -o app .\ncarlos deploy --console " + o + " --account-id " + c + " --app " + a + " --channel edge --kind binary --target linux-arm64 --version v1 --swap hold --no-assets ./app"},
	}
}
