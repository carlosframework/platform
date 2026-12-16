package edge

// Path routes across boxes (#186, spec §5.4 and §5.7): the hop a remote
// selection makes. A prefix on the front name H selects a target route T on
// another box, and the request crosses as an ordinary backhaul for T in every
// respect but its wire Host and MAC, which stay H's.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

// backhaulRouteTo is backhaulTo for a request whose wire Host (signed, SNI,
// sent) is wireHost while every holder, alternative and handover decision is
// keyed on routeHost. backhaulTo(w, r, h, ...) == backhaulRouteTo(w, r, h, h, ...).
//
// The split (spec §5.7): wireHost is the request's own Host, the name the app
// is asked for, the hop's MAC and SNI, and the transport's pool key
// (hopTo). routeHost is the route the hop is for: the holder cache, the
// suspect-box and handover alternatives, the holder drops, and the log lines
// naming the host a holder was learned for. owner is routeHost's backhaul
// owner, and eip and box are where routeHost is served.
//
// The hopVerified guard is FIRST, as in backhaul: one hop, ever. A request
// that arrived as a verified hop is refused here, not forwarded, whichever
// route it would have been for. It answers false only when no mesh key is
// mirrored.
func (e *Edge) backhaulRouteTo(w http.ResponseWriter, r *http.Request, wireHost, routeHost, eip, box string, owner backhaulOwner) bool {
	m := e.homes.Load()
	if hopVerified(r.Context()) {
		m.staleHopRefusal(w, wireHost)
		return true
	}
	if eip == "" {
		AdmissionResponse(w, r)
		return true
	}
	// Sign with the mirror's cached pair, .next preferred (signingKey, mesh.go)
	// — never a store read on the request path. NO KEY MEANS NO DIAL: signHop
	// would happily HMAC under an empty key, the home edge would refuse the
	// result, and the request would have crossed a region to be served as an
	// ordinary client with its forwarding chain stripped. Falling through to
	// the unknown-host answer is both cheaper and honest about the deployment
	// being mid-bootstrap.
	key := signingKey(m.meshKeys())
	if len(key) == 0 {
		e.logThrottled("backhaul-no-mesh-key", fmt.Sprintf("%s is homed on %s but no mesh key is mirrored — not dialling (the request gets the unknown-host answer until the key lands)", hopName(wireHost, routeHost), box))
		return false
	}
	// A login POST's body is read here, before a slot toward the home box
	// is taken (hopTo), and goes on whole: the home edge reads it the same
	// way (readLoginBody) and judges it. Streamed instead, a client that
	// sent the headers and held the body back held a slot for as long as it
	// liked, and the box's cap of them (backhaulMaxInflight) is shared by
	// every host on that box: a few unfinished forms answered 503 for all
	// of them (hunt H5-M5).
	if _, ok := e.bufferBody(w, r, false); !ok {
		return true
	}
	eip, box = e.backhaulTarget(routeHost, eip, box, owner)
	e.backhaulAttempt(w, withForwardAttempts(r), wireHost, routeHost, eip, box, key, owner, nil)
	return true
}

// hopName is how a backhaul's log lines name what it carries: the host
// alone for an ordinary backhaul, and the wire host with its route for a
// path hop, so an operator reading a failure sees both names.
func hopName(wireHost, routeHost string) string {
	if wireHost == routeHost {
		return wireHost
	}
	return wireHost + " (route " + routeHost + ")"
}

// servePathRemote answers a non-hop request whose selection is Remote:
// backhaulRouteTo(w, r, host, rt.Target, rt.Route.Dial, rt.Route.Box, rt.Route.Owner).
// Never reached on a verified hop (selectUpstream settles that), a door call
// or a pinned request, none of which selects across boxes.
//
// host is ServeHTTP's request host after its port strip, exactly what an
// ordinary backhaul signs: the receiving box verifies the MAC against its own
// literal request host. The receiving box selects again, from Host and path,
// and serves only a local answer (spec §5.4).
//
// It always answers. With no mesh key mirrored (backhaulRouteTo's one false)
// the request still belongs to the target, so nothing on this box answers it
// instead (not the front's route, not its declared assets): the 503 a known
// remote owner gets when it cannot be reached (serveNameOwner).
//
// The target is another app: the two sign-in cookies never go with the hop
// (sign-in gate spec §9), and an unreadable one is refused here.
func (e *Edge) servePathRemote(w http.ResponseWriter, r *http.Request, host string, rt *remoteTarget) bool {
	if !stripSigninCookies(w, r) {
		return true
	}
	if !e.backhaulRouteTo(w, r, host, rt.Target, rt.Route.Dial, rt.Route.Box, rt.Route.Owner) {
		AdmissionResponse(w, r)
	}
	return true
}

