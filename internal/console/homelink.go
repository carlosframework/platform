package console

// The home side of a linked deployment (linked deployments spec §5.1-§5.3,
// §6.2 home shapes, §6.3): this console, on a deployment someone runs
// themselves, links to a serving console (Carloku) and publishes its apps
// through it.
//
// The doors are /api/cli/link*, behind the gate `carlos system` uses
// (apiSystemRoller: the ops account's owner or a system operator), because
// a link speaks for the whole deployment. The state lives in this
// deployment's registry (registry/homelink.go), where the home agent reads
// it: the link (with its credential, which no door here returns and nothing
// logs) and the published set.
//
// Order is the guard (§6.3): publish records the app at home only after the
// serving console has taken it, and unpublish drops it from the home set
// before telling the serving console, so a request for an app that is being
// taken down is refused at home from the moment the operator asks.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// homeLinkState is the home console's in-process link state.
type homeLinkState struct {
	// ops serializes the doors that change the link or the published set,
	// the replacement of the link request in flight, and the background
	// poll's save, so no two of them interleave their serving-console call
	// and their registry write, and only the current request can save.
	ops sync.Mutex

	mu sync.Mutex // guards start
	// start is the link request in flight (or the last one that failed),
	// reported by GET /api/cli/link until a link is saved. Replaced only
	// with ops held.
	start *homeLinkStart

	// beforeSave, when non-nil, is called by an approved poll with its
	// request's sequence just before it takes ops to save. Tests only: the
	// barrier that supersedes a request at the last moment.
	beforeSave func(seq uint64)

	// beforeRotateClear, when non-nil, is called by a status whose serving
	// call confirmed a pending rotation, just before it takes ops to clear
	// the flag. Tests only: the barrier that lets a later rotation land
	// in between.
	beforeRotateClear func()

	// pollEvery, when non-zero, replaces the serving console's poll
	// interval. Tests only.
	pollEvery time.Duration
	// polls counts the background polls, so a test can wait for them.
	polls sync.WaitGroup
}

// homeLinkStart is one link request this console opened.
type homeLinkStart struct {
	seq    uint64
	failed string // the deck refusal it ended with; "" while pending
	cancel context.CancelFunc
}

// homeLinkStartSeq numbers link requests, so a superseded poll never
// reports into a newer one.
var homeLinkStartSeq struct {
	sync.Mutex
	n uint64
}

// homeLinkRegistry is this console's registry, where the link is kept.
// It answers the doors' 503 itself when there is none or it cannot be
// opened.
func (s *Server) homeLinkRegistry(w http.ResponseWriter) (consoleRegistry, bool) {
	if s.cfg.Registry == "" {
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkNoRegistry)
		return nil, false
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: home link: registry: %v", err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return nil, false
	}
	return reg, true
}

// homeLinkHeld reads the link, answering 409 LD-C42 when there is none and
// 503 when it cannot be read.
func (s *Server) homeLinkHeld(w http.ResponseWriter, reg consoleRegistry) (*registry.HomeLink, bool) {
	l, err := reg.HomeLink()
	if err != nil {
		log.Printf("console: home link: read: %v", err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return nil, false
	}
	if l == nil {
		jsonError(w, http.StatusConflict, copyLD42)
		return nil, false
	}
	return l, true
}

// homeLinkServingFailed answers a failed serving-console call. A refused
// credential (401 or 403) is the 502 LD-C49, which names the recovery
// (remove --local); the home's own 401 would read as the operator's
// credential refused. Another 4xx is passed through with its message (the
// name taken, a cap, the rate limit). A 5xx, a redirect or no answer is a
// 502.
func homeLinkServingFailed(w http.ResponseWriter, console string, err error) {
	var se *linkServingError
	switch {
	case errors.As(err, &se) && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden):
		jsonError(w, http.StatusBadGateway, linkCopy(copyLD49, "console", console))
	case errors.As(err, &se) && se.Status >= 400 && se.Status < 500 && se.Msg != "":
		jsonError(w, se.Status, se.Msg)
	case errors.As(err, &se) && se.Msg != "":
		jsonError(w, http.StatusBadGateway, se.Msg)
	case errors.As(err, &se):
		jsonError(w, http.StatusBadGateway, linkCopy(copyHomeLinkServingStatus, "console", console, "status", strconv.Itoa(se.Status)))
	default:
		log.Printf("console: home link: %s: %v", console, err)
		jsonError(w, http.StatusBadGateway, linkCopy(copyHomeLinkUnreachable, "console", console))
	}
}

