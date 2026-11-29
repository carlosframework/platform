package console

// The person's side of linked deployments on the serving console (linked
// deployments spec §5.3, §5.4): the Linked deployments section of the
// account's Fleet tab, its Unlink, and the same two for the CLI
// (GET /api/cli/links/{account}, DELETE /api/cli/links/{account}/{id}).
//
// Every unlink goes through unlink (apilinks.go), the one function the
// link's own DELETE /api/link also runs, so a person's unlink and the
// deployment's own end the same way and can be run again on a link that is
// already revoked. A revoked link keeps its card, marked removing, until
// nothing of it is left: no active channel and no forward row in the hub
// registry, and no apps row naming it. While the registry still holds the
// channel or a forward row the card says the revocation is pending (the
// apps may still answer); after that, only leftover apps rows remain, which
// serve nothing and linkSyncPass removes. A registry that cannot be read
// leaves the card removing with its completion unknown, said as such. A
// removing card still lists its apps, since a pending one's may still
// answer. The person doors offer Unlink on a removing card too, which runs
// the remaining steps again.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// accountLinkCard is one linked deployment as the Fleet tab and the CLI
// list show it.
type accountLinkCard struct {
	ID, Name, CreatedBy string
	CreatedAt           time.Time
	// Reachable and LastSeen are the hub's connection record
	// (registry LinkSeen); they claim nothing when SeenKnown is false.
	Reachable bool
	LastSeen  time.Time
	SeenKnown bool
	// Apps are the link's apps rows; AppsKnown says that read succeeded,
	// so an empty Apps may be shown as "none" (false: "could not be read").
	Apps      []accountLinkApp
	AppsKnown bool
	// Removing: the link is unlinked, and something of it is left (see the
	// file comment). Pending: the registry was read and still holds the
	// link's channel or a forward row, so its apps may still answer.
	// Unknown: the registry could not be read to say either way.
	Removing bool
	Pending  bool
	Unknown  bool
	// The card's sentences, filled from the deck: when and by whom it was
	// linked, and its state line under the reachable chip ("" for none).
	LinkedText string
	StateText  string
}

// accountLinkApp is one published app of a linked deployment.
type accountLinkApp struct {
	Name, URL string
	// Kind is the app's chip: LD-C25 for a home link's app, SH-C22 for a
	// share's (public share spec §4.1).
	Kind string
}

// accountLinksView is the account's linked deployments: the cards, whether
// the console's own read of its links succeeded (Known; false means the
// section says it could not be read, never "none"), the first read that
// failed as a flash (Warn), and the account's linked app names, which the
// Fleet tab keeps out of its platform-app count.
type accountLinksView struct {
	Cards      []accountLinkCard
	Known      bool
	Warn       string
	linkedApps map[string]bool
}

// linkSectionCopy is the Linked deployments section's fixed text.
type linkSectionCopy struct {
	Heading, Intro, Empty, Unreadable            string
	Reachable, NotReachable, AppsHeading, NoApps string
	Kind, Unlink                                 string
}

// linkSection is the section's text for this console: the empty state
// names its own address for carlos link create --to.
func (s *Server) linkSection() linkSectionCopy {
	return linkSectionCopy{
		Heading: copyLD14, Intro: copyLD15, Empty: linkCopy(copyLD16, "console", s.cfg.Origin),
		Unreadable: copyLinksReadFailed,
		Reachable:  copyLD18, NotReachable: copyLD19, AppsHeading: copyLD23, NoApps: copyLD24,
		Kind: copyLD25, Unlink: copyLD26,
	}
}