// pathLRUAllowed reports whether a request dispatched to up may use the
// response LRU at all, in either direction (spec §7.2, rev 5.1): never for a
// case 3 target (up.front set: a front this box does not serve selected a
// target here). Its responses would be keyed on the front's name, which on
// this box may also be answered by a catch-all of another tenancy, and no
// purge here can reach them: Carlos-Purge-Host naming a front this box does
// not serve is skipped as unserved, as it always was. Not looking up keeps a
// catch-all's entry under the front from ever answering a case 3 request;
// not storing leaves nothing under the front that only the target could
// purge. Case 1 (front and target both here) is cached as before.
func pathLRUAllowed(up upstream) bool {
	return up.front == nil
}

// frontMarkHolds reports whether up is a case 3 target (selectAcross: a front
// this box does not serve) whose front mark names host and still matches the
// home map's exact row for host: a front route with the same account, app,
// stamp and incarnation. A wildcard or alias match never carries a mark.
func (e *Edge) frontMarkHolds(host string, up upstream) bool {
	f := up.front
	if f == nil || f.Host != host {
		return false
	}
	fi, ok := e.homes.Load().exactPathRoute(host)
	return ok && fi.Front && fi.Account == f.Account && fi.App == f.App && fi.Stamp == f.Stamp && fi.Incarnation == f.Incarnation
}

// ownerVerdict is the ownership block's decision for a request's name.
type ownerVerdict int

const (
	// ownerLocal: serve the selection here. The ONLY verdict under which
	// a request is served on this box, and the only one under which an
	// upgrade is reserved or kept.
	ownerLocal ownerVerdict = iota
	// ownerHeld: the exact name is held; refused (503), even on a hop.
	ownerHeld
	// ownerElsewhere: another box owns the name (the resolution says
	// which) and this box can send it there: the backhaul (or the far
	// asset catch), the stale-hop refusal on a hop, the unknown-host answer
	// to a door call.
	ownerElsewhere
	// ownerRefused: another box owns the name but nothing can sign a hop
	// to it while the owner is admission-aware or the request is a case 3
	// target; or a case 3 target whose front mark no longer holds and whose
	// name no other box owns. Refused (503), never served unchecked.
	ownerRefused
)