// homeLinkContext is the context a mutating serving call runs on: it
// ignores the operator's disconnect, so a call the serving console may
// already have acted on is always followed by the home's own write.
// linkClient bounds it.
func homeLinkContext(r *http.Request) context.Context {
	return context.WithoutCancel(r.Context())
}

// homeLinkPublicURL is a published app's public address, derived as the
// serving console derives it (apexHost): "" when the link has no apps
// domain.
func homeLinkPublicURL(l *registry.HomeLink, name string) string {
	if l.AppsDomain == "" || l.Account == "" {
		return ""
	}
	return "https://" + name + "." + l.Account + "." + strings.ToLower(l.AppsDomain)
}

// handleAPIHomeLinkStart is POST /api/cli/link/start {"to", "name"}: open a
// link request on the serving console and poll it in the background until
// it is decided; GET /api/cli/link reports how it ended.
func (s *Server) handleAPIHomeLinkStart(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	var req struct {
		To   string `json:"to"`
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	base, ok := servingConsoleURL(req.To)
	if !ok {
		jsonError(w, http.StatusBadRequest, linkCopy(copyHomeLinkBadURL, "console", req.To))
		return
	}
	reg, ok := s.homeLinkRegistry(w)
	if !ok {
		return
	}
	if err := registry.CheckCredentialFile(s.cfg.Registry); err != nil {
		log.Printf("console: home link: %v", err)
		jsonError(w, http.StatusConflict, copyHomeLinkRegistryReadable)
		return
	}
	if !s.homeLinkNotHeld(w, reg) {
		return
	}
	name := cleanLabel(req.Name)
	if name == "" {
		name = cleanLabel(s.consoleName())
	}
	c := newLinkClient(base, "")
	start, err := c.Start(r.Context(), name, name)
	if err != nil {
		homeLinkServingFailed(w, base, err)
		return
	}
	// A console that predates links takes the request as a person's login
	// and answers without the purpose: approving that would hand a person
	// credential to this deployment.
	if start.Purpose != cliPurposeLink || start.DeviceCode == "" || start.UserCode == "" {
		jsonError(w, http.StatusBadGateway, linkCopy(copyLD37, "console", base))
		return
	}
	// The request replaces the one in flight under ops, after checking
	// again that no link was saved while the serving console answered: a
	// poll saves only while its request is the current one (homeLinkSave),
	// so the two never cross.
	s.homeLink.ops.Lock()
	if !s.homeLinkNotHeld(w, reg) {
		s.homeLink.ops.Unlock()
		return
	}
	s.homeLinkPollStart(base, start)
	s.homeLink.ops.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{
		"verification_uri": start.VerificationURI,
		"user_code":        start.UserCode,
	})
}

// homeLinkNotHeld answers 409 LD-C41 when this deployment already holds a
// link (503 when that cannot be read), and reports whether it holds none.
func (s *Server) homeLinkNotHeld(w http.ResponseWriter, reg consoleRegistry) bool {
	l, err := reg.HomeLink()
	if err != nil {
		log.Printf("console: home link: read: %v", err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return false
	}
	if l != nil {
		jsonError(w, http.StatusConflict, linkCopy(copyLD41, "account", l.Account, "console", l.ServingURL))
		return false
	}
	return true
}

// homeLinkPollStart records start as the request in flight, superseding an
// earlier one, and polls it in the background. The caller holds ops.
func (s *Server) homeLinkPollStart(base string, start *linkStartAnswer) {
	homeLinkStartSeq.Lock()
	homeLinkStartSeq.n++
	seq := homeLinkStartSeq.n
	homeLinkStartSeq.Unlock()

	expires := time.Duration(start.ExpiresIn) * time.Second
	if expires <= 0 || expires > time.Hour {
		expires = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), expires+linkClientTimeout)
	s.homeLink.mu.Lock()
	if old := s.homeLink.start; old != nil && old.cancel != nil {
		old.cancel()
	}
	s.homeLink.start = &homeLinkStart{seq: seq, cancel: cancel}
	s.homeLink.mu.Unlock()

	every := time.Duration(start.Interval) * time.Second
	if every < time.Second {
		every = time.Second
	}
	if s.homeLink.pollEvery > 0 {
		every = s.homeLink.pollEvery
	}
	deadline := time.Now().Add(expires)
	s.homeLink.polls.Add(1)
	go func() {
		defer s.homeLink.polls.Done()
		defer cancel()
		failed := s.homeLinkPoll(ctx, seq, base, start.DeviceCode, every, deadline)
		s.homeLink.mu.Lock()
		defer s.homeLink.mu.Unlock()
		cur := s.homeLink.start
		if cur == nil || cur.seq != seq {
			return // superseded
		}
		if failed == "" {
			s.homeLink.start = nil
			return
		}
		cur.failed = failed
	}()
}