// accountLinks reads acct's linked deployments: the console's links rows,
// each link's apps rows, and the hub registry's connection record, active
// channels and (for a revoked link) forward rows. Soft-fail like the rest
// of the Fleet tab: a failed read costs what it would have shown, and Warn
// says so.
func (s *Server) accountLinks(ctx context.Context, acct *Account) accountLinksView {
	// Every linked app's address, as the platform shows it (canonical.go),
	// from one namespace listing for the whole tab.
	canon := s.canon(ctx)
	v := accountLinksView{linkedApps: map[string]bool{}}
	warn := func(format string, args ...any) {
		log.Printf("console: linked deployments %s: "+format, append([]any{acct.Sqid}, args...)...)
		v.Warn = copyLinksReadFailed
	}
	links, err := s.store.LinksForAccount(acct.ID)
	if err != nil {
		warn("links: %v", err)
		return v
	}
	v.Known = true
	if len(links) == 0 {
		return v
	}

	var (
		seen        map[string]registry.LinkSeen
		active      map[string]string
		reg         consoleRegistry
		seenOK, act bool
	)
	if r, err := s.linkReg(); err != nil {
		warn("open registry: %v", err)
	} else {
		reg = r
		if seen, err = reg.LinkSeen(); err != nil {
			warn("link seen: %v", err)
		} else {
			seenOK = true
		}
		if active, err = reg.LinkChannelAuth(); err != nil {
			warn("link channels: %v", err)
		} else {
			act = true
		}
	}

	for i := range links {
		l := &links[i]
		read := s.store.LinkedApps
		if s.linkedAppsRead != nil {
			read = s.linkedAppsRead
		}
		apps, appsErr := read(l.ID)
		if appsErr != nil {
			warn("apps of %s: %v", l.ID, appsErr)
		}
		for _, a := range apps {
			v.linkedApps[a.App] = true
		}
		c := accountLinkCard{ID: l.ID, Name: l.Name, CreatedBy: l.CreatedBy, CreatedAt: l.CreatedAt,
			LinkedText: linkCopy(copyLD17, "date", l.CreatedAt.UTC().Format("2 Jan 2006"), "person", l.CreatedBy)}
		if !l.RevokedAt.IsZero() {
			// What the registry still holds of the link: nothing (clear),
			// its channel or a forward row (held), or unknown (a read
			// failed). Only a clear registry and no apps rows end the card.
			regClear, regHeld := false, false
			if reg != nil && act {
				if _, held := active[registry.LinkChannelName(l.ID)]; held {
					regHeld = true
				} else if fwd, err := reg.LinkForwards(l.ID); err != nil {
					warn("forward rows of %s: %v", l.ID, err)
				} else {
					regClear, regHeld = len(fwd) == 0, len(fwd) > 0
				}
			}
			if regClear && appsErr == nil && len(apps) == 0 {
				continue // nothing of it is left: unlinked
			}
			c.Removing, c.Pending, c.Unknown = true, regHeld, !regClear && !regHeld
		}
		c.AppsKnown = appsErr == nil
		kind := copyLD25
		if l.IsShare() {
			kind = copySHC22
		}
		for _, a := range apps {
			c.Apps = append(c.Apps, accountLinkApp{Name: a.App, URL: s.linkAppURL(canon, acct, a.App), Kind: kind})
		}
		if seenOK {
			c.SeenKnown = true
			if st, ok := seen[l.ID]; ok {
				c.Reachable, c.LastSeen = st.Connected, st.At
			}
		}
		switch {
		case c.Pending:
			c.StateText = copyLinkRemovingPending
		case c.Unknown:
			c.StateText = copyLinkRemovingUnknown
		case c.Removing:
			c.StateText = copyLD22
		case !c.SeenKnown || c.Reachable:
		case c.LastSeen.IsZero():
			c.StateText = copyLD21
		default:
			c.StateText = linkCopy(copyLD20, "ago", humanAge(time.Since(c.LastSeen)))
		}
		v.Cards = append(v.Cards, c)
	}
	return v
}

// linkAppURL is a linked app's public address, "" on a console with no
// apps domain.
func (s *Server) linkAppURL(c *hostCanon, acct *Account, app string) string {
	if s.apexHost(acct.Sqid, app) == "" {
		return ""
	}
	return s.linkPublicationURL(c, acct, app)
}

// linkedAppView is a linked app's own page on Carloku (spec §5.4): what it
// is (served from its home deployment), its public address, and whether
// that deployment is reachable now. Its other views (deploys, settings,
// instances, logs) live at home and are not offered.
type linkedAppView struct {
	LinkID, Home string
	// The overview's lines, filled by handleLinkedAppOverview.
	Heading, Managed, AddressLabel, URL string
	// SeenKnown: the hub's connection record was read; Reachable and
	// StateText are from it, as the Fleet tab's card shows them.
	SeenKnown                       bool
	Reachable                       bool
	ReachableText, NotReachableText string
	StateText                       string
	// UsageText and UsageHref point at the account's billing page, where a
	// linked app's usage is, when billing is on.
	UsageText, UsageHref string
}

// linkedAppPage is the linked-app view of app in acct for its pages' nav,
// or nil for an ordinary app. A failed read is logged and costs only the
// linked view: every refused tab still refuses (linkedAppRefusal).
func (s *Server) linkedAppPage(ctx context.Context, acct *Account, app string) *linkedAppView {
	linkID, err := s.store.appLinkIDContext(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: linked app page %s/%s: %v", acct.Sqid, app, err)
		return nil
	}
	if linkID == "" {
		return nil
	}
	v := &linkedAppView{LinkID: linkID, Home: linkID}
	if l, err := s.store.LinkByIDContext(ctx, linkID); err != nil {
		log.Printf("console: linked app page %s/%s: link %s: %v", acct.Sqid, app, linkID, err)
	} else if l != nil && l.Name != "" {
		v.Home = l.Name
	}
	return v
}

