package console

// The account's Domains page and a domain's own page (spec §11.3, §11.6;
// Plan 2a Task 8). Both are members' reads, built from accountDomains and
// accountDomain (accountdomains.go). Neither needs buying configured: a
// domain registered elsewhere needs nothing but its addresses. Only the
// owner's actions that go through buying (Buy a domain, Point at an app,
// the purchase card, the hint on moving a bought domain, Move to Carloku)
// wait on domainBuyReady. A bought domain with no zone here (a transfer in,
// spec §12.3) is shown as bought, but with its DNS hosted elsewhere: the
// records to set there and no Point. Nothing offers a card change beside next year's price
// until renewals exist (Plan 3). Every form posts
// to an existing door: an app's attach, detach and point.

import (
	"context"
	"log"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
)

// domainPageFields is what a page carries for domains: Plan 1's buy flow
// and the account's Domains pages. page embeds it.
type domainPageFields struct {
	DomainBuy       *domainBuyView
	AccountBuy      *accountBuyView
	AccountTransfer *accountTransferView
	DomainBuyCopy   map[string]string
	AccountDomains  *accountDomainsView
	DomainPage      *domainPageView
}

// TransferFormCopy is the transfer form's strings.
func (p page) TransferFormCopy() any { return transferFormCopy }

// DomainsCopy is the Domains pages' strings, for the templates.
func (p page) DomainsCopy() any { return domainsPageCopy }

// AccountBuyCopy is the account buy page's and saved contacts' strings.
func (p page) AccountBuyCopy() any { return accountBuyCopy }

// DNSElsewhereCopy is a bought domain with no zone here: its chip and its
// Add an address link.
func (p page) DNSElsewhereCopy() any { return domainDNSElsewhereCopy }

// DomainMoveCopy is Move to Carloku and a live transfer's words.
func (p page) DomainMoveCopy() any { return domainMoveCopy }

// DomainPathsCopy is a domain page's Path routes section (#1722).
func (p page) DomainPathsCopy() any { return domainPathsCopy }

// domainAddressView is one address row.
type domainAddressView struct {
	Host, App, AppHref string
	Chip, ChipClass    string
	DetachAction       string // the app's detach door; "" when the viewer cannot detach
	DetachLabel        string
	DetachPlaceholder  string
}

// domainCardView is one domain, as both pages draw it.
type domainCardView struct {
	Domain, Href   string
	Bought         bool   // registered here
	DNSElsewhere   bool   // registered here with no zone here (moved in by a transfer): nothing to point
	Buying         bool   // a purchase not finished yet
	Moving         bool   // that purchase is a transfer in
	PurchaseHref   string // its card, for an owner who can open it
	PurchaseStatus string
	ExpiresText    string // "" when not bought here
	ExpiresISO     string
	expires        time.Time
	Price          string // next year's, "" when the catalog has none in the account's currency
	Addresses      []domainAddressView
	PointHref      string // the owner's way to the picker, on an unpointed bought domain
	MoveHref       string // the owner's Move to Carloku, on a domain registered elsewhere with nothing in flight
	live, total    int    // addresses live, of those on apps not in Trash
}

// Unpointed is a bought domain with no addresses that pointing would give
// some: not one whose DNS is hosted elsewhere.
func (c domainCardView) Unpointed() bool { return c.Bought && !c.DNSElsewhere && len(c.Addresses) == 0 }

// domainAppAction is one app an owner can send a form to.
type domainAppAction struct{ App, Action, Label string }

// domainContactRow is one saved contact, as the list shows it, with its
// edit form's door, remove door and fields when the owner can edit it.
type domainContactRow struct {
	Name, Detail         string
	Action, RemoveAction string
	Fields               []domainBuyField
}

// domainTile is one stat tile.
type domainTile struct {
	Label, Value, ValueISO, Detail string
	Warn                           bool
}