// homeLinkPoll polls the serving console until the request is decided or
// deadline passes, and saves an approved link. It returns "" once the link
// is saved, else the deck refusal it ended with. A poll that fails to get an
// answer is tried again on the next tick.
func (s *Server) homeLinkPoll(ctx context.Context, seq uint64, base, deviceCode string, every time.Duration, deadline time.Time) string {
	c := newLinkClient(base, "")
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return linkCopy(copyLD40, "console", base)
		case <-t.C:
		}
		if time.Now().After(deadline) {
			return linkCopy(copyLD40, "console", base)
		}
		ans, err := c.Poll(ctx, deviceCode)
		if err != nil {
			continue
		}
		switch ans.Status {
		case CLIAuthPending:
			continue
		case CLIAuthDenied:
			return copyLD39
		case CLIAuthExpired, CLIAuthUnknown:
			return copyLD40
		case CLIAuthApproved:
			return s.homeLinkSave(seq, base, ans)
		}
	}
}

// homeLinkSave stores the approved link of request seq. It refuses an
// answer that is not a link's, or lacks the link ID, the account or an
// https tunnel address (LD-C38): nothing is saved, and the credential is
// dropped. With ops held it saves only while seq is still the request in
// flight: a request superseded at any moment before (its replacement also
// holds ops) saves nothing, and its credential is dropped.
func (s *Server) homeLinkSave(seq uint64, base string, ans *linkPollAnswer) string {
	if ans.Purpose != cliPurposeLink || ans.Token == "" || !registry.ValidLinkID(ans.LinkID) ||
		ans.Account == "" || !homeLinkTunnelURL(ans.TunnelURL) {
		return linkCopy(copyLD38, "console", base)
	}
	if s.homeLink.beforeSave != nil {
		s.homeLink.beforeSave(seq)
	}
	s.homeLink.ops.Lock()
	defer s.homeLink.ops.Unlock()
	s.homeLink.mu.Lock()
	current := s.homeLink.start != nil && s.homeLink.start.seq == seq
	s.homeLink.mu.Unlock()
	if !current {
		log.Printf("console: home link %s: not saved: its request was superseded", ans.LinkID)
		return copyHomeLinkSaveFailed // reported nowhere: the poll's own seq check drops it
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: home link %s: registry: %v", ans.LinkID, err)
		return copyHomeLinkSaveFailed
	}
	if l, err := reg.HomeLink(); err != nil || l != nil {
		// Linked meanwhile by another request, or unreadable: this
		// approval is not kept.
		log.Printf("console: home link %s: not saved: held %v, %v", ans.LinkID, l != nil, err)
		return copyHomeLinkSaveFailed
	}
	if err := reg.PutHomeLink(registry.HomeLink{ID: ans.LinkID, ServingURL: base, TunnelURL: ans.TunnelURL,
		Token: ans.Token, Account: ans.Account, AppsDomain: ans.AppsDomain, CreatedAt: time.Now()}); err != nil {
		log.Printf("console: home link %s: save: %v", ans.LinkID, err)
		return copyHomeLinkSaveFailed
	}
	// The request is over the moment the link is saved: clear it here,
	// under ops as the save, so GET /api/cli/link never answers linked
	// together with a pending start (#897). The poll's own clear after it
	// returns then finds nothing. Lock order: ops, then mu, as everywhere.
	s.homeLink.mu.Lock()
	if cur := s.homeLink.start; cur != nil && cur.seq == seq {
		s.homeLink.start = nil
	}
	s.homeLink.mu.Unlock()
	log.Printf("console: home link %s: linked to %s on %s", ans.LinkID, ans.Account, base)
	return ""
}

