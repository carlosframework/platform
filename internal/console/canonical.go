package console

// The name URL is canonical (account subdomains spec §4.8). Wherever an
// account holds a subdomain, every console page and API answer that shows an
// app URL gives <prefix>.<name>.<apps-domain> in place of
// <prefix>.<sqid>.<apps-domain>, and the sqid URL stays underneath as the
// permanent address. The rule lives in one pure function, canonicalHostIn;
// a request reads the namespace view at most once (hostCanon, one claim
// listing) and rewrites every host it shows from it.
//
// Only display changes. Identity keeps the sqid host: CARLOS_HOST, apexHost,
// probe targets, instance detail paths, logs, restart and update form
// actions, and every record, route and registry row. A custom domain is
// never under the apps domain, so it is never rewritten and keeps whatever
// precedence it has (apexHost picks among the hosts as they are; the pick is
// rewritten afterwards).
//
// Display reads share one namespace view for a few seconds
// (displayNamespaceView), so a busy console does not list the claims bucket
// on every page, instance list and deploy-watch poll. The memo is reset by
// every namespace claim write this console makes (subdomainWritten); another
// console's write shows within displayNamespaceTTL. Doors and the
// assignment walk never read it: they load the view fresh.

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// canonicalHostIn is host as the platform shows it: for a host
// <prefix>.<sqid>.<appsDomain> of an account that holds a name in v, it is
// <prefix>.<name>.<appsDomain>; anything else (a custom domain, the label
// itself, an account with no name, no apps domain) is host unchanged.
func canonicalHostIn(v namespaceView, appsDomain, host string) string {
	if appsDomain == "" || host == "" {
		return host
	}
	rest, ok := strings.CutSuffix(host, "."+appsDomain)
	if !ok {
		return host
	}
	dot := strings.LastIndex(rest, ".")
	if dot <= 0 {
		return host
	}
	name := v.byAccount[rest[dot+1:]]
	if name == "" {
		return host
	}
	return rest[:dot] + "." + name + "." + appsDomain
}

// hostCanon is one request's canonical hosts: the namespace view, read the
// first time a host that could need it (two or more labels under the apps
// domain) is asked about, and never again in the request. A view that fails
// to load is logged and leaves every host unchanged. A nil *hostCanon
// changes nothing.
type hostCanon struct {
	s    *Server
	ctx  context.Context
	once sync.Once
	v    namespaceView
}

// canon is the request's hostCanon. Callers build one per request and hand
// it to every place that shows a host.
func (s *Server) canon(ctx context.Context) *hostCanon {
	return &hostCanon{s: s, ctx: ctx}
}

// host is h as the platform shows it (canonicalHostIn).
func (c *hostCanon) host(h string) string {
	if c == nil {
		return h
	}
	if _, depth := c.s.appsLabel(h); depth < 2 {
		return h
	}
	c.once.Do(func() {
		v, err := c.s.displayNamespaceView(c.ctx)
		if err != nil {
			log.Printf("console: canonical hosts: %v; showing sqid hosts", err)
			return
		}
		c.v = v
	})
	return canonicalHostIn(c.v, c.s.appsDomain(), h)
}

// displayNamespaceTTL is how long display reads share one namespace view.
const displayNamespaceTTL = 5 * time.Second

// displayNamespaceMemo is the namespace view display reads share: the last
// view loaded, when, and a generation that every reset moves on, so a load
// that began before a reset is never kept after it. The zero value is
// empty and ready.
type displayNamespaceMemo struct {
	mu  sync.Mutex
	v   namespaceView
	at  time.Time
	ok  bool
	gen uint64
}

// displayNamespaceView is loadNamespaces for display reads only (canonical
// hosts, the account settings cell): the memo's view while it is younger
// than displayNamespaceTTL, else a fresh load, kept unless a reset came
// while it loaded. A load that fails is not kept. Callers only read the
// view's maps; they are shared.
func (s *Server) displayNamespaceView(ctx context.Context) (namespaceView, error) {
	m := &s.displayNamespaces
	now := s.subdomainClock()
	m.mu.Lock()
	if m.ok && !now.Before(m.at) && now.Sub(m.at) < displayNamespaceTTL {
		v := m.v
		m.mu.Unlock()
		return v, nil
	}
	gen := m.gen
	m.mu.Unlock()
	v, err := s.loadNamespaces(ctx)
	if err != nil {
		return v, err
	}
	m.mu.Lock()
	if m.gen == gen {
		m.v, m.at, m.ok = v, now, true
	}
	m.mu.Unlock()
	return v, nil
}

// resetDisplayNamespaces drops the display memo: a namespace claim changed.
func (s *Server) resetDisplayNamespaces() {
	m := &s.displayNamespaces
	m.mu.Lock()
	m.v, m.ok = namespaceView{}, false
	m.gen++
	m.mu.Unlock()
}

// public is h's public_host on an API answer: the shown host when it is
// not h itself, else "" (the field is omitted, and a client prints host,
// so an answer about a host with no name is the bytes it always was).
func (c *hostCanon) public(h string) string {
	if p := c.host(h); p != h {
		return p
	}
	return ""
}

// derivesName reports whether a box derives a name host for a route like
// this one (deriveNamespaceAliases, internal/domains/namespacealiases.go:
// provisioned or platform routes, never a sidecar or a replica). Any other
// route (a hand-added one above all) gets no name alias, so its name URL
// would not answer, and it is shown as it is.
func derivesName(provisioned, platform, replica bool, kind string) bool {
	return (provisioned || platform) && kind != "sidecar" && !replica
}