type accountDomainsView struct {
	Eyebrow    string
	Tiles      []domainTile
	Count      string
	Cards      []domainCardView
	BuyHref    string            // owners, when buying is configured
	AttachApps []domainAppAction // owners: the add form's apps
	CanAdd     bool
	// Gate is set for an owner whose plan does not include custom domains
	// (plangate.go): the add form is shown switched off and nothing to buy
	// is offered.
	Gate         *planGate
	ShowContacts bool
	Contacts     []domainContactRow
	// ContactsAction is the add form's door and AddFields its fields, set
	// where the saved-contact doors are registered (not on a host-claim
	// console).
	ContactsAction string
	AddFields      []domainBuyField
}

type domainPageView struct {
	Eyebrow     string
	Card        domainCardView
	Tiles       []domainTile
	PointTitle  string
	PointApps   []domainAppAction // owners: every app on an unpointed bought domain, or the one app whose pointing is unfinished
	PointNote   string
	Registrant  []domainTile // label and value pairs; nil when none is recorded
	MoveHint    bool         // owners, on a bought domain with an address they can detach
	Managed     bool         // bought here with addresses: its records are ours
	Records     []domainRecordRow
	Guidance    []string // a host whose advice has no records to list
	RecordsNote string
	// DNSElsewhereLine says a bought domain's DNS is hosted elsewhere, and
	// AddAddressHref is the owner's way to the attach form for it: Point
	// is not offered for such a domain (spec §12.3).
	DNSElsewhereLine string
	AddAddressHref   string
	// PathRoutes is every address's published prefix map (#1722), sorted
	// by address and then prefix; shown to every member, as the CLI read is.
	PathRoutes []domainPathRow
	// Check is the Check DNS section (domaincheck.go); nil hides it.
	Check *domainCheckView
}

// domainPathRow is one prefix of an address's published map.
type domainPathRow struct {
	Host, Prefix, Target string
}

// domainPathRows is c's addresses' published prefix maps as rows, sorted by
// address (the card's order) and then prefix.
func domainPathRows(c domainCard) []domainPathRow {
	var out []domainPathRow
	for _, a := range c.Addresses {
		prefixes := make([]string, 0, len(a.claim.Paths))
		for p := range a.claim.Paths {
			// The edge's own segment routes nothing on any box (#1722),
			// whatever an old claim still holds, so it is not shown.
			if p != domains.ReservedPathPrefix {
				prefixes = append(prefixes, p)
			}
		}
		sort.Strings(prefixes)
		for _, p := range prefixes {
			out = append(out, domainPathRow{Host: a.Host, Prefix: "/" + p, Target: a.claim.Paths[p]})
		}
	}
	return out
}

// domainRecordRow is one record to set at the other registrar. Or marks
// the first record of an alternative to the rows above it.
type domainRecordRow struct {
	Name, Type, Value string
	Or                bool
}

func domainsFill(s string, kv ...string) string { return strings.NewReplacer(kv...).Replace(s) }

func domainsBase(acct *Account) string { return "/a/" + url.PathEscape(acct.Sqid) }

// domainPageURL is a domain's own page.
func domainPageURL(acct *Account, domain string) string {
	return domainsBase(acct) + "/domains/" + url.PathEscape(domain)
}

// domainBuyURL starts buying, with app chosen when it is not "" (Task 9's
// door).
func domainBuyURL(sqid, app string) string {
	u := "/a/" + url.PathEscape(sqid) + "/domains/buy"
	if app != "" {
		u += "?app=" + url.QueryEscape(app)
	}
	return u
}

// domainStateChip is an address's chip: In Trash for an app in Trash,
// otherwise its attach state. An empty or unknown state reads as checking,
// never blank.
func domainStateChip(a domainAddress) (label, class string) {
	if a.AppInTrash {
		return domainsPageCopy.InTrash, "chip-env"
	}
	c, ok := domainStateChips[a.State]
	if !ok {
		c = domainStateChips[StateChecking]
	}
	return c[0], c[1]
}

