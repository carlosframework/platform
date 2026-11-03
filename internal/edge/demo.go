package edge

import (
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func demoEdgeConfig() demo.Config {
	return demo.Config{Account: os.Getenv("CARLOS_DEMO_ACCOUNT"), Fleet: os.Getenv("CARLOS_DEMO_FLEET"), Domain: os.Getenv("CARLOS_DEMO_DOMAIN")}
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
