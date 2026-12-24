package console

import (
	"net/http"
	"net/url"
	"strings"
)

// The console on a phone (at 800px and narrower) follows Fiesta's console
// shell: every account page is either an index, a full-screen list of the
// sections one level down, or a page, with one back link at the top to the
// index it sits under. Both are ordinary links and server routes; nothing
// here needs JavaScript. At desktop widths the header nav and the app tabs
// stay as they are, and an index page still works as a page of links.
//
// The links are built here once, for the header nav, the app tabs and the
// index pages alike, so an index can never offer a different list
// from the nav it stands in for.

// navLink is one link of the console's navigation. Key names the section:
// it is what aria-current compares against, and an index page's anchors
// carry it as their id (nav-<key>) so a back link can land on the row it
// came from.
type navLink struct {
	Key, Label, Href string
	Current          bool
}

// The three index pages, by page.IndexOf.
const (
	indexAccount  = "account"
	indexApp      = "app"
	indexSettings = "settings"
)

// AccountLinks is the account nav: the header's links on desktop, and the
// account index's list on a phone.
func (p page) AccountLinks() []navLink {
	if p.Account == nil {
		return nil
	}
	links := []navLink{
		{Key: "apps", Label: "Apps", Href: p.Nav + "/"},
		{Key: "domains", Label: domainsPageCopy.Title, Href: p.Nav + "/domains"},
		{Key: "fleet", Label: "Fleet", Href: p.Nav + "/fleet"},
		{Key: "team", Label: "Team", Href: p.Nav + "/team"},
	}
	if p.BillingNav {
		links = append(links, navLink{Key: "billing", Label: billingCopy["page.title"], Href: p.Nav + "/billing"})
	}
	links = append(links, navLink{Key: "settings", Label: "Settings", Href: p.Nav + "/settings"})
	for i := range links {
		links[i].Current = links[i].Key == p.ActiveNav
	}
	return links
}

// appBase is the app's own URL, the root of every app tab's.
func (p page) appBase() string { return p.Nav + "/apps/" + url.PathEscape(p.AppName) }

// AppLinks is the app's sections: the tab bar on desktop, and the app
// index's list on a phone.
func (p page) AppLinks() []navLink {
	if p.AppName == "" {
		return nil
	}
	base := p.appBase()
	if p.LinkedApp != nil {
		// A linked app's other views live at home (spec §5.4): the nav
		// offers only what Carloku keeps for it, so no tab leads to a
		// refusal.
		links := []navLink{
			{Key: "overview", Label: "Overview", Href: base},
			{Key: "analytics", Label: "Analytics", Href: base + "/analytics"},
			{Key: "protection", Label: "Protection", Href: base + "/protection"},
		}
		for i := range links {
			links[i].Current = links[i].Key == p.ActiveTab
		}
		return links
	}
	links := []navLink{
		{Key: "overview", Label: "Overview", Href: base},
		{Key: "analytics", Label: "Analytics", Href: base + "/analytics"},
		{Key: "instances", Label: "Running", Href: base + "/instances"},
		{Key: "releases", Label: deploymentsCopy.Title, Href: base + "/releases"},
		{Key: "logs", Label: "Logs", Href: base + "/logs"},
		{Key: "errors", Label: "Errors", Href: base + "/errors"},
		{Key: "availability", Label: "Availability", Href: base + "/availability"},
		{Key: "protection", Label: "Protection", Href: base + "/protection"},
		{Key: "activity", Label: "Activity", Href: base + "/activity"},
		{Key: "settings", Label: "Settings", Href: base + "/settings"},
	}
	for i := range links {
		links[i].Current = links[i].Key == p.ActiveTab
	}
	return links
}

// IndexLinks is an index page's list. The app index sends Settings to the
// settings index rather than to General, so a phone goes down one level at
// a time. Nothing on an index is current: it is the level above the page.
func (p page) IndexLinks() []navLink {
	var links []navLink
	switch p.IndexOf {
	case indexAccounts:
		for _, a := range p.Accounts {
			links = append(links, navLink{Key: a.Sqid, Label: a.Name + " · " + a.Sqid, Href: "/a/" + url.PathEscape(a.Seg) + "/index"})
		}
		if !p.NoNewAccount {
			links = append(links, navLink{Key: "new", Label: "New account", Href: "/accounts/new"})
		}
	case indexAccount:
		links = p.AccountLinks()
	case indexApp:
		links = p.AppLinks()
		for i := range links {
			if links[i].Key == "settings" {
				links[i].Href = p.appBase() + "/settings/index"
			}
		}
	case indexSettings:
		for _, s := range p.SettingsNav {
			links = append(links, navLink{Key: s.Key, Label: s.Label, Href: s.Href})
		}
	}
	for i := range links {
		links[i].Current = false
	}
	return links
}