// handleLinkedAppOverview is a linked app's overview: what it is, its
// public address and its home's reachability, and its traffic, which is
// Carloku's to show. None of an ordinary overview's deploy, instance,
// domain, region or safety-delay cards: those are the home's.
func (s *Server) handleLinkedAppOverview(w http.ResponseWriter, r *http.Request, p page, acct *Account) {
	v := p.LinkedApp
	v.Heading = linkCopy(copyLD31, "home", v.Home)
	v.Managed = linkCopy(copyLinkedOverviewManaged, "app", p.AppName, "home", v.Home)
	v.AddressLabel = copyLinkedOverviewAddress
	v.URL = s.linkAppURL(s.canon(r.Context()), acct, p.AppName)
	v.ReachableText, v.NotReachableText = copyLD18, copyLD19
	if p.BillingNav {
		v.UsageText, v.UsageHref = copyLinkedOverviewUsage, p.Nav+"/billing"
	}
	if reg, err := s.linkReg(); err != nil {
		log.Printf("console: linked app overview %s/%s: open registry: %v", acct.Sqid, p.AppName, err)
	} else if seen, err := reg.LinkSeen(); err != nil {
		log.Printf("console: linked app overview %s/%s: link seen: %v", acct.Sqid, p.AppName, err)
	} else {
		v.SeenKnown = true
		st, ok := seen[v.LinkID]
		v.Reachable = ok && st.Connected
		switch {
		case v.Reachable:
		case !ok || st.At.IsZero():
			v.StateText = copyLD21
		default:
			v.StateText = linkCopy(copyLD20, "ago", humanAge(time.Since(st.At)))
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), overviewTrafficTimeout)
	defer cancel()
	if win, err := s.readAnalyticsFor(ctx, acct.Sqid, p.AppName, analyticsQuery{Range: range7d}, time.Now(), &s.trafficMemo); err != nil {
		log.Printf("console: overview traffic %s/%s: %v", acct.Sqid, p.AppName, err)
	} else {
		p.Traffic = &win
	}
	p.TrafficLive = trafficCardLive(p.Traffic, false, p.AppName, p.Nav, time.Now())
	s.render(w, http.StatusOK, "app_overview", p)
}

// accountFleetURL is the account's Fleet tab.
func accountFleetURL(sqid string) string { return "/a/" + url.PathEscape(sqid) + "/fleet" }

// accountLink reads link id of acct for a person door. ok is false with no
// answer written when the link is not this account's (or the ID is not a
// link ID): the caller answers its own 404. err is a store failure.
func (s *Server) accountLink(acct *Account, id string) (l *Link, ok bool, err error) {
	if !registry.ValidLinkID(id) {
		return nil, false, nil
	}
	l, err = s.store.LinkByID(id)
	if err != nil || l == nil || l.AccountID != acct.ID {
		return nil, false, err
	}
	return l, true, nil
}

// personUnlink runs unlink for a person, on a context that outlives the
// request (the revocation is not abandoned when the client goes) and is
// bounded like the link's own door. done is true when the hub registry has
// applied the revocation (apps rows unlink could not remove are finished by
// linkSyncPass and serve nothing); pending when it has not yet; err when the
// console transaction itself failed.
func (s *Server) personUnlink(r *http.Request, l *Link, by string) (pending bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), linkSyncTimeout)
	defer cancel()
	err = s.unlink(ctx, l, by)
	if l.IsShare() && l.RevokedAt.IsZero() && unlinkRevoked(err) {
		s.auditShareEnd(r.Context(), l, by, copySHC32)
	}
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, errUnlinkPending):
		log.Printf("console: link %s: unlink by %s: %v (linkSyncPass retries)", l.ID, by, err)
		return true, nil
	case errors.Is(err, errUnlinkAppsLeft):
		log.Printf("console: link %s: unlink by %s revoked, then: %v (linkSyncPass finishes it)", l.ID, by, err)
		return false, nil
	default:
		return false, err
	}
}