// domainRegistrable is the path segment as a registrable domain, or "".
func domainRegistrable(seg string) string {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(seg)), ".")
	if d == "" {
		return ""
	}
	if r, err := publicsuffix.EffectiveTLDPlusOne(d); err != nil || r != d {
		return ""
	}
	return d
}

// domainActionApps is the account's apps an owner can attach to or point
// at: live, and not linked (a linked app refuses domains).
func (s *Server) domainActionApps(ctx context.Context, acct *Account) []string {
	apps, err := s.store.AppsInContext(ctx, acct.ID)
	if err != nil {
		log.Printf("console: domains apps %s: %v", acct.Sqid, err)
		return nil
	}
	out := apps[:0]
	for _, app := range apps {
		link, err := s.store.appLinkIDContext(ctx, acct.ID, app)
		if err != nil {
			log.Printf("console: domains apps %s/%s: %v", acct.Sqid, app, err)
			continue
		}
		if link == "" {
			out = append(out, app)
		}
	}
	return out
}

func domainAppActions(acct *Account, apps []string, door, label string) []domainAppAction {
	out := make([]domainAppAction, 0, len(apps))
	for _, app := range apps {
		out = append(out, domainAppAction{App: app,
			Action: domainsBase(acct) + "/apps/" + url.PathEscape(app) + "/domains/" + door,
			Label:  domainsFill(label, "{app}", app)})
	}
	return out
}

// domainRenewPrice is next year's price for a domain in currency from the
// catalog, or "".
func (s *Server) domainRenewPrice(domain, currency string) string {
	if s.cfg.DomainCatalog == nil || currency == "" {
		return ""
	}
	suffix, _ := publicsuffix.PublicSuffix(domain)
	if amt := s.cfg.DomainCatalog.TLDs[suffix].Renew[currency]; amt > 0 {
		return plans.FormatMinor(currency, amt)
	}
	return ""
}

// domainCurrency is the account's billing currency, or "".
func (s *Server) domainCurrency(acct *Account) string {
	if s.cfg.DomainCatalog == nil {
		return ""
	}
	b, err := s.store.BillingAccount(acct.ID)
	if err != nil {
		log.Printf("console: domains currency %s: %v", acct.Sqid, err)
		return ""
	}
	if b == nil {
		return ""
	}
	return b.Currency
}

// domainCardFor is the card's view. owner and ready decide the owner's
// actions; detachable is the apps whose detach door the viewer may use.
// entitled is whether the account's plan includes custom domains
// (customDomainGate nil): pointing a bought domain and moving one in start
// a custom domain, so they are offered only then. A purchase's status and
// detach stay whatever the plan.
func (s *Server) domainCardFor(acct *Account, c domainCard, currency string, owner, ready, entitled bool, detachable map[string]bool) domainCardView {
	v := domainCardView{Domain: c.Domain, Href: domainPageURL(acct, c.Domain), Bought: c.Registration != nil}
	base := domainsBase(acct)
	for _, a := range c.Addresses {
		av := domainAddressView{Host: a.Host, App: a.App, AppHref: base + "/apps/" + url.PathEscape(a.App)}
		if a.AppInTrash {
			av.AppHref = base + "/trash"
		} else {
			v.total++
			if a.State == StateLive {
				v.live++
			}
		}
		av.Chip, av.ChipClass = domainStateChip(a)
		if owner && !a.AppInTrash && detachable[a.App] {
			av.DetachAction = base + "/apps/" + url.PathEscape(a.App) + "/domains/detach"
			av.DetachLabel = domainsFill(domainsPageCopy.DetachLabel, "{host}", a.Host)
			av.DetachPlaceholder = domainsFill(domainsPageCopy.DetachPlaceholder, "{host}", a.Host)
		}
		v.Addresses = append(v.Addresses, av)
	}
	if p := c.Purchase; p != nil {
		v.Buying = true
		v.Moving = p.Kind == PurchaseKindTransfer
		if v.Moving {
			v.PurchaseStatus = transferStatusLine(p)
		} else {
			v.PurchaseStatus = purchaseCard(p, "").Status
		}
		if owner && ready {
			v.PurchaseHref = domainPurchaseURL(acct.Sqid, p.ID)
		}
	}
	if r := c.Registration; r != nil {
		v.expires = r.Expires.UTC()
		v.ExpiresText, v.ExpiresISO = v.expires.Format("2 Jan 2006"), v.expires.Format("2006-01-02")
		v.Price = s.domainRenewPrice(c.Domain, currency)
		v.DNSElsewhere = r.ZoneID == ""
		if owner && ready && entitled && !v.Buying && !v.DNSElsewhere && len(v.Addresses) == 0 {
			v.PointHref = v.Href + "#point"
		}
	} else if owner && ready && entitled && !v.Buying && domainRegistrable(c.Domain) != "" {
		// Registered elsewhere, nothing in flight: Task 9's transfer form.
		v.MoveHref = domainTransferURL(acct, c.Domain)
	}
	return v
}

