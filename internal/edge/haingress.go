package edge

import (
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
)

const HAUnavailableMessage = "This instance cannot wake right now. Please try again shortly."

func HAUnavailableResponse(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(holderHeader, "none")
	MarkAnswered(r)
	Unavailable(w, "ha-unavailable", HAUnavailableMessage, 10)
}

type haIngressLookup func(string) (registry.Route, bool)

// SetHAIngressLookup installs a memory-only lookup. A known name with a zero
// route is unavailable; only a complete publication may remove that name.
func (e *Edge) SetHAIngressLookup(lookup func(string) (registry.Route, bool)) {
	fn := haIngressLookup(lookup)
	e.haIngress.Store(&fn)
}

func (e *Edge) ingressRoute(host string) (registry.Route, bool) {
	if fn := e.haIngress.Load(); fn != nil && *fn != nil {
		return (*fn)(host)
	}
	return registry.Route{}, false
}

func (e *Edge) localPoolEligible(rt registry.Route) bool {
	if gate, ok := e.act.(interface{ LocalEligible(registry.Route) bool }); ok {
		return gate.LocalEligible(rt)
	}
	return true
}

// routeHAIngress runs after region admission and before any miss or alias
// backhaul. Name authority selects the primary; metadata never becomes an upstream.
//
// host is the request's own name: the wire Host every forward and handover
// carries and signs (moveGate, frontForwardHAIngress). routeName is the name
// whose route every HA decision here is judged under (path routes, spec
// §5.7): the HA ingress projection, the name resolution and its local claim,
// and the blocked set. It is host, except when a front route's prefix on
// host selected a local target (requestSelection.haRouteName), when it is
// the target's route host. A selected up is always the target route's own entry, never an alias
// (selectedEntry resolves a platform-alias target to its instance), so its
// claim class and the platform-alias exemptions below are exactly those of a
// request naming routeName.
func (e *Edge) routeHAIngress(w http.ResponseWriter, r *http.Request, host, routeName string, up upstream, local bool) bool {
	rt, known := e.ingressRoute(routeName)
	var claims []edgesfile.NameClaim
	if local {
		name := routeName
		if !e.servesExactly(routeName) {
			name = up.route.Host
		}
		class := edgesfile.NameRoute
		target := ""
		if up.alias {
			class = edgesfile.NameAlias
			target = up.route.Host
		}
		claims = append(claims, edgesfile.NameClaim{Name: name, Class: class, TargetHost: target, Account: registry.EffectiveAccount(up.route.Account), App: up.route.App, Incarnation: up.route.Incarnation, ServingSeq: up.route.ServingSeq, Stamp: int64(up.route.ClaimStamp), Local: true, Eligible: true})
	}
	resolved := e.homes.Load().resolveName(routeName, claims, false)
	name := routeName
	if !known && resolved.Authority.Name != routeName {
		if i := strings.IndexByte(routeName, '.'); i > 0 {
			name = "*" + routeName[i:]
			rt, known = e.ingressRoute(name)
		}
	}
	// Accepted record/alias evidence participates in the same exact/catch-all
	// ordering. An existing held exact name must not gain a serving substitute.
	if known && rt.HA && resolved.Authority.Name != name {
		class, target := edgesfile.NameRoute, ""
		if rt.Host != name {
			class, target = edgesfile.NameAlias, rt.Host
		}
		claims = append(claims, edgesfile.NameClaim{Name: name, Class: class, TargetHost: target, Account: rt.Account, App: rt.App, Incarnation: rt.Incarnation, ServingSeq: rt.ServingSeq, Local: true, Eligible: true})
		resolved = e.homes.Load().resolveName(routeName, claims, false)
	}
	if !known && resolved.State != edgesfile.NameAbsent {
		primary := resolved.Authority.Name
		if resolved.Authority.Class == edgesfile.NameAlias {
			primary = resolved.Authority.TargetHost
		}
		rt, known = e.ingressRoute(primary)
	}
	if local && (!up.hibernating || up.route.IsForward() || up.platformAlias || up.viaTunnel) && known && rt.Host == "" {
		return false
	}
	if local && up.route.HA && e.localPoolEligible(up.route) && (!known || rt.Host == "" || !rt.HA) {
		return false
	}
	if !known {
		if local && up.hibernating && !up.route.IsForward() && !up.platformAlias && !up.viaTunnel && !e.localPoolEligible(up.route) {
			HAUnavailableResponse(w, r)
			return true
		}
		return false
	}
	if e.admissionRefuses(w, r, rt, ArmNone) {
		return true
	}
	if rt.Host == "" || !rt.HA || resolved.State == edgesfile.NameHeld {
		HAUnavailableResponse(w, r)
		return true
	}
	if blocked := e.haIngressBlocked.Load(); blocked != nil && ((*blocked)[routeName] || (*blocked)[rt.Host]) {
		HAUnavailableResponse(w, r)
		return true
	}
	if resolved.State == edgesfile.NameDialable {
		c := resolved.Authority
		target := c.Name
		if c.Class == edgesfile.NameAlias {
			target = c.TargetHost
		}
		if target != rt.Host || c.Account != rt.Account || c.App != rt.App || c.Incarnation != rt.Incarnation || c.ServingSeq != rt.ServingSeq {
			HAUnavailableResponse(w, r)
			return true
		}
	}
	if local && e.localPoolEligible(rt) && e.localPoolEligible(up.route) && up.route.Host == rt.Host && up.route.Account == rt.Account && up.route.App == rt.App && up.route.Pool == rt.Pool && up.route.Incarnation == rt.Incarnation && up.route.ServingSeq == rt.ServingSeq && up.route.HA {
		return false
	}
	// The handover decision (handover.go), on the primary route chosen
	// above. This path never serves here, so a ticket ends at once.
	_, door := doorCallerFrom(r.Context())
	r, answered := e.moveGate(w, r, host, rt, false, !door && !fromTunnel(r.Context()) && !linkedRequest(r.Context()))
	if answered {
		return true
	}
	return e.frontForwardHAIngress(w, r, host, rt)
}

// frontForwardHAIngress is terminal: routing metadata can only forward or refuse.
func (e *Edge) frontForwardHAIngress(w http.ResponseWriter, r *http.Request, host string, rt registry.Route) bool {
	if hopVerified(r.Context()) || fromTunnel(r.Context()) || linkedRequest(r.Context()) {
		HAUnavailableResponse(w, r)
		return true
	}
	if _, door := doorCallerFrom(r.Context()); door {
		HAUnavailableResponse(w, r)
		return true
	}
	fw, ok := e.act.(HAForwarder)
	if !ok || rt.Host == "" || !rt.HA {
		HAUnavailableResponse(w, r)
		return true
	}
	snapshot := func() boxchoice.WakeSnapshot { return e.homes.Load().wakeSnapshot(rt, time.Now()) }
	var d ForwardDecision
	if markedRequest(r) {
		mem, ok := fw.(HAForwarderFromMemory)
		if !ok || !isHeldStreamRequest(r) {
			HAUnavailableResponse(w, r)
			return true
		}
		d, ok = mem.ForwardTargetFromMemory(rt, snapshot)
		if !ok {
			HAUnavailableResponse(w, r)
			return true
		}
	} else {
		d = fw.ForwardTarget(r.Context(), rt, snapshot)
	}
	if d.Unavailable || d.Refuse || d.Ref == "" {
		HAUnavailableResponse(w, r)
		return true
	}
	res := e.forwardHAAndNote(w, r, host, rt, fw, d)
	if res.Outcome == ForwardNotInView {
		HAUnavailableResponse(w, r)
	}
	return true
}
