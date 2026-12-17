// Pointing a bought domain at an app (domain registration Plan 2a, spec
// §11): an app-scoped door beside the attach door (appdomains.go), with the
// attach door's gate plus domainBuyReady. It writes the bought zone's
// canonical pointed set and then attaches the apex and www with the same
// attachDomain call the attach door makes. It adds no admission or retry
// logic of its own: destination admission (linked, temporary, plan, claims
// held by another app or account, pending proofs) is attachDomain's, and a
// retry of the same call completes a partial or pending attach. The one
// thing it adds: a purge keeps a purged app's claims (spec §11.7), so
// before each attach it releases this account's claim on the host when
// that claim's app no longer exists (takeOverPurgedClaim).
//
// Moving a domain between apps is Detach on its current app, then Point.
package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/zonehost"
)

// handleAppDomainPoint is POST /a/{sqid}/apps/{app}/domains/point, form
// field "domain". The gate is handleAppDomainAttach's, in its order
// (session and app via accountApp, CSRF, owner with the byte-identical
// 404), then domainBuyReady: pointing is part of buying, which is off on a
// host-claim console.
func (s *Server) handleAppDomainPoint(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if role != RoleOwner || !s.domainBuyReady() {
		http.NotFound(w, r)
		return
	}
	domain := normalizePointDomain(r.FormValue("domain"))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	h, unhold := s.holdSigninShape() // spec §4.3, before any other lock
	defer unhold()
	pending, ref := s.pointBoughtDomain(ctx, h, acct, app, domain, addr)
	if ref != nil {
		s.renderDoorRefusal(w, r, ref)
		return
	}
	msg := domainPointCopy.Pointed
	if pending {
		msg = domainPointCopy.Waiting
	}
	s.setFlash(w, "ok", pointMessage(msg, domain, app))
	http.Redirect(w, r, appSettingsURL(acct.Sqid, app, "domains"), http.StatusSeeOther)
}

// handleAPIDomainPoint is the CLI twin: POST
// /api/cli/apps/{account}/{app}/domains/point {"domain"}. Unlike the attach
// API it admits no service role (registered with the zero Set); the
// handler requires a person, the app in this account (apiAccountApp, the
// membership check domainsGate makes), the owner and domainBuyReady, then
// the domains rate ceiling.
func (s *Server) handleAPIDomainPoint(w http.ResponseWriter, r *http.Request) {
	if !s.apiPerson(w, r) {
		return
	}
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	role, err := s.store.Role(acct.ID, addr)
	if err != nil || role != RoleOwner || !s.domainBuyReady() {
		http.NotFound(w, r)
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowDomains(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, domainBuyCopy["rate"])
		return
	}
	var in struct {
		Domain string `json:"domain"`
	}
	if !readJSONStrictLimit(w, r, &in, 8<<10) {
		return
	}
	domain := normalizePointDomain(in.Domain)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	h, unhold := s.holdSigninShape() // spec §4.3, before any other lock
	defer unhold()
	pending, ref := s.pointBoughtDomain(ctx, h, acct, app, domain, auditActor(p, acct))
	if ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"domain": domain, "app": app, "pending": pending})
}

// pointMessage fills a domainPointCopy line's {domain} and {app}.
func pointMessage(msg, domain, app string) string {
	return strings.NewReplacer("{domain}", domain, "{app}", app).Replace(msg)
}

func normalizePointDomain(domain string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
}