// transferStatusLine is a live transfer's status on its domain's card and
// page: its purchase card's, from the same stage labels.
func transferStatusLine(p *DomainPurchase) string {
	return transferStageStatus(transferStageOf(p))
}

// detachableApps is the apps whose detach door an owner can use.
func detachableApps(apps []string) map[string]bool {
	out := make(map[string]bool, len(apps))
	for _, a := range apps {
		out[a] = true
	}
	return out
}

// domainLiveTile is the "Addresses live" tile, or nil with no addresses.
func domainLiveTile(live, total int) *domainTile {
	if total == 0 {
		return nil
	}
	t := domainTile{Label: domainsPageCopy.TileLive,
		Value: domainsFill(domainsPageCopy.TileLiveValue, "{live}", strconv.Itoa(live), "{total}", strconv.Itoa(total))}
	if live < total {
		t.Warn = true
		t.Detail = domainsFill(domainsPageCopy.TileNotLive, "{n}", strconv.Itoa(total-live))
	}
	return &t
}

func (s *Server) handleAccountDomains(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	cards, err := s.accountDomains(ctx, acct)
	if err != nil {
		log.Printf("console: domains %s: %v", acct.Sqid, err)
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", domainsPageCopy.Unread)
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = domainsPageCopy.Title
	p.ActiveNav = "domains"
	p.AccountDomains = s.domainsOverview(ctx, acct, role == RoleOwner, cards)
	s.render(w, http.StatusOK, "account_domains", p)
}

func (s *Server) domainsOverview(ctx context.Context, acct *Account, owner bool, cards []domainCard) *accountDomainsView {
	ready := s.domainBuyReady()
	v := &accountDomainsView{Eyebrow: domainsFill(domainsPageCopy.Eyebrow, "{account}", acct.Name), CanAdd: owner}
	var apps []string
	if owner {
		apps = s.domainActionApps(ctx, acct)
		v.AttachApps = domainAppActions(acct, apps, "attach", domainsPageCopy.AttachToApp)
		v.Gate = s.customDomainGate(acct)
		if ready && v.Gate == nil {
			v.BuyHref = domainBuyURL(acct.Sqid, "")
		}
	}
	currency := s.domainCurrency(acct)
	detachable := detachableApps(apps)
	live, total, next := 0, 0, -1
	for _, c := range cards {
		cv := s.domainCardFor(acct, c, currency, owner, ready, v.Gate == nil, detachable)
		live, total = live+cv.live, total+cv.total
		if cv.Bought && (next < 0 || cv.expires.Before(v.Cards[next].expires)) {
			next = len(v.Cards)
		}
		v.Cards = append(v.Cards, cv)
	}
	if t := domainLiveTile(live, total); t != nil {
		v.Tiles = append(v.Tiles, *t)
	}
	if next >= 0 {
		n := v.Cards[next]
		v.Tiles = append(v.Tiles, domainTile{Label: domainsPageCopy.TileNextExpiry, Value: n.ExpiresText, ValueISO: n.ExpiresISO, Detail: n.Domain})
	}
	v.Count = domainsFill(domainsPageCopy.CountMany, "{n}", strconv.Itoa(len(cards)))
	if len(cards) == 1 {
		v.Count = domainsPageCopy.CountOne
	}
	if owner {
		s.domainsContacts(ctx, acct, ready, v)
	}
	return v
}

// domainsContacts fills the owner's saved contacts: shown when buying is
// configured or the account has some.
func (s *Server) domainsContacts(ctx context.Context, acct *Account, ready bool, v *accountDomainsView) {
	contacts, err := s.store.SavedContacts(ctx, acct.ID)
	if err != nil {
		log.Printf("console: saved contacts %s: %v", acct.Sqid, err)
		return
	}
	v.ShowContacts = ready || len(contacts) > 0
	editable := !s.cfg.HostClaim
	if editable {
		v.ContactsAction = domainsBase(acct) + "/domains/contacts"
		v.AddFields = contactFormFields("cnew", registrar.Contact{})
	}
	for i, c := range contacts {
		name := strings.TrimSpace(c.Contact.FirstName + " " + c.Contact.LastName)
		row := domainContactRow{Name: name, Detail: c.Contact.Email + " · " + c.Contact.Country}
		if editable {
			row.Action = v.ContactsAction + "/" + url.PathEscape(c.ID)
			row.RemoveAction = row.Action + "/remove"
			row.Fields = contactFormFields("c"+strconv.Itoa(i+1), c.Contact)
		}
		v.Contacts = append(v.Contacts, row)
	}
}

// contactFormFields is a saved contact's form fields, their ids prefixed.
func contactFormFields(prefix string, c registrar.Contact) []domainBuyField {
	fields := buyContactFields(c)
	for i := range fields {
		fields[i].ID = prefix + "-" + fields[i].Name
	}
	return fields
}

func (s *Server) handleAccountDomain(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	// Only a registrable domain has a page; a subdomain or a public
	// suffix is the same 404 as a domain the account does not use.
	domain := domainRegistrable(r.PathValue("domain"))
	var card *domainCard
	if domain != "" {
		var err error
		if card, err = s.accountDomain(ctx, acct, domain); err != nil {
			log.Printf("console: domain %s/%s: %v", acct.Sqid, domain, err)
			s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", domainsPageCopy.Unread)
			return
		}
	}
	if card == nil {
		s.renderMessage(w, r, http.StatusNotFound, "Not found", domainsPageCopy.NotFound)
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = card.Domain
	p.ActiveNav = "domains"
	p.MobileParent = &navLink{Label: domainsPageCopy.Title, Href: p.Nav + "/domains"}
	p.DomainPage = s.domainPage(ctx, acct, role == RoleOwner, *card)
	p.DomainPage.Check = s.domainCheckFor(r, acct, *card)
	s.render(w, http.StatusOK, "account_domain", p)
}

func (s *Server) domainPage(ctx context.Context, acct *Account, owner bool, c domainCard) *domainPageView {
	ready := s.domainBuyReady()
	var apps []string
	if owner {
		apps = s.domainActionApps(ctx, acct)
	}
	entitled := owner && s.customDomainGate(acct) == nil
	cv := s.domainCardFor(acct, c, s.domainCurrency(acct), owner, ready, entitled, detachableApps(apps))
	v := &domainPageView{Eyebrow: domainsFill(domainsPageCopy.PageEyebrow, "{account}", acct.Name), Card: cv,
		PathRoutes: domainPathRows(c)}
	if !cv.Bought {
		if t := domainLiveTile(cv.live, cv.total); t != nil {
			v.Tiles = append(v.Tiles, *t)
		}
		v.Records, v.Guidance = s.domainRecordsToSet(ctx, c.Addresses)
		v.RecordsNote = domainsFill(domainsPageCopy.RecordsNote, "{domain}", c.Domain)
		return v
	}
	v.Tiles = append(v.Tiles, domainExpiresTile(cv, time.Now()))
	if cv.Price != "" {
		v.Tiles = append(v.Tiles, domainTile{Label: domainsPageCopy.TilePrice, Value: cv.Price})
	}
	if cv.DNSElsewhere {
		s.domainPageDNSElsewhere(ctx, acct, owner, entitled, c, v)
		return v
	}
	// Moving a bought domain is detach, then point: say so beside Detach
	// where pointing is possible.
	if owner && ready && entitled && !cv.Buying {
		for _, a := range cv.Addresses {
			v.MoveHint = v.MoveHint || a.DetachAction != ""
		}
	}
	if cv.PointHref != "" {
		v.PointTitle = domainsPageCopy.PointAtApp
		v.PointApps = domainAppActions(acct, apps, "point", domainsPageCopy.PointToApp)
		v.PointNote = domainsFill(domainsPageCopy.PointNote, "{domain}", c.Domain)
	} else if app := pointRetryApp(c); owner && ready && entitled && !cv.Buying && app != "" && detachableApps(apps)[app] {
		// Pointing is not finished: the point door, again at the same app,
		// completes a partial or pending attach.
		v.PointTitle = domainPointRetryCopy.Title
		v.PointApps = domainAppActions(acct, []string{app}, "point", domainsPageCopy.PointToApp)
		v.PointNote = domainsFill(domainPointRetryCopy.Note, "{domain}", c.Domain, "{app}", app)
	}
	v.Registrant = domainRegistrant(c.Registration.Registrant, owner)
	v.Managed = len(cv.Addresses) > 0
	return v
}

// domainPageDNSElsewhere fills a bought domain's page whose DNS is hosted
// elsewhere (a transfer in, spec §12.3): Registered to, the records to set
// at its DNS host (the registered-elsewhere advice), the line saying where
// its DNS is, and for owners the way to attach an address. No Point, no
// pointing retry, no move hint, and nothing says its records are managed.
func (s *Server) domainPageDNSElsewhere(ctx context.Context, acct *Account, owner, entitled bool, c domainCard, v *domainPageView) {
	v.Registrant = domainRegistrant(c.Registration.Registrant, owner)
	v.Records, v.Guidance = s.domainRecordsToSet(ctx, c.Addresses)
	v.RecordsNote = domainsFill(domainDNSElsewhereCopy.RecordsNote, "{domain}", c.Domain)
	v.DNSElsewhereLine = domainsFill(domainDNSElsewhereCopy.Line, "{domain}", c.Domain)
	if entitled {
		v.AddAddressHref = domainsBase(acct) + "/domains#add"
	}
}

// domainRegistrant is Registered to: the name for everyone; the rest is
// personal data, owners only, as saved contacts are (spec §11.5). nil when
// none is recorded.
func domainRegistrant(rc registrar.Contact, owner bool) []domainTile {
	if rc.FirstName == "" && rc.LastName == "" && rc.Email == "" {
		return nil
	}
	out := []domainTile{{Label: domainsPageCopy.Name, Value: strings.TrimSpace(rc.FirstName + " " + rc.LastName)}}
	if owner {
		out = append(out,
			domainTile{Label: domainsPageCopy.Email, Value: rc.Email},
			domainTile{Label: domainsPageCopy.Country, Value: countryName(rc.Country)})
	}
	return out
}

// pointRetryApp is the app a bought domain's pointing is unfinished at, or
// "": the apex and www addresses (apps not in Trash) all on one app, with
// one of the two missing or either still pending. No such address, two
// apps, or both attached and proven is "".
func pointRetryApp(c domainCard) string {
	app, seen, pending := "", 0, false
	for _, a := range c.Addresses {
		if a.Host != c.Domain && a.Host != "www."+c.Domain {
			continue
		}
		if a.AppInTrash || app != "" && a.App != app {
			return ""
		}
		app, seen, pending = a.App, seen+1, pending || a.claim.Pending
	}
	if app == "" || seen == 2 && !pending {
		return ""
	}
	return app
}

// domainExpiresTile is a bought domain's expiry, with how long is left.
func domainExpiresTile(c domainCardView, now time.Time) domainTile {
	t := domainTile{Label: domainsPageCopy.TileExpires, Value: c.ExpiresText, ValueISO: c.ExpiresISO}
	days := int(math.Round(c.expires.Sub(now).Hours() / 24))
	switch {
	case days < 0:
		t.Detail, t.Warn = domainsPageCopy.TileExpired, true
	case days == 0:
		t.Detail = domainsPageCopy.InDaysToday
	case days == 1:
		t.Detail = domainsPageCopy.InDayOne
	case days < 14:
		t.Detail = domainsFill(domainsPageCopy.InDays, "{n}", strconv.Itoa(days))
	default:
		t.Detail = domainsFill(domainsPageCopy.InWeeks, "{n}", strconv.Itoa(days/7))
	}
	return t
}

// domainDNSStatus is the DNS answer an attach state implies, for
// claimDNSAdvice: the page has each address's state, not its reading.
// Pointing states list nothing to point; a failed lookup blames nobody;
// every other state (no answer, a wrong answer, not checked yet, awaiting
// its proof) is told what to create.
func domainDNSStatus(state string) string {
	switch state {
	case StateLive, StateIssuingCert, StateFailed:
		return "pointing"
	case StateUnknown:
		return "unresolved"
	case StateMisdirected:
		return "elsewhere"
	}
	return ""
}

// domainListsPointing reports whether recs hold a pointing record (an A or
// CNAME a visitor follows), not only required ones (a proof, a delegation).
func domainListsPointing(recs []dnsRecord) bool {
	for _, r := range recs {
		if !r.Required {
			return true
		}
	}
	return false
}

// domainRecordsToSet is the records a domain registered elsewhere still
// needs at the other registrar: each address's claimDNSAdvice, the advice
// the CLI's domains list gives for the same claim (pointing records with a
// wildcard's delegation, or for a regional claim its delegation alone, and
// a pending claim's proof). An address whose advice is a sentence with no
// pointing records (no edge addresses known, so at most its proof), or a
// regional one (its pointing is per region), also gets the pointing sentence.
func (s *Server) domainRecordsToSet(ctx context.Context, addrs []domainAddress) ([]domainRecordRow, []string) {
	var rows []domainRecordRow
	var guidance []string
	var targets *DNSTargets
	for _, a := range addrs {
		if a.AppInTrash {
			continue
		}
		if targets == nil {
			t := s.dnsTargets(ctx)
			targets = &t
		}
		c := a.claim
		c.Host = a.Host
		sentence, _, recs, _ := s.claimDNSAdvice(ctx, c, domainDNSStatus(a.State), *targets)
		if c.Pending && !c.Regional() {
			// The proof is a row of the table; the sentence that stays is
			// the pointing advice.
			sentence = strings.TrimSpace(strings.TrimPrefix(sentence, verifyGuidance(s.domainChallenge(c.Host, c.Account))))
		}
		if sentence != "" && (c.Regional() || !domainListsPointing(recs)) {
			guidance = append(guidance, sentence)
		}
		first, last := "", ""
		for _, r := range recs {
			row := domainRecordRow{Name: r.Name, Type: r.Type, Value: r.Value}
			if !r.Required {
				if first == "" {
					first = r.Set
				}
				row.Or = r.Set != first && r.Set != last
				last = r.Set
			}
			rows = append(rows, row)
		}
	}
	return rows, guidance
}