// nameOwnerVerdict is the ownership block's whole decision, with no side
// effect: serve here, refuse, or send elsewhere. ServeHTTP acts on it
// (serveNameOwner) and an admitted upgrade's reservation and sweep keep only
// ownerLocal (upgradeSelection), so a request and an upgrade on the same
// name and path are always judged alike (TestUpgradeOwnershipAgreesWithDispatch).
//
// It includes the legacy local fallback: a name another box owns, on a
// request that is neither a hop nor a door call, when no mesh key is
// mirrored (nothing can sign the backhaul, and the far asset catch needs the
// key too), is served here (ownerLocal) unless the owner is admission-aware
// or the request is a case 3 target (ownerRefused).
//
// The NAME is judged by the request Host's own entry here (sel.Front: an
// exact route, an attached alias, a catch-all), never by a path-selected
// target's entry, which would hide the front's alias class. A name this box
// does not serve exactly, or reaches through an attached alias, is resolved
// against peer ownership. The one exception (spec §5.5): a case 3 target
// whose front mark still holds (frontMarkHolds) is served here without it;
// one whose mark no longer holds (the front was re-owned or withdrawn since
// selection) is always resolved, and refused when no other box owns it.
func (e *Edge) nameOwnerVerdict(host string, sel requestSelection, hopped, isDoor bool) (ownerVerdict, edgesfile.NameResolution) {
	up := sel.Up
	if e.frontMarkHolds(host, up) {
		return ownerLocal, edgesfile.NameResolution{}
	}
	id := up
	if sel.FrontOK {
		id = sel.Front
	}
	exact := e.servesExactly(host)
	attached := id.alias && !id.platformAlias
	if up.front == nil && exact && !attached {
		return ownerLocal, edgesfile.NameResolution{}
	}
	name := host
	if !exact {
		if i := strings.IndexByte(host, '.'); i > 0 {
			name = "*" + host[i:]
		}
	}
	class := edgesfile.NameRoute
	if attached {
		class = edgesfile.NameAlias
	}
	local := edgesfile.NameClaim{Name: name, Class: class, Account: registry.EffectiveAccount(id.route.Account), App: id.route.App,
		Stamp: int64(id.route.ClaimStamp), Incarnation: id.route.Incarnation, ServingSeq: id.route.ServingSeq, Eligible: true, Local: true}
	if class == edgesfile.NameAlias {
		local.TargetHost = id.route.Host
	}
	m := e.homes.Load()
	resolved := m.resolveName(host, []edgesfile.NameClaim{local}, false)
	switch {
	case resolved.State == edgesfile.NameHeld:
		return ownerHeld, resolved
	case resolved.State == edgesfile.NameDialable && !resolved.Serving.Local && (resolved.AdmissionAware || (!hopped && !isDoor)):
		// backhaulTo answers an empty dial address itself (503), ahead of
		// the key check, so only a dialable owner with no key falls back.
		if hopped || isDoor || resolved.Serving.Dial == "" || len(signingKey(m.meshKeys())) > 0 {
			return ownerElsewhere, resolved
		}
		if resolved.AdmissionAware || up.front != nil {
			return ownerRefused, resolved
		}
		return ownerLocal, resolved
	case up.front != nil:
		return ownerRefused, resolved
	}
	return ownerLocal, resolved
}

// serveNameOwner is ServeHTTP's ownership block: it acts on
// nameOwnerVerdict and reports whether it answered. It falls through (serves
// here) exactly when the verdict is ownerLocal. A held exact name refuses
// even a signed hop; a hop or door request never starts another backhaul
// here.
func (e *Edge) serveNameOwner(w http.ResponseWriter, r *http.Request, host string, sel requestSelection, hopped, isDoor bool) bool {
	v, resolved := e.nameOwnerVerdict(host, sel, hopped, isDoor)
	switch v {
	case ownerLocal:
		return false
	case ownerHeld, ownerRefused:
		AdmissionResponse(w, r)
		return true
	}
	if hopped {
		e.homes.Load().staleHopRefusal(w, host)
		return true
	}
	if isDoor {
		e.unknownHost(w, r)
		return true
	}
	if e.serveAssetFar(w, r, host) || e.backhaulTo(w, r, host, resolved.Serving.Dial, resolved.Serving.Box, backhaulOwnerOf(resolved.Authority)) {
		return true
	}
	// The verdict saw a key, and the backhaul found none: the key went
	// between the two reads. The name was judged to belong elsewhere, so it
	// is not served here (only ownerLocal is); the next request judges again.
	AdmissionResponse(w, r)
	return true
}

// upgradeSelection is the selection an admitted upgrade is re-checked against
// (reserveUpgrade, sweepUpgrades): host and urlPath selected as the request
// that admitted it was, from that request's context (its pin, door caller,
// verified hop and door hop marks), so a target selected for a front this
// box does not serve (case 3) still maps to the tenancy it was admitted
// under while its front holds. A Remote selection is no upstream here, and
// neither is one ServeHTTP's ownership block would not serve here: only
// nameOwnerVerdict's ownerLocal keeps it, the verdict under which dispatch
// serves locally, so a name another box now owns, or holds, loses its
// upgrade whatever tenancy a local catch-all would lend it, and a name the
// legacy no-key fallback serves here keeps it.
func (e *Edge) upgradeSelection(ctx context.Context, host, urlPath string) (upstream, bool) {
	sel := e.selectUpstream(new(http.Request).WithContext(ctx), host, urlPath)
	if !sel.OK {
		return upstream{}, false
	}
	if _, pinned := linkPinFrom(ctx); !pinned {
		_, isDoor := doorCallerFrom(ctx)
		if v, _ := e.nameOwnerVerdict(host, sel, hopVerified(ctx), isDoor); v != ownerLocal {
			return upstream{}, false
		}
	}
	return sel.Up, true
}