// pointBoughtDomain points acct's registered domain at app:
//
//  1. domain must be one of the account's registrations, else the neutral
//     not-found refusal; must have a zone here (a transferred domain's DNS
//     is hosted elsewhere: refused before any write, its addresses attach
//     on the app); and must have no purchase still in flight.
//     Terminal purchase states never become live again and a registered
//     domain cannot be bought twice, so this needs no lock shared with the
//     purchase pass.
//  2. The zone gets the canonical pointed set, so a repeat is a no-op. If
//     a later step refuses, the zone answers with the edge addresses for a
//     name no app claims, which serves nothing.
//  3. The apex, then www: a claim of this account whose app is gone is
//     released (takeOverPurgedClaim), then the host is attached with
//     attachDomain, as the purchase engine's captured step does. The first
//     refusal is returned as the attach door returns it.
//
// pending is true when either attach left its claim pending (#215: its
// proof is not visible yet, so nothing serves it). The doors then say the
// domain is waiting, never that it points at the app; pointing again once
// the proofs show finishes the attach.
func (s *Server) pointBoughtDomain(ctx context.Context, h signinHold, acct *Account, app, domain, principal string) (pending bool, ref *doorRefusal) {
	// A protected app takes no domain (spec §4), refused before the zone
	// is written.
	if ref := s.refuseIfSigninProtected(ctx, h, acct, app); ref != nil {
		return false, ref
	}
	if domain == "" {
		return false, &doorRefusal{Status: http.StatusNotFound}
	}
	reg, err := s.store.DomainRegistrationFor(ctx, acct.ID, domain)
	if err != nil {
		log.Printf("console: point %s/%s %s: registration: %v", acct.Sqid, app, domain, err)
		return false, pointUnavailable()
	}
	if reg == nil {
		return false, &doorRefusal{Status: http.StatusNotFound}
	}
	if reg.ZoneID == "" {
		// A transferred domain has no zone here (its DNS is hosted
		// elsewhere), so there is nothing to point: the attach door is its
		// way. The registration is the caller's own account's, so saying so
		// leaks nothing.
		return false, &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: domainDNSElsewhereCopy.PointRefused}
	}
	live, err := s.ownLiveDomainPurchase(ctx, acct.ID, domain)
	if err != nil {
		log.Printf("console: point %s/%s %s: purchases: %v", acct.Sqid, app, domain, err)
		return false, pointUnavailable()
	}
	if live != nil {
		return false, &doorRefusal{Status: http.StatusConflict, Msg: domainPointCopy.Buying}
	}
	// A plan without custom domains: refused here, before the zone is
	// written or a purged app's claim released, not by the attach after.
	if ref := s.customDomainRefusal(acct, domain); ref != nil {
		return false, ref
	}
	m, err := s.pointedManagedSet(ctx, domain, acct.Sqid)
	if err == nil {
		err = s.cfg.ZoneHost.SetManaged(ctx, zonehost.Zone{ID: reg.ZoneID, Domain: reg.Domain}, m)
	}
	if err != nil {
		log.Printf("console: point %s/%s %s: zone: %v", acct.Sqid, app, domain, err)
		return false, pointUnavailable()
	}
	retained, err := s.store.AppsIncludingTrashIn(acct.ID)
	if err != nil {
		log.Printf("console: point %s/%s %s: apps: %v", acct.Sqid, app, domain, err)
		return false, pointUnavailable()
	}
	for _, host := range []string{domain, "www." + domain} {
		if ref := s.takeOverPurgedClaim(ctx, h, acct, retained, host, principal); ref != nil {
			return false, ref
		}
		res, ref := s.attachDomain(ctx, h, acct, app, host, "", "", principal)
		if ref != nil {
			return false, ref
		}
		pending = pending || res.Pending
	}
	return pending, nil
}

// takeOverPurgedClaim releases host's claim when it is acct's and names an
// app that no longer exists (not in retained, live or in Trash): a purge
// keeps an app's claims (spec §11.7), and pointing the domain again is how
// the owner takes them over. The release is detach's owner-checked removal
// (releaseDomainHost), which retires a first-route record before the claim.
// No claim, a claim of an app that still exists, and another account's
// claim are left to attachDomain's own answer. A failed read or release is
// a refusal; pointing again retries.
func (s *Server) takeOverPurgedClaim(ctx context.Context, h signinHold, acct *Account, retained []string, host, principal string) *doorRefusal {
	c, err := domains.GetClaim(ctx, s.cfg.Releases, host)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		log.Printf("console: point %s: claim read: %v", host, err)
		return pointUnavailable()
	}
	if c.Account != acct.Sqid || slices.Contains(retained, c.App) {
		return nil
	}
	if ref := s.releaseDomainHost(ctx, h, acct, c.App, host, principal); ref != nil && ref.Status != http.StatusNotFound {
		// 404: gone already, or no longer that app's; attach decides.
		return ref
	}
	return nil
}

func pointUnavailable() *doorRefusal {
	return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: domainPointCopy.Unavailable}
}
