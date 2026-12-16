package edge

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// demoAuthority returns a classification name even for malformed authorities.
// Only a valid authority can select a route. Ordinary requests keep their
// existing host handling; this normalization is solely for demo refusal.
func demoAuthority(authority string) (host string, valid bool) {
	name := authority
	if h, _, err := net.SplitHostPort(name); err == nil {
		name = h
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if i := strings.LastIndexByte(name, '@'); i >= 0 {
		name = name[i+1:]
	}
	// Also classify bracketed names without a valid host:port split. DNS
	// names in brackets cannot match either valid raw spelling below.
	name = strings.TrimPrefix(name, "[")
	if i := strings.IndexAny(name, "]:/\\?#"); i >= 0 {
		name = name[:i]
	}
	host = strings.TrimRight(name, ".")
	if !demo.ValidDomain(host) {
		return host, false
	}
	raw := strings.ToLower(authority)
	if raw == host {
		return host, true
	}
	if port, ok := strings.CutPrefix(raw, host+":"); ok && port != "" {
		for i := range len(port) {
			if port[i] < '0' || port[i] > '9' {
				return host, false
			}
		}
		n, err := strconv.Atoi(port)
		return host, err == nil && n > 0 && n <= 65535
	}
	return host, false
}

// demoRefusalNames retains marked identities even when reload drops their
// routes. Otherwise a malformed descriptor outside the reserved domain could
// reach an ordinary fallback, or an alias could reach a parent's catch-all.
func demoRefusalNames(m map[string]upstream, routes []registry.Route, aliases []registry.RouteAlias) map[string]bool {
	names := make(map[string]bool)
	for _, route := range routes {
		if route.IsDemo() {
			host, _ := demoAuthority(route.Host)
			names[host] = true
		}
	}
	for host, up := range m {
		if up.route.IsDemo() {
			name, _ := demoAuthority(host)
			names[name] = true
		}
	}
	for _, alias := range aliases {
		source, _ := demoAuthority(alias.Host)
		if up, exists := m[alias.Alias]; names[source] && (!exists || up.route.IsDemo()) {
			name, _ := demoAuthority(alias.Alias)
			names[name] = true
		}
	}
	return names
}

// refuseDemoRequest runs before ordinary fallback responses.
func (e *Edge) refuseDemoRequest(w http.ResponseWriter, r *http.Request) bool {
	return e.handleDemoRequest(w, r, false)
}

// Port 80 never dispatches or debits demo traffic. HTTPS checks the serving
// gate again when the visitor follows the redirect.
func (e *Edge) redirectDemoRequest(w http.ResponseWriter, r *http.Request) bool {
	host, valid := demoAuthority(r.Host)
	if valid && e.demoMovedPage(w, r, host) {
		return true
	}
	up, ok := e.selectUpstream(r, host, r.URL.Path).sameBox()
	if !valid || !ok || !up.route.IsDemo() || !e.demoRouteOK(host, up.route) || up.alias || up.platformAlias || !e.demo.EdgeProtections || !e.demoTrafficAllowed(up.route) {
		return e.refuseDemoRequest(w, r)
	}
	r = r.Clone(r.Context())
	r.Host = host
	w = e.beginDemoResponse(w, r)
	target := url.URL{Scheme: "https", Host: host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery, ForceQuery: r.URL.ForceQuery}
	w.Header().Set("Location", target.String())
	w.WriteHeader(http.StatusPermanentRedirect)
	return true
}

func (e *Edge) handleDemoRequest(w http.ResponseWriter, r *http.Request, serve bool) bool {
	host, valid := demoAuthority(r.Host)
	if valid && e.demoHost(host) && e.demoMovedPage(w, r, host) {
		return true
	}
	marked := false
	if names := e.demoNames.Load(); names != nil {
		marked = (*names)[host]
	}
	up, ok := e.selectUpstream(r, host, r.URL.Path).sameBox()
	if !e.demoReserved(host) && !marked && !(ok && up.route.IsDemo()) {
		return false
	}
	// The sign-in rule before any app traffic (signin.go): this entry can
	// call serveDemoTraffic directly.
	if e.signinDemoGuard(w, r, up, ok) {
		return true
	}
	if serve && valid && ok && up.route.IsDemo() && e.demoRouteOK(host, up.route) && !up.alias && !up.platformAlias {
		e.serveDemoTraffic(w, r, up)
		return true
	}
	w = e.beginDemoResponse(w, r)
	if !valid {
		serveDemoPlain(w, r, http.StatusBadRequest, "DEMO-GONE")
	} else if !ok || !up.route.IsDemo() || !e.demoRouteOK(host, up.route) || up.alias || up.platformAlias {
		serveDemoPlain(w, r, http.StatusNotFound, "DEMO-GONE")
	} else {
		serveDemoPlain(w, r, http.StatusServiceUnavailable, "DEMO-UNAVAILABLE")
	}
	return true
}

func demoEdgeConfig() demo.Config {
	return demo.Config{EdgeProtections: os.Getenv("CARLOS_DEMO_EDGE_PROTECTIONS") == "1", Account: os.Getenv("CARLOS_DEMO_ACCOUNT"), Fleet: os.Getenv("CARLOS_DEMO_FLEET"), Domain: os.Getenv("CARLOS_DEMO_DOMAIN")}
}

// demoHost recognizes one direct label independently of the route table.
func (e *Edge) demoHost(host string) bool {
	return host == strings.ToLower(host) && provision.ValidHost(host, e.demo.Domain)
}

func (e *Edge) demoReserved(host string) bool {
	domain := e.demo.Domain
	return domain != "" && (host == domain || strings.HasSuffix(host, "."+domain))
}

func (e *Edge) demoRouteOK(host string, r registry.Route) bool {
	if !r.IsDemo() {
		return !e.demoReserved(host) && !(e.demo.Fleet != "" && r.Region == "fleet/"+e.demo.Fleet) && !(e.demo.Account != "" && r.Account == e.demo.Account)
	}
	fleet, ok := registry.FleetPlacement(r.Region)
	if !ok || !e.demoHost(host) || host != r.Host || r.Platform || r.Canary || r.Runtime != "" || r.Tunnel != "" || r.DemoExpiresAt <= time.Now().Unix() {
		return false
	}
	if !r.IsForward() && (r.Kind != "instance" || !r.Hibernate || r.Socket != provision.NestedSocket(host) || r.Assigned == "" || r.Moved) {
		return false
	}
	if r.IsForward() && (r.FleetLabel == "" || r.FleetBox != r.FleetLabel) {
		return false
	}
	d := demo.Descriptor{ID: r.DemoID, Host: r.DemoHost, Lifetime: r.DemoLifetime, ExpiresAt: r.DemoExpiresAt}
	return e.demo.ValidateBinding(d, r.Account, r.App, host, r.DemoLifetime, fleet) == nil
}

// The final fold cannot turn a customer alias, prefix or regional override
// into a second name for a demo, or override its reserved exact host.
func (e *Edge) filterDemoRoutes(m map[string]upstream, routes []registry.Route) {
	sockets := map[string]bool{}
	for _, r := range routes {
		if r.IsDemo() && r.Socket != "" {
			sockets[r.Socket] = true
		}
	}
	for host, up := range m {
		if !e.demoRouteOK(host, up.route) || up.route.IsDemo() && (up.alias || up.platformAlias) || !up.route.IsDemo() && sockets[up.route.Socket] {
			delete(m, host)
			continue
		}
		if up.route.IsDemo() {
			up.paths = nil
			m[host] = up
			continue
		}
		for prefix, target := range up.paths {
			if dst, ok := m[target]; e.demoReserved(target) || ok && dst.route.IsDemo() {
				delete(up.paths, prefix)
			}
		}
	}
}

func demoWildcardDomains(getenv func(string) string) []string {
	out := splitDomains(getenv("CARLOS_WILDCARD_DOMAINS"))
	if d := getenv("CARLOS_DEMO_DOMAIN"); demo.ValidDomain(d) && !containsString(out, d) {
		out = append(out, d)
	}
	return out
}

// Reserved names never use another host's catch-all, even at the zone apex.
func (e *Edge) lookupDemoAware(m map[string]upstream, host string) (upstream, bool) {
	if e.demoReserved(host) {
		up, ok := m[host]
		return up, ok && e.demoRouteOK(host, up.route)
	}
	return lookupIn(m, host)
}

// Only independently verified lifecycle evidence can serve a moved notice.
func (e *Edge) demoMovedPage(w http.ResponseWriter, r *http.Request, host string) bool {
	return e.serveDemoMoved(w, r, host)
}