// handleLinkUnlinkPage is POST /a/{sqid}/links/{id}/unlink, the Fleet tab
// card's Unlink: the owner, as for a fleet box's detach, with the form's
// CSRF token; then the confirm card; then unlink. The flash says whether
// the hub has cut the link yet.
func (s *Server) handleLinkUnlinkPage(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	l, ok, err := s.accountLink(acct, r.PathValue("id"))
	if err != nil {
		log.Printf("console: unlink %s/%s: read: %v", acct.Sqid, r.PathValue("id"), err)
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", copyLinksReadFailed)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !confirmed(r) {
		p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
		p.Title = linkCopy(copyLD28, "home", l.Name)
		p.AppName = l.Name
		p.ActiveNav = "fleet"
		p.Confirm = &ConfirmView{
			Title:     linkCopy(copyLD28, "home", l.Name),
			Lines:     []string{linkCopy(copyLD27, "home", l.Name)},
			Action:    "/a/" + url.PathEscape(acct.Sqid) + "/links/" + l.ID + "/unlink",
			Fields:    [][2]string{{"csrf", csrfToken(raw)}},
			Button:    linkCopy(copyLD28, "home", l.Name),
			Danger:    true,
			CancelURL: p.Nav + "/fleet",
		}
		s.render(w, http.StatusOK, "confirm_action", p)
		return
	}
	pending, err := s.personUnlink(r, l, addr)
	switch {
	case err != nil:
		log.Printf("console: link %s: unlink by %s: %v", l.ID, addr, err)
		s.setFlash(w, "err", linkCopy(copyLD30, "home", l.Name))
	case pending:
		s.setFlash(w, "ok", linkCopy(copyLinkUnlinkPending, "home", l.Name))
	default:
		s.setFlash(w, "ok", linkCopy(copyLD29, "home", l.Name))
	}
	http.Redirect(w, r, accountFleetURL(acct.Sqid), http.StatusSeeOther)
}

// linkWire is one linked deployment on GET /api/cli/links/{account}.
// Reachable is null when the hub's connection record could not be read;
// LastSeen is absent when the link never connected. Revocation is
// "pending" on a removing link the hub has not cut yet, and "unknown" on
// one whose registry state could not be read.
type linkWire struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	CreatedBy  string        `json:"created_by"`
	CreatedAt  time.Time     `json:"created_at"`
	Reachable  *bool         `json:"reachable"`
	LastSeen   *time.Time    `json:"last_seen,omitempty"`
	Removing   bool          `json:"removing"`
	Revocation string        `json:"revocation,omitempty"`
	Apps       []linkAppWire `json:"apps"`
}

type linkAppWire struct {
	App string `json:"app"`
	URL string `json:"url"`
}

// handleAPILinksList is GET /api/cli/links/{account}: the Fleet tab's
// Linked deployments for the CLI (carlos links ls). Any person member, as
// the tab.
func (s *Server) handleAPILinksList(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	v := s.accountLinks(r.Context(), acct)
	if !v.Known {
		jsonError(w, http.StatusServiceUnavailable, copyLinksReadFailed)
		return
	}
	out := make([]linkWire, 0, len(v.Cards))
	for _, c := range v.Cards {
		if !c.AppsKnown {
			// An empty apps array would claim the link publishes nothing.
			jsonError(w, http.StatusServiceUnavailable, copyLinksReadFailed)
			return
		}
		lw := linkWire{ID: c.ID, Name: c.Name, CreatedBy: c.CreatedBy, CreatedAt: c.CreatedAt.UTC(),
			Removing: c.Removing, Apps: make([]linkAppWire, 0, len(c.Apps))}
		if c.SeenKnown {
			reachable := c.Reachable
			lw.Reachable = &reachable
			if !c.LastSeen.IsZero() {
				at := c.LastSeen.UTC()
				lw.LastSeen = &at
			}
		}
		switch {
		case c.Pending:
			lw.Revocation = "pending"
		case c.Unknown:
			lw.Revocation = "unknown"
		}
		for _, a := range c.Apps {
			lw.Apps = append(lw.Apps, linkAppWire{App: a.Name, URL: a.URL})
		}
		out = append(out, lw)
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": out})
}

// handleAPILinkUnlinkPerson is DELETE /api/cli/links/{account}/{id}: the
// card's Unlink for the CLI, by the account's owner (the browser door's
// role). 204 once the hub registry has applied the revocation; 202
// {"revocation":"pending", "message"} while it has not (run it again to
// finish or check); 503 LD-C13 when the console transaction failed.
func (s *Server) handleAPILinkUnlinkPerson(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiOwnerAccountFor(w, r, copyLinkUnlinkOwnerPurpose)
	if !ok {
		return
	}
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
		return
	}
	id := r.PathValue("id")
	l, ok, err := s.accountLink(acct, id)
	if err != nil {
		log.Printf("console: unlink %s/%s: read: %v", acct.Sqid, id, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	if !ok {
		jsonError(w, http.StatusNotFound, linkCopy(copyLinkNoSuchLink, "id", id, "account", r.PathValue("account")))
		return
	}
	by := auditActor(p, acct)
	pending, err := s.personUnlink(r, l, by)
	switch {
	case err != nil:
		log.Printf("console: link %s: unlink by %s: %v", l.ID, by, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
	case pending:
		writeJSON(w, http.StatusAccepted, map[string]string{
			"revocation": "pending", "message": linkCopy(copyLinkUnlinkPendingCLI, "home", l.Name)})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