// MobileView is the view a phone shows this page as: "index", "page", or
// "" for a page without an account or an explicit parent.
func (p page) MobileView() string {
	if p.MobileParent != nil {
		return "page"
	}
	if p.IndexOf == indexAccounts {
		return "index"
	}
	if p.Account == nil || p.Nav == "" || p.Op != nil {
		return ""
	}
	if p.IndexOf != "" {
		return "index"
	}
	return "page"
}

// MobileBack is the phone's back link: up one level, to the index row this
// page was reached from. The account list is the top and has none.
func (p page) MobileBack() *navLink {
	if p.MobileParent != nil {
		return p.MobileParent
	}
	if p.MobileView() == "" {
		return nil
	}
	switch p.IndexOf {
	case indexAccounts:
		return nil
	case indexAccount:
		return &navLink{Label: "Accounts", Href: "/accounts#nav-" + p.Account.Sqid}
	case indexApp:
		return &navLink{Label: "Apps", Href: p.Nav + "/"}
	case indexSettings:
		return &navLink{Label: p.AppName, Href: p.appBase() + "/index#nav-settings"}
	}
	if p.AppName == "" {
		back := &navLink{Label: p.Account.Name, Href: p.Nav + "/index"}
		if p.ActiveNav != "" {
			back.Href += "#nav-" + p.ActiveNav
		}
		return back
	}
	if p.InstanceDetail != nil && p.InstanceListURL != "" {
		return &navLink{Label: p.appLinkLabel("instances"), Href: p.InstanceListURL}
	}
	if p.ActiveTab == "settings" && p.SettingsSection != "" {
		return &navLink{Label: p.appLinkLabel("settings"), Href: p.appBase() + "/settings/index#nav-" + p.SettingsSection}
	}
	back := &navLink{Label: p.AppName, Href: p.appBase() + "/index"}
	if p.ActiveTab != "" {
		back.Href += "#nav-" + p.ActiveTab
	}
	return back
}

// MobileTitle is an app page's heading on a phone: the section it shows,
// since the app's name is already the back link above it. "" keeps the
// app's name.
func (p page) MobileTitle() string {
	if p.MobileView() != "page" || p.AppName == "" {
		return ""
	}
	if p.InstanceDetail != nil {
		return p.appLinkLabel("instances")
	}
	if p.ActiveTab == "settings" {
		for _, s := range p.SettingsNav {
			if s.Current {
				return s.Label
			}
		}
	}
	return p.appLinkLabel(p.ActiveTab)
}

// appTitleFormat is the browser tab title on an app's pages (deck app.title);
// the layout adds the console's name after it.
const appTitleFormat = "{section} · {app} · {account}"

// appTitleSep is the separator the format puts after the section, so an
// empty section can be trimmed without repeating it.
var appTitleSep = strings.TrimPrefix(appTitleFormat[:strings.Index(appTitleFormat, "{app}")], "{section}")

// appDocTitle fills appTitleFormat. An app's section list has no section,
// and its title is the app and account.
func appDocTitle(section, app, account string) string {
	return strings.TrimPrefix(strings.NewReplacer("{section}", section, "{app}", app, "{account}", account).Replace(appTitleFormat), appTitleSep)
}

func (p page) appLinkLabel(key string) string {
	for _, l := range p.AppLinks() {
		if l.Key == key {
			return l.Label
		}
	}
	return ""
}

// handleAccountIndex is the account's index: its sections, and the
// signed-in address and Sign out the header carries on desktop.
func (s *Server) handleAccountIndex(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = acct.Name
	p.IndexOf = indexAccount
	s.render(w, http.StatusOK, "nav_index", p)
}

// handleAppIndex is an app's index: its sections. It reads no platform
// state, only the gate's membership and app checks.
func (s *Server) handleAppIndex(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = appDocTitle("", app, acct.Name)
	p.AppName = app
	s.loadAppIcon(r.Context(), &p, acct)
	p.LinkedApp = s.linkedAppPage(r.Context(), acct, app)
	p.ActiveNav = "apps"
	p.IndexOf = indexApp
	s.render(w, http.StatusOK, "nav_index", p)
}

// handleAppSettingsIndex is an app's settings index: its settings sections.
func (s *Server) handleAppSettingsIndex(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.AppName = app
	s.loadAppIcon(r.Context(), &p, acct)
	p.Title = appDocTitle(p.appLinkLabel("settings"), app, acct.Name)
	p.ActiveNav = "apps"
	p.ActiveTab = "settings"
	setAppSettingsSection(&p, "")
	p.IndexOf = indexSettings
	s.render(w, http.StatusOK, "nav_index", p)
}

func (p *page) mobileParentSection(key string) {
	for _, link := range p.AccountLinks() {
		if link.Key == key {
			p.MobileParent = &link
			return
		}
	}
}