// copyPathGateAcross is the answer to a gate login whose page lives on
// another box (spec §7.3). Approved copy (Paul, 2026-11-20): change it only
// through copy review.
const copyPathGateAcross = "This page\u2019s sign-in isn\u2019t available at this address. Open the page from its own address to sign in."

// loginLookupPath is the path a gate login POST is re-selected by: the PATH
// of its `next`, never the raw string. The 401 page's next is
// SafeNext(r.URL.RequestURI()), so it carries the query the visitor was
// refused on and it is percent-ENCODED, while the prefix map is keyed on
// decoded segments, the way r.URL.Path arrives for an ordinary request.
// Splitting the raw string makes firstSegment("/paulca?tab=1")
// "paulca?tab=1", which matches nothing and drops the login onto the FRONT
// route: the wrong hash judges the password and the cookie is signed for the
// wrong host. Parsing first drops the query and the fragment and decodes the
// segments, so both shapes land where the refusal did. Anything that will
// not parse is "/", the host's own route.
func loginLookupPath(r *http.Request) string {
	next := gate.SafeNext(r.PostForm.Get("next"))
	if u, err := url.ParseRequestURI(next); err == nil && u.Path != "" {
		return u.Path
	}
	return "/"
}

// refuseLoginAcross answers a gate login POST whose `next` matched a prefix
// whose target is a target route served on another box (loginTargetAcross,
// spec rev 5.2 §7.3). The password cannot be judged here (the target's box
// holds its hash, and the body would have to cross first), and the front's
// gate must never judge it, so the login is refused before any hash is
// chosen or cookie issued. It reports whether it answered.
//
// sel is the login block's selection on loginLookupPath; host is the
// request's host, for the log line.
func (e *Edge) refuseLoginAcross(w http.ResponseWriter, r *http.Request, host string, sel requestSelection) bool {
	if !e.loginTargetAcross(r, sel) {
		return false
	}
	e.logThrottled("path-login "+host, fmt.Sprintf(
		"gate login on %s refused: its page's prefix %q names %s, served on another box, and the password is judged only there", host, sel.Prefix, sel.Target))
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusConflict)
	io.WriteString(w, copyPathGateAcross)
	return true
}

// loginTargetAcross reports whether a login's selection names a target that
// is not served same-box but is served across boxes:
//
//   - no prefix matched (a pinned login has none), or the matched target is
//     served here for a front this box serves: false, judged here as before;
//   - a door caller, or a door-marked hop: false. Door calls never cross
//     boxes (§7.4), and the door's scope is checked after the login block;
//   - Remote (case 2, or case 3 with a remote target), or Up.front (case 3,
//     target served here for a front this box does not serve): true;
//   - otherwise the selection fell back to the front (a verified hop, which
//     never takes a remote answer, or a map a tick behind): true only when
//     the front is a front route that would select across boxes
//     (FrontAccount set by selection) and the home map's exact row for the
//     target, published by another box, is a target route of that account.
//     A front that may never send a prefix across (an alias, a catch-all, a
//     regional name, a non-PathFront route) serves the page itself, and a
//     target that is not a target route anywhere (missing, another
//     account's, an attached alias) is served by the front too: false, so
//     the front's gate judges its login, as before.
func (e *Edge) loginTargetAcross(r *http.Request, sel requestSelection) bool {
	if sel.Prefix == "" || (sel.LocalTarget && sel.Up.front == nil) {
		return false
	}
	if _, door := doorCallerFrom(r.Context()); door || hopDoorFrom(r.Context()) {
		return false
	}
	if sel.Remote != nil || sel.Up.front != nil {
		return true
	}
	if sel.FrontAccount == "" {
		return false
	}
	m := e.homes.Load()
	info, ok := m.exactPathRoute(sel.Target)
	return ok && info.Target && info.Account == sel.FrontAccount && info.Box != m.self
}