// homeLinkTunnelURL reports whether raw is an https URL with a host: the
// only address the home agent dials with the credential.
func homeLinkTunnelURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// homeLinkWire is GET /api/cli/link.
type homeLinkWire struct {
	Linked  bool   `json:"linked"`
	Console string `json:"console,omitempty"`
	Account string `json:"account,omitempty"`
	// Name is the home's name as the serving console holds it; "" when the
	// serving console could not be asked.
	Name string `json:"name,omitempty"`
	// Box is the box whose agent claimed the link ("" until one has), and
	// State that agent's tunnel state.
	Box   string            `json:"box"`
	State string            `json:"state"`
	Apps  []homeLinkAppWire `json:"apps"`
	// Revocation is "pending" while a remove waits for the serving console
	// to cut the connection.
	Revocation string `json:"revocation,omitempty"`
	// KeyRevocation is "pending" while the last key rotation waits for the
	// serving console's hub to stop accepting the old key.
	KeyRevocation string `json:"key_revocation,omitempty"`
	// ServingError says why the serving console could not be asked.
	ServingError string             `json:"serving_error,omitempty"`
	Start        *homeLinkStartWire `json:"start,omitempty"`
}

type homeLinkAppWire struct {
	App         string `json:"app"`
	HomeAccount string `json:"home_account"`
	HomeApp     string `json:"home_app"`
	URL         string `json:"url"`
}