// advertisesName reports whether the console shows a route's name host: a
// box derives one (derivesName) and the host has no sign-in gate. The edge
// answers a sign-in app's namespace alias with 401 and no sign-in link
// (sign-in gate spec §3), so the console advertises its record host,
// <app>.<sqid>.<apps-domain>, and never the alias.
func advertisesName(provisioned, platform, replica bool, kind string, signin bool) bool {
	return derivesName(provisioned, platform, replica, kind) && !signin
}

// recordPublicHost is a record's public_host: records are provisioned, so
// the name host where the account has one, unless the record is a replica
// or a sidecar (derivesName) or carries a sign-in gate (advertisesName); ""
// when it would be the host itself.
func recordPublicHost(c *hostCanon, rec provision.Record) string {
	if !advertisesName(true, false, rec.Role == "replica", rec.KindOrDefault(), rec.SignIn != nil) {
		return ""
	}
	return c.public(rec.Host)
}

// routePublicHost is a registry row's public_host, by the same rule.
func routePublicHost(c *hostCanon, rt registry.Route) string {
	if !advertisesName(rt.Provisioned, rt.Platform, rt.Replica, rt.Kind, rt.SignIn != "") {
		return ""
	}
	return c.public(rt.Host)
}

// channelFlashHost is host, one of acct/app's channelHosts, as the canary
// create flash names it: the name host only when what is known about host
// says a box derives a name for it (derivesName). That is the console box's
// registry row at host, or, with no row there, the app's instance record
// at host (records are provisioned; a replica record is not eligible).
// Anything else (a sidecar record, which is not an instance record; a
// registry or record that cannot be read) leaves the host as it is: the
// flash never names an address no box derives.
func (s *Server) channelFlashHost(ctx context.Context, c *hostCanon, acct, app, host string) string {
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return host
	}
	routes, err := reg.List()
	if err != nil {
		return host
	}
	for _, rt := range routes {
		if rt.Host == host {
			if !advertisesName(rt.Provisioned, rt.Platform, rt.Replica, rt.Kind, rt.SignIn != "") {
				return host
			}
			return c.host(host)
		}
	}
	if s.cfg.Releases == nil {
		return host
	}
	rec, _, err := s.readRecord(ctx, acct, app, host)
	if err != nil || rec == nil || !advertisesName(true, false, rec.Role == "replica", rec.KindOrDefault(), rec.SignIn != nil) {
		return host
	}
	return c.host(host)
}

// canonicalViews sets the shown host of every host views carry: each
// route's PublicHost (for a route whose name a box derives), and from those
// each canary's PublicHosts and each ladder route's PublicHost. Host stays
// as it is everywhere.
func (c *hostCanon) canonicalViews(views []AppView) {
	for i := range views {
		v := &views[i]
		shown := map[string]string{}
		for j := range v.Routes {
			rt := &v.Routes[j]
			if advertisesName(rt.Provisioned, rt.Platform, rt.Replica, rt.Kind, rt.SignIn) {
				rt.PublicHost = c.host(rt.Host)
				shown[rt.Host] = rt.PublicHost
			}
		}
		for j := range v.Canaries {
			cv := &v.Canaries[j]
			cv.PublicHosts = make([]string, len(cv.Hosts))
			for k, h := range cv.Hosts {
				cv.PublicHosts[k] = shownHost(h, shown[h])
			}
		}
		for _, rung := range v.Ladder {
			for _, ch := range rung.Channels {
				for k := range ch.Routes {
					ch.Routes[k].PublicHost = shown[ch.Routes[k].Host]
				}
			}
		}
	}
}

// shownHost is public when it is set, else host: the host a page shows and
// links to. A view built without a hostCanon shows its hosts as they are.
func shownHost(host, public string) string {
	if public != "" {
		return public
	}
	return host
}

// shownRouteHost is host as routes show it: the PublicHost of the route at
// host, or host itself when no route is there or none carries one.
func shownRouteHost(routes []RouteView, host string) string {
	for _, rt := range routes {
		if rt.Host == host {
			return shownHost(rt.Host, rt.PublicHost)
		}
	}
	return host
}

// appApex is the app page's address, apexHost over the viewed account's own
// routes (summarize's rule), as it is and as it is shown.
func (p page) appApex() (host, shown string) {
	if p.Detail == nil || p.Account == nil {
		return "", ""
	}
	var mine []RouteView
	for _, rt := range p.Detail.Routes {
		if rt.Account == p.Account.Sqid {
			mine = append(mine, rt)
		}
	}
	host = apexHost(mine)
	return host, shownRouteHost(mine, host)
}

// AppNameURL is the app header's link, the app's name URL: set only when
// the account has a subdomain and the app's address is under its sqid, so
// every other app's header is as it was.
func (p page) AppNameURL() string {
	if host, shown := p.appApex(); shown != host {
		return shown
	}
	return ""
}

// AppPermanentURL is the sqid URL the header shows under AppNameURL, as
// the permanent address; "" whenever AppNameURL is.
func (p page) AppPermanentURL() string {
	if host, shown := p.appApex(); shown != host {
		return host
	}
	return ""
}

// SqidURLLabel labels the sqid URL wherever a page shows it second
// (console.app.sqid_url.label).
func (page) SqidURLLabel() string { return appSqidURLLabelCopy }