// homeLinkStartWire is a link request not yet saved: "pending", or
// "failed" with the refusal it ended with.
type homeLinkStartWire struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// handleAPIHomeLinkStatus is GET /api/cli/link: the link, the box that
// dials it and its state, and each published app with its URL. The serving
// console is asked for the home's name and the URLs it holds, briefly; when
// it cannot be, the URLs are derived here and ServingError says why.
func (s *Server) handleAPIHomeLinkStatus(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	reg, ok := s.homeLinkRegistry(w)
	if !ok {
		return
	}
	// The request is read before the link. homeLinkSave saves the link,
	// then clears the request: read in this order, a request found gone
	// means the link is already saved, so the answer is never "not linked,
	// no request" in the middle of a save (the CLI's wait would call that
	// lost), and a linked answer carries no request.
	out := homeLinkWire{Apps: []homeLinkAppWire{}}
	s.homeLink.mu.Lock()
	start := s.homeLink.start
	if start != nil {
		out.Start = &homeLinkStartWire{Status: "pending"}
		if start.failed != "" {
			out.Start = &homeLinkStartWire{Status: "failed", Error: start.failed}
		}
	}
	s.homeLink.mu.Unlock()
	l, err := reg.HomeLink()
	if err != nil {
		log.Printf("console: home link: read: %v", err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return
	}
	if l != nil {
		out.Start = nil
	}
	if l == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	apps, err := reg.HomeLinkApps()
	if err != nil {
		log.Printf("console: home link: published set: %v", err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return
	}
	out.Linked, out.Console, out.Account, out.Box, out.State = true, l.ServingURL, l.Account, l.BoxLabel, l.State
	if l.UnlinkPending {
		out.Revocation = "pending"
	}
	urls := map[string]string{}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	served := false
	if st, err := newLinkClient(l.ServingURL, l.Token).Status(ctx); err != nil {
		out.ServingError = homeLinkServingSentence(l.ServingURL, err)
		if l.RotatePending {
			out.KeyRevocation = "pending"
		}
	} else {
		served = true
		out.Name = st.Name
		for _, p := range st.Publications {
			urls[p.App] = p.URL
		}
		// The serving console answers a link door only after syncing the
		// link's channel (linkRoute), so this answer, with the key read
		// above, is that rotation applied: the hub registry no longer holds
		// the key before it.
		if l.RotatePending {
			if s.homeLink.beforeRotateClear != nil {
				s.homeLink.beforeRotateClear()
			}
			s.homeLinkConfirmRotation(reg, l)
		}
	}
	// The serving console's URL is the app's URL: it applies its own
	// deployment's rules (an account subdomain makes it the name URL, which
	// this console cannot see). When the status call failed there is none
	// to show, and the serving error above says why; deriving a sqid URL
	// here would show an address the serving console no longer gives.
	for _, a := range apps {
		u := urls[a.Name]
		if u == "" && served {
			u = homeLinkPublicURL(l, a.Name)
		}
		out.Apps = append(out.Apps, homeLinkAppWire{App: a.Name, HomeAccount: a.HomeAccount, HomeApp: a.HomeApp, URL: u})
	}
	writeJSON(w, http.StatusOK, out)
}

// homeLinkConfirmRotation clears the pending rotation l read, now that a
// serving call made with its key succeeded. The clear names that rotation
// (l.RotateGen), so a later rotation, saved since l was read, keeps its own
// flag; and it runs under ops, so it never interleaves with a rotation's
// serving call and save. A failed clear leaves the flag set, and the next
// status that reaches the serving console clears it.
func (s *Server) homeLinkConfirmRotation(reg consoleRegistry, l *registry.HomeLink) {
	s.homeLink.ops.Lock()
	defer s.homeLink.ops.Unlock()
	if _, err := reg.ClearHomeLinkRotatePending(l.ID, l.RotateGen); err != nil {
		log.Printf("console: home link %s: clear rotation %d: %v", l.ID, l.RotateGen, err)
	}
}

// homeLinkServingSentence is homeLinkServingFailed's sentence, for a status
// that reports it rather than failing.
func homeLinkServingSentence(console string, err error) string {
	var se *linkServingError
	switch {
	case errors.As(err, &se) && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden):
		return linkCopy(copyLD49, "console", console)
	case errors.As(err, &se) && se.Msg != "":
		return se.Msg
	case errors.As(err, &se):
		return linkCopy(copyHomeLinkServingStatus, "console", console, "status", strconv.Itoa(se.Status))
	}
	return linkCopy(copyHomeLinkUnreachable, "console", console)
}

// handleAPIHomeLinkPublish is POST /api/cli/link/publications {"account",
// "app", "name"}: publish a home app through the link under name (default
// the app's own name).
func (s *Server) handleAPIHomeLinkPublish(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	var req struct {
		Account string `json:"account"`
		App     string `json:"app"`
		Name    string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	app := normalizeAppName(req.App)
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = app
	}
	reg, ok := s.homeLinkRegistry(w)
	if !ok {
		return
	}
	// The sign-in shape lock, shared, before the link's mutex and held
	// through the publication: a protected app is not published through
	// a link (spec §4).
	sh, unhold := s.holdSigninShape()
	defer unhold()
	s.homeLink.ops.Lock()
	defer s.homeLink.ops.Unlock()
	l, ok := s.homeLinkHeld(w, reg)
	if !ok {
		return
	}
	acct, ok := s.homeLinkAppAccount(w, strings.TrimSpace(req.Account), app)
	if !ok {
		return
	}
	if s.refuseSuspended(w, r, acct, app) {
		return
	}
	if ref := s.refuseIfSigninProtected(r.Context(), sh, acct, app); ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	host, ok := s.homeLinkAppHost(w, reg, acct, app)
	if !ok {
		return
	}
	ctx := homeLinkContext(r)
	public, publicURL, created, err := newLinkClient(l.ServingURL, l.Token).Publish(ctx, name)
	if err != nil {
		homeLinkServingFailed(w, l.ServingURL, err)
		return
	}
	if err := reg.PutHomeLinkApp(registry.HomeLinkApp{Name: public, HomeAccount: acct.Sqid, HomeApp: app, HomeHost: host}); err != nil {
		log.Printf("console: home link %s: record %s: %v", l.ID, public, err)
		jsonError(w, http.StatusInternalServerError, linkCopy(copyHomeLinkPublishSaveFailed, "app", public, "console", l.ServingURL))
		return
	}
	log.Printf("console: home link %s: published %s/%s as %s", l.ID, acct.Sqid, app, public)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	if publicURL == "" {
		publicURL = homeLinkPublicURL(l, public)
	}
	writeJSON(w, status, map[string]string{"app": public, "url": publicURL, "home_account": acct.Sqid, "home_app": app})
}

// homeLinkAppAccount resolves the account a publish names (by sqid or
// name, deployment-wide: the gate is the deployment's operator) and checks
// it holds app. With no account named, the one account holding app is
// taken.
func (s *Server) homeLinkAppAccount(w http.ResponseWriter, seg, app string) (*Account, bool) {
	accts, err := s.store.Accounts()
	if err != nil {
		log.Printf("console: home link: accounts: %v", err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return nil, false
	}
	var candidates []*Account
	if seg != "" {
		candidates = matchAccounts(accts, seg)
		if len(candidates) > 1 {
			alts := make([]string, len(candidates))
			for i, m := range candidates {
				alts[i] = m.Sqid + " (" + strconv.Quote(m.Name) + ")"
			}
			jsonError(w, http.StatusConflict, mainGateCopy().ambiguous(seg, strings.Join(alts, ", ")))
			return nil, false
		}
	} else {
		for i := range accts {
			candidates = append(candidates, &accts[i])
		}
	}
	var holders []*Account
	for _, a := range candidates {
		has, err := s.store.HasAppIn(a.ID, app)
		if err != nil {
			log.Printf("console: home link: app %s in %s: %v", app, a.Sqid, err)
			jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
			return nil, false
		}
		if has {
			holders = append(holders, a)
		}
	}
	switch {
	case len(holders) == 1:
		return holders[0], true
	case seg != "":
		jsonError(w, http.StatusNotFound, linkCopy(copyLD43, "app", app, "account", seg))
	case len(holders) == 0:
		jsonError(w, http.StatusNotFound, linkCopy(copyHomeLinkNoSuchApp, "app", app))
	default:
		jsonError(w, http.StatusConflict, linkCopy(copyHomeLinkAmbiguousApp, "app", app))
	}
	return nil, false
}

// homeLinkAppHost resolves where the home app is served: its primary ready
// instance route (a non-platform row first, then host order). It refuses a
// static site (slice 2), an app with a password gate or an import hold on
// any instance route (slice 1 carries neither through a link), and an app
// with no ready instance route.
func (s *Server) homeLinkAppHost(w http.ResponseWriter, reg consoleRegistry, acct *Account, app string) (string, bool) {
	routes, err := reg.List() // host order
	if err != nil {
		log.Printf("console: home link: routes: %v", err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return "", false
	}
	var instances []registry.Route
	static := false
	for _, rt := range routes {
		if rt.App != app || release.RouteAccount(rt) != acct.Sqid || rt.IsForward() {
			continue
		}
		switch rt.Kind {
		case "instance":
			instances = append(instances, rt)
		case "static":
			static = true
		}
	}
	if len(instances) == 0 && static {
		jsonError(w, http.StatusConflict, linkCopy(copyLD44, "app", app))
		return "", false
	}
	for _, rt := range instances {
		if rt.Gate != "" {
			jsonError(w, http.StatusConflict, linkCopy(copyLD45, "app", app))
			return "", false
		}
		if rt.ImportGate != "" {
			jsonError(w, http.StatusConflict, linkCopy(copyLD46, "app", app))
			return "", false
		}
	}
	host := ""
	for _, platform := range []bool{false, true} {
		for _, rt := range instances {
			if host == "" && rt.Platform == platform && rt.Status == "ready" {
				host = rt.Host
			}
		}
	}
	if host == "" {
		jsonError(w, http.StatusConflict, linkCopy(copyLD47, "app", app))
		return "", false
	}
	return host, true
}

// handleAPIHomeLinkUnpublish is DELETE /api/cli/link/publications/{name}:
// drop the name from the home set first (so home refuses it from the next
// request, and the agent replaces the connection), then take it off the
// serving console. A name no longer in the home set but still held by the
// serving console (an unpublish interrupted between the two) is taken off
// there; a name neither holds is LD-C48.
func (s *Server) handleAPIHomeLinkUnpublish(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	// As the serving console's publish does: a name is published lower
	// case, so "Blog" unpublishes blog.
	name := normalizeAppName(r.PathValue("name"))
	reg, ok := s.homeLinkRegistry(w)
	if !ok {
		return
	}
	s.homeLink.ops.Lock()
	defer s.homeLink.ops.Unlock()
	l, ok := s.homeLinkHeld(w, reg)
	if !ok {
		return
	}
	deleted, err := reg.DeleteHomeLinkApp(name)
	if err != nil {
		log.Printf("console: home link %s: unpublish %s: %v", l.ID, name, err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return
	}
	c := newLinkClient(l.ServingURL, l.Token)
	ctx := homeLinkContext(r)
	publicURL := homeLinkPublicURL(l, name)
	if !deleted {
		st, err := c.Status(ctx)
		if err != nil {
			homeLinkServingFailed(w, l.ServingURL, err)
			return
		}
		held := false
		for _, p := range st.Publications {
			if p.App == name {
				held, publicURL = true, p.URL
			}
		}
		if !held {
			jsonError(w, http.StatusNotFound, linkCopy(copyLD48, "app", name))
			return
		}
	}
	if err := c.Unpublish(ctx, name); err != nil {
		homeLinkServingFailed(w, l.ServingURL, err)
		return
	}
	log.Printf("console: home link %s: unpublished %s", l.ID, name)
	writeJSON(w, http.StatusOK, map[string]string{"app": name, "url": publicURL})
}

// handleAPIHomeLinkRotate is POST /api/cli/link/rotate: replace the link
// credential on the serving console, then here. If the new one cannot be
// saved here, the old one is already dead there: the answer is LD-C49,
// whose recovery (remove --local, then unlink on the Fleet tab) is the way
// out. When the serving console says the old key's revocation is pending
// (its hub may still accept it), the answer says so too, 200 {"rotated",
// "revocation":"pending", "console"}, and the link keeps the flag until a
// later serving call shows the change applied (handleAPIHomeLinkStatus).
func (s *Server) handleAPIHomeLinkRotate(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	reg, ok := s.homeLinkRegistry(w)
	if !ok {
		return
	}
	s.homeLink.ops.Lock()
	defer s.homeLink.ops.Unlock()
	l, ok := s.homeLinkHeld(w, reg)
	if !ok {
		return
	}
	tok, pending, err := newLinkClient(l.ServingURL, l.Token).Rotate(homeLinkContext(r))
	if err != nil {
		homeLinkServingFailed(w, l.ServingURL, err)
		return
	}
	// The new key and the pending flag in one write, kept in the link's
	// row so a restarted console still reports the rotation. When it
	// fails, neither was saved: the serving console holds a key this one
	// does not, so the answer is the link's recovery, never a success.
	if err := reg.RotateHomeLinkKey(l.ID, tok, pending); err != nil {
		log.Printf("console: home link %s: the rotated key (revocation pending=%v) was not saved, nor its flag: %v", l.ID, pending, err)
		jsonError(w, http.StatusInternalServerError, linkCopy(copyHomeLinkRotateNotSaved, "console", l.ServingURL))
		return
	}
	if pending {
		log.Printf("console: home link %s: key rotated; %s has not stopped accepting the old key yet", l.ID, l.ServingURL)
		writeJSON(w, http.StatusOK, map[string]any{"rotated": true, "revocation": "pending", "console": l.ServingURL})
		return
	}
	log.Printf("console: home link %s: key rotated", l.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"rotated": true})
}

// handleAPIHomeLinkRemove is DELETE /api/cli/link: unlink on the serving
// console, then forget the link here. While the serving console answers
// 202 (revoked there, the connection not cut yet) the home keeps the link,
// GET reports the revocation pending, and the next remove tries again.
// With ?local=1 the link is forgotten here without calling the serving
// console: the recovery when that console no longer accepts the
// credential.
func (s *Server) handleAPIHomeLinkRemove(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	reg, ok := s.homeLinkRegistry(w)
	if !ok {
		return
	}
	s.homeLink.ops.Lock()
	defer s.homeLink.ops.Unlock()
	l, ok := s.homeLinkHeld(w, reg)
	if !ok {
		return
	}
	local := r.URL.Query().Get("local") == "1"
	if !local {
		pending, err := newLinkClient(l.ServingURL, l.Token).Remove(homeLinkContext(r))
		if err != nil {
			homeLinkServingFailed(w, l.ServingURL, err)
			return
		}
		if pending {
			// Kept in the link's row, so a restarted console still
			// reports it and the next remove still finishes it.
			if err := reg.SetHomeLinkUnlinkPending(l.ID, true); err != nil {
				log.Printf("console: home link %s: record the pending unlink: %v", l.ID, err)
			}
			writeJSON(w, http.StatusAccepted, map[string]string{
				"revocation": "pending", "message": linkCopy(copyHomeLinkUnlinkPending, "console", l.ServingURL)})
			return
		}
	}
	if err := reg.DeleteHomeLink(); err != nil {
		log.Printf("console: home link %s: forget: %v", l.ID, err)
		jsonError(w, http.StatusServiceUnavailable, copyHomeLinkReadFailed)
		return
	}
	log.Printf("console: home link %s: removed (local %v)", l.ID, local)
	writeJSON(w, http.StatusOK, map[string]any{"account": l.Account, "console": l.ServingURL, "local": local})
}
