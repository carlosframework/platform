package console

// A linked deployment's own doors on the serving console (linked
// deployments spec §5.2, §5.3, §6.0, §6.1): read the link, publish and
// unpublish its apps, rotate its credential, and unlink.
//
// The link credential reaches these doors and nothing else. linkRoute is
// their one gate and their one resolver: it admits only a link principal
// (every other bearer, and none, gets cliNotSignedIn's 401), syncs the
// link's channel from the console row before the handler runs (so a channel
// write that failed earlier heals on the next request), and hands the
// principal down on the context. The handlers resolve nothing themselves
// (TestAuthCLIFamilyResolvesOnlyPersons).
//
// A publication is an app record (§6.0): an ordinary apps row marked with
// its link (linked_link_id), counted against the account's caps, plus a
// forward row in the hub registry placed on the link ("link/<id>"). Linked
// app rows are removed only by unpublish and unlink (deleteLinkedAppRow);
// every other app door refuses a linked app (linkedpolicy.go).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// linkUnlinkPattern is the unlink door's pattern: the one door a revoked
// link's last credential still reaches (linkRoute).
const linkUnlinkPattern = "DELETE /api/link"

// linkRouteKey carries the link principal linkRoute resolved.
type linkRouteKey struct{}

// linkPrincipalFrom is the principal linkRoute put on the request context.
func linkPrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(linkRouteKey{}).(Principal)
	return p, ok && p.Kind == PrincipalLink
}

// linkRoute is the gate every kindLink door is registered behind, and the
// one place a link door resolves a bearer. It resolves the bearer with
// CLIPrincipal and admits only a link principal; anything else gets the
// same 401 as no bearer. It then syncs the link's channel (syncLinkChannel,
// the one writer), answering 503 when that fails, and resolves the bearer a
// second time: a rotation or an unlink that landed while the sync ran ends
// this request here rather than in the handler.
func (s *Server) linkRoute(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := bearer(r)
		p, ok := s.store.CLIPrincipalContext(r.Context(), tok, time.Now())
		if !ok || p.Kind != PrincipalLink || p.LinkID == "" {
			// A revoked link's last credential reaches the unlink door and
			// no other: its only power there is to run the revocation
			// through to the hub registry again (handleLinkUnlink's 202).
			// No sync first: the door's own unlink is the sync.
			if r.Pattern == linkUnlinkPattern {
				if rp, ok := s.store.revokedLinkPrincipal(tok); ok {
					h(w, r.WithContext(context.WithValue(r.Context(), linkRouteKey{}, rp)))
					return
				}
			}
			s.cliNotSignedIn(w)
			return
		}
		// A share's self-unlink skips the pre-sync (public share spec §4.3,
		// Codex R1-3): its unlink records the revocation on the console
		// first and syncs after, so a registry outage cannot keep a share
		// alive past its own Ctrl-C. A home link keeps today's order.
		if r.Pattern == linkUnlinkPattern && s.linkIsShare(r.Context(), p.LinkID) {
			h(w, r.WithContext(context.WithValue(r.Context(), linkRouteKey{}, p)))
			return
		}
		if err := s.syncLinkChannel(r.Context(), p.LinkID); err != nil {
			log.Printf("console: link door %s: %v", r.Pattern, err)
			jsonError(w, http.StatusServiceUnavailable, copyLD13)
			return
		}
		if again, ok := s.store.CLIPrincipalContext(r.Context(), tok, time.Now()); !ok || again.Kind != PrincipalLink || again.LinkID != p.LinkID {
			s.cliNotSignedIn(w)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), linkRouteKey{}, p)))
	}
}

// linkCaller reads the link principal linkRoute resolved, with its link and
// its account. A link or account gone since is the gate's 401; a store
// error is the link doors' 503.
func (s *Server) linkCaller(w http.ResponseWriter, r *http.Request) (Principal, *Link, *Account, bool) {
	p, ok := linkPrincipalFrom(r.Context())
	if !ok {
		s.cliNotSignedIn(w)
		return Principal{}, nil, nil, false
	}
	l, err := s.store.LinkByID(p.LinkID)
	if err != nil {
		log.Printf("console: link %s: read: %v", p.LinkID, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return Principal{}, nil, nil, false
	}
	acct, err := s.store.AccountByID(p.AccountID)
	if err != nil {
		log.Printf("console: link %s: account %d: %v", p.LinkID, p.AccountID, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return Principal{}, nil, nil, false
	}
	if l == nil || !l.RevokedAt.IsZero() || l.AccountID != p.AccountID || acct == nil {
		s.cliNotSignedIn(w)
		return Principal{}, nil, nil, false
	}
	return p, l, acct, true
}

// refuseLinkedHostClaim answers the publish and unpublish doors' 409 on a
// console with host claims on: a linked app's row is app-scoped state, and
// no claim operation gates it, so such a console holds no linked apps (and
// unlink there removes only the link). It reports whether it refused.
func (s *Server) refuseLinkedHostClaim(w http.ResponseWriter) bool {
	if !s.cfg.HostClaim {
		return false
	}
	jsonError(w, http.StatusConflict, copyLinkedHostClaim)
	return true
}

// linkPublicationURL is a published app's public address, as the platform
// shows it (canonical.go): its name URL where the account has a subdomain.
// The linking console shows the URL this console gives it (homelink.go), so
// the rule is applied here, where the claims are. The forward row keeps the
// sqid host (linkForward): that is the identity, and the name host reaches
// it through the box's derived alias.
func (s *Server) linkPublicationURL(c *hostCanon, acct *Account, app string) string {
	return "https://" + c.host(s.apexHost(acct.Sqid, app))
}

// linkForward is the forward row that serves a linked app: the app's
// platform hostname, placed on the link.
func (s *Server) linkForward(acct *Account, app, linkID string) registry.Route {
	return registry.Route{Kind: registry.KindForward, Host: s.apexHost(acct.Sqid, app), App: app,
		Account: acct.Sqid, Region: registry.LinkPlacementPrefix + linkID}
}

// handleLinkGet is GET /api/link: the link and its publications.
func (s *Server) handleLinkGet(w http.ResponseWriter, r *http.Request) {
	_, l, acct, ok := s.linkCaller(w, r)
	if !ok {
		return
	}
	apps, err := s.store.LinkedApps(l.ID)
	if err != nil {
		log.Printf("console: link %s: publications: %v", l.ID, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	type publication struct {
		App       string    `json:"app"`
		URL       string    `json:"url"`
		CreatedAt time.Time `json:"created_at"`
	}
	pubs := []publication{}
	canon := s.canon(r.Context())
	for _, a := range apps {
		pubs = append(pubs, publication{App: a.App, URL: s.linkPublicationURL(canon, acct, a.App), CreatedAt: a.CreatedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"link_id": l.ID, "account": acct.Sqid, "name": l.Name, "publications": pubs,
	})
}

// The stages handleLinkPublish reports to linkPublishHook (tests only).
const (
	linkPublishAfterInsert  = "after-insert"
	linkPublishAfterForward = "after-forward"
)

// handleLinkPublish is POST /api/link/publications {"app": name}: create
// the linked app name in the link's account and serve it from the link.
//
// The name rules are app create's (validateClaimAppName), answered in the
// publish door's own words (copyLinkPublish*: the home CLI prints them
// under carlos link publish, where app create's would misdirect), under
// the plan lock with the running-things cap (checkCreateApp), on the link's own
// create budget (allowAppCreate keys a link on its ID). A name the account
// holds by anything other than this link's own linked app is LD-C10.
//
// The whole publish, its idempotent retry and its rollback included, runs
// under the app lock (lockApp), which unpublish and unlink's row removal
// also take, whatever the plan catalog: a publish and an unpublish of one
// name, or two publishes of it, never interleave.
//
// It writes the apps row first, then the forward row, then reads the row
// again: a forward row whose apps row is gone (or is not this link's) is
// deleted and the publish fails, so no forward row serves without the
// app record that counts it. A forward row that cannot be written (the
// link was revoked meanwhile, ErrLinkInactive, or another row holds the
// host) removes the apps row again. A retry of the same name by the same
// link, after a partial failure, finds its own row, writes the forward row
// again and answers 200 with the same body; it spends no create budget.
func (s *Server) handleLinkPublish(w http.ResponseWriter, r *http.Request) {
	p, l, acct, ok := s.linkCaller(w, r)
	if !ok {
		return
	}
	if s.refuseLinkedHostClaim(w) {
		return
	}
	var req struct {
		App string `json:"app"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name := normalizeAppName(req.App)
	// A share publishes the one name it was minted with and no other,
	// first publication or not (public share spec §4.3, Codex R2-2).
	if l.IsShare() && name != l.ShareName {
		jsonError(w, http.StatusConflict, linkCopy(copySHC19, "app", l.ShareName))
		return
	}
	if !release.ValidApp(name) {
		jsonError(w, http.StatusBadRequest, copyLinkPublishInvalidName)
		return
	}
	if s.refuseSuspended(w, r, acct, name) {
		return
	}
	// The sign-in shape lock, shared, before the account lock: a linked
	// publication never lands on a protected app's name (spec §4).
	_, unhold, ok := s.signinDoorJSON(w, r, acct, name)
	if !ok {
		return
	}
	defer unhold()
	if s.apexHost(acct.Sqid, name) == "" {
		jsonError(w, http.StatusServiceUnavailable, copyLinkNoAppsDomain)
		return
	}
	reg, err := s.linkReg()
	if err != nil {
		log.Printf("console: link %s: publish %s: open registry: %v", l.ID, name, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	taken := func() {
		jsonError(w, http.StatusConflict, linkCopy(copyLD10, "app", name, "account", acct.Name))
	}
	body := map[string]string{"app": name, "url": s.linkPublicationURL(s.canon(r.Context()), acct, name)}
	// LOCK ORDER (applocks.go): the account lock (planLock), then the app's.
	defer s.planLock(acct)()
	defer s.lockApp(acct.Sqid, name)()

	// The same link publishing the same name again: finish what an earlier
	// attempt started.
	owner, err := s.store.appLinkID(acct.ID, name)
	if err != nil {
		log.Printf("console: link %s: publish %s: read row: %v", l.ID, name, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	if owner == l.ID {
		if s.linkPublishForward(w, reg, l, acct, name, false) {
			writeJSON(w, http.StatusOK, body)
		}
		return
	}
	if owner != "" {
		taken()
		return
	}
	if !s.allowAppCreate(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, copyLinkPublishRateLimited)
		return
	}

	if err := s.checkCreateApp(r.Context(), acct, name); err != nil {
		if isPlanCap(err) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "cap"})
			return
		}
		log.Printf("console: link %s: publish %s: plan cap: %v", l.ID, name, err)
		jsonError(w, http.StatusInternalServerError, copyLinkPublishFailed)
		return
	}
	outcome, _, _ := s.validateClaimAppName(r.Context(), acct, name, "", false, time.Time{})
	switch outcome {
	case claimOK:
	case claimInvalid:
		jsonError(w, http.StatusBadRequest, copyLinkPublishInvalidName)
		return
	case claimReserved:
		jsonError(w, http.StatusConflict, appCreateReservedMsg)
		return
	case claimTemporaryReserved:
		jsonError(w, http.StatusConflict, copyLinkPublishTemporaryReserved)
		return
	case claimTaken, claimApexHeld:
		taken()
		return
	case claimStoreFailed:
		jsonError(w, http.StatusBadGateway, copyLinkPublishStoreFailed)
		return
	default:
		jsonError(w, http.StatusInternalServerError, copyLinkPublishFailed)
		return
	}
	created, err := s.createClaimAppRow(r.Context(), acct, name, func(st *Store) (bool, error) {
		return st.CreateLinkedApp(acct.ID, name, auditActor(p, acct), l.ID, time.Now())
	})
	if err != nil {
		var refused policyWriterRefused
		switch {
		case errors.As(err, &refused):
			jsonError(w, http.StatusServiceUnavailable, refused.ref.Msg)
		default:
			log.Printf("console: link %s: publish %s: create row: %v", l.ID, name, err)
			jsonError(w, http.StatusInternalServerError, copyLinkPublishFailed)
		}
		return
	}
	if !created { // lost a race for the name after the checks
		taken()
		return
	}
	if s.linkPublishHook != nil {
		s.linkPublishHook(l.ID, linkPublishAfterInsert)
	}
	if !s.linkPublishForward(w, reg, l, acct, name, true) {
		return
	}
	log.Printf("console: link %s published %s/%s", l.ID, acct.Sqid, name)
	writeJSON(w, http.StatusCreated, body)
}

// linkPublishForward writes name's forward row and then confirms its apps
// row is still this link's. On any failure it answers and reports false:
// the forward row it may have written is deleted again when the row is
// gone, and, when this request inserted the row (inserted), the row is
// removed after a failed write. The caller holds the app lock.
func (s *Server) linkPublishForward(w http.ResponseWriter, reg consoleRegistry, l *Link, acct *Account, name string, inserted bool) bool {
	if err := reg.PutForward(s.linkForward(acct, name, l.ID)); err != nil {
		s.linkPublishFailed(w, l, acct, name, err, inserted)
		return false
	}
	if s.linkPublishHook != nil {
		s.linkPublishHook(l.ID, linkPublishAfterForward)
	}
	owner, err := s.store.appLinkID(acct.ID, name)
	if err == nil && owner == l.ID {
		return true
	}
	log.Printf("console: link %s: publish %s/%s: the apps row is gone after the forward row was written (owner %q, %v); removing the forward row",
		l.ID, acct.Sqid, name, owner, err)
	if _, derr := reg.DeleteLinkForward(s.apexHost(acct.Sqid, name), l.ID); derr != nil {
		log.Printf("console: link %s: publish %s/%s: remove the forward row: %v", l.ID, acct.Sqid, name, derr)
	}
	jsonError(w, http.StatusServiceUnavailable, copyLD13)
	return false
}

// linkPublishFailed answers a publish whose forward row could not be
// written and, when this request inserted the apps row (inserted), removes
// it again: a publish that does not serve leaves no app behind.
func (s *Server) linkPublishFailed(w http.ResponseWriter, l *Link, acct *Account, name string, err error, inserted bool) {
	log.Printf("console: link %s: publish %s/%s: forward row: %v", l.ID, acct.Sqid, name, err)
	if inserted {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, derr := s.store.deleteLinkedAppRow(ctx, acct.ID, name, l.ID); derr != nil {
			log.Printf("console: link %s: publish %s/%s: remove the row again: %v (linkSyncPass retries after an unlink)", l.ID, acct.Sqid, name, derr)
		}
	}
	if errors.Is(err, registry.ErrHostHeld) {
		jsonError(w, http.StatusConflict, linkCopy(copyLD10, "app", name, "account", acct.Name))
		return
	}
	jsonError(w, http.StatusServiceUnavailable, copyLD13)
}

// handleLinkUnpublish is DELETE /api/link/publications/{app}: the forward
// row first, then the apps row, each only where it is this link's. A
// missing row on either side is not an error, so a retry completes.
func (s *Server) handleLinkUnpublish(w http.ResponseWriter, r *http.Request) {
	_, l, acct, ok := s.linkCaller(w, r)
	if !ok {
		return
	}
	if s.refuseLinkedHostClaim(w) {
		return
	}
	name := normalizeAppName(r.PathValue("app"))
	if err := s.unpublish(r.Context(), l, acct, name); err != nil {
		log.Printf("console: link %s: unpublish %s/%s: %v", l.ID, acct.Sqid, name, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unpublish removes l's publication name in acct: DeleteLinkForward, then
// deleteLinkedAppRow. Both act only on rows of this link, under the app lock
// a publish of the name holds.
func (s *Server) unpublish(ctx context.Context, l *Link, acct *Account, name string) error {
	defer s.lockApp(acct.Sqid, name)()
	if host := s.apexHost(acct.Sqid, name); host != "" && release.ValidApp(name) {
		reg, err := s.linkReg()
		if err != nil {
			return fmt.Errorf("open registry: %w", err)
		}
		if _, err := reg.DeleteLinkForward(host, l.ID); err != nil {
			return fmt.Errorf("delete forward row: %w", err)
		}
	}
	owner, err := s.store.appLinkID(acct.ID, name)
	if err != nil {
		return fmt.Errorf("read app row: %w", err)
	}
	if owner != l.ID {
		return nil // no row of this link: nothing of the name is this link's
	}
	if err := s.dropLinkedAppObjects(ctx, acct.ID, acct.Sqid, name); err != nil {
		return fmt.Errorf("delete bucket objects: %w", err)
	}
	if _, err := s.store.deleteLinkedAppRow(ctx, acct.ID, name, l.ID); err != nil {
		return fmt.Errorf("delete app row: %w", err)
	}
	return nil
}

// dropLinkedAppObjects deletes every object under a linked app's prefix,
// apps/<sqid>/<app>/, as one app mutation, before its row goes. A linked
// app writes nothing there itself; what is there was written by a door the
// linked-app guard allows (the protection and analytics switches write the
// app's telemetry.json). Removing it with the row is what releases the name:
// a later create or publish of it refuses any object under the prefix
// (claimNamePrefixes). The caller holds the app lock and has seen the row
// as this link's, so the objects are this app's. The listing sends no delete
// for an empty prefix.
func (s *Server) dropLinkedAppObjects(ctx context.Context, accountID int64, sqid, app string) error {
	if s.cfg.Releases == nil || !release.ValidApp(app) {
		return nil
	}
	keys, err := s.cfg.Releases.List(ctx, release.AppPrefix(sqid, app))
	if err != nil || len(keys) == 0 {
		return err
	}
	// A linked app has no record, but a restored bucket may hold one.
	if err := s.beginRecordDeletion(ctx, sqid, app, keys...); err != nil {
		return err
	}
	return s.appMutation(ctx, &Account{ID: accountID, Sqid: sqid}, app, "linked-app-remove", func(ctx context.Context) error {
		for _, k := range keys {
			if err := s.cfg.Releases.Delete(ctx, k); err != nil {
				return fmt.Errorf("delete %s: %w", k, err)
			}
		}
		return nil
	})
}

// linkSyncTimeout bounds a door's own sync after its change committed.
const linkSyncTimeout = 10 * time.Second

// handleLinkRotate is POST /api/link/rotate: a new credential in one
// console transaction (RotateLinkToken), then the channel synced to its
// hash, which makes the hub close the connection on the old one (Task 3's
// SetDynamicAuth). The new token is answered even when the sync keeps
// failing: the old one is already revoked here, and linkSyncLoop moves the
// channel later. Until it does, the hub registry still holds the old hash
// and the hub may still accept the old token, so that answer says so:
// 200 {"token", "revocation":"pending"}, as unlink's 202 does. Every later
// link door syncs before it answers (linkRoute), so the home learns the
// rotation has applied from its next successful call.
func (s *Server) handleLinkRotate(w http.ResponseWriter, r *http.Request) {
	_, l, acct, ok := s.linkCaller(w, r)
	if !ok || s.refuseSuspended(w, r, acct, "") {
		return
	}
	// A share's credential is never replaced: the replacement would carry
	// no expiry (public share spec §4.3, Codex R1-6).
	if l.IsShare() {
		jsonError(w, http.StatusConflict, copySHC20)
		return
	}
	raw, err := s.store.RotateLinkToken(l.ID, time.Now())
	if errors.Is(err, ErrNoLink) {
		s.cliNotSignedIn(w)
		return
	}
	if err != nil {
		log.Printf("console: link %s: rotate: %v", l.ID, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), linkSyncTimeout)
	defer cancel()
	if err := s.syncLinkRetry(ctx, l.ID); err != nil {
		log.Printf("console: link %s: rotate: channel sync: %v (linkSyncLoop retries; the old credential may still be accepted until it does)", l.ID, err)
		writeJSON(w, http.StatusOK, map[string]string{"token": raw, "revocation": "pending"})
		return
	}
	log.Printf("console: link %s rotated its credential", l.ID)
	writeJSON(w, http.StatusOK, map[string]string{"token": raw})
}

// handleLinkUnlink is DELETE /api/link: unlink, by the link itself.
//
//   - 204: the link is revoked and the hub registry has applied the
//     revocation (RevokeLinkChannel): the channel and every forward row of
//     the link are gone. Apps rows a failed delete left behind are
//     finished by linkSyncPass; they serve nothing.
//   - 202 {"revocation":"pending"}: the link is revoked on the console, but
//     the registry did not take the revocation after every retry, so the
//     hub may still accept the credential and serve until linkSyncPass
//     gets it through. The same request may be sent again: linkRoute
//     admits the revoked link's last credential at this one door, and the
//     answer is 204 once the revocation has applied.
//   - 503 LD-C13: the console transaction itself failed; nothing changed.
func (s *Server) handleLinkUnlink(w http.ResponseWriter, r *http.Request) {
	p, ok := linkPrincipalFrom(r.Context())
	if !ok {
		s.cliNotSignedIn(w)
		return
	}
	l, err := s.store.LinkByID(p.LinkID)
	if err != nil {
		log.Printf("console: link %s: unlink: read: %v", p.LinkID, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	if l == nil || l.AccountID != p.AccountID {
		s.cliNotSignedIn(w)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), linkSyncTimeout)
	defer cancel()
	err = s.unlink(ctx, l, "link:"+l.ID)
	if l.IsShare() && l.RevokedAt.IsZero() && unlinkRevoked(err) {
		s.auditShareEnd(r.Context(), l, l.CreatedBy, copySHC28)
	}
	switch {
	case err == nil:
	case errors.Is(err, errUnlinkPending):
		log.Printf("console: link %s: unlink: %v (linkSyncPass retries)", l.ID, err)
		writeJSON(w, http.StatusAccepted, map[string]string{"revocation": "pending"})
		return
	case errors.Is(err, errUnlinkAppsLeft):
		log.Printf("console: link %s: unlink revoked, then: %v (linkSyncPass finishes it)", l.ID, err)
	default:
		log.Printf("console: link %s: unlink: %v", l.ID, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unlink's errors past its console transaction: errUnlinkPending, the hub
// registry has not applied the revocation (the credential may still serve
// there); errUnlinkAppsLeft, it has, and some apps rows are still to go.
// linkSyncPass finishes both.
var (
	errUnlinkPending  = errors.New("console: the link is revoked here, but the hub registry has not applied the revocation")
	errUnlinkAppsLeft = errors.New("console: the link is revoked, but some of its apps rows are left")
)

// unlink ends link l, by whoever by names: one console transaction revokes
// the link and its credential (RevokeLink); then syncLinkChannel (with its
// retries) revokes the channel in the hub registry, which removes every
// link/<id> forward row in the same registry transaction; then every apps
// row of the link is deleted. The registry's rows are the ones removed, not
// a list derived from the apps rows, so a forward row with no apps row goes
// too. Unlinking a revoked link runs the remaining steps again. An error
// after the transaction wraps errUnlinkPending or errUnlinkAppsLeft and
// leaves the link revoked; linkSyncPass finishes the rest.
func (s *Server) unlink(ctx context.Context, l *Link, by string) error {
	if err := s.store.RevokeLink(l.ID, time.Now()); err != nil {
		return fmt.Errorf("revoke: %w", err)
	}
	log.Printf("console: link %s (%q, account %d) unlinked by %s", l.ID, l.Name, l.AccountID, by)
	if err := s.syncLinkRetry(ctx, l.ID); err != nil {
		return fmt.Errorf("%w: %w", errUnlinkPending, err)
	}
	if err := s.dropLinkedApps(ctx, l.ID); err != nil {
		return fmt.Errorf("%w: %w", errUnlinkAppsLeft, err)
	}
	return nil
}

// dropLinkedApps deletes every apps row of linkID, the last step of an
// unlink.
func (s *Server) dropLinkedApps(ctx context.Context, linkID string) error {
	apps, err := s.store.LinkedApps(linkID)
	if err != nil {
		return fmt.Errorf("list linked apps: %w", err)
	}
	var errs []error
	for _, a := range apps {
		if err := s.dropLinkedApp(ctx, a, linkID); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", a.App, err))
		}
	}
	return errors.Join(errs...)
}

// dropLinkedApp deletes one apps row of linkID under the app lock a
// publish of the name holds, its bucket objects first (dropLinkedAppObjects),
// so the name is free once the row is gone.
func (s *Server) dropLinkedApp(ctx context.Context, a linkedApp, linkID string) error {
	defer s.lockApp(a.Sqid, a.App)()
	if owner, err := s.store.appLinkID(a.AccountID, a.App); err != nil || owner != linkID {
		return err // gone since the listing, or never this link's
	}
	if a.Sqid != "" {
		if err := s.dropLinkedAppObjects(ctx, a.AccountID, a.Sqid, a.App); err != nil {
			return fmt.Errorf("delete bucket objects: %w", err)
		}
	}
	_, err := s.store.deleteLinkedAppRow(ctx, a.AccountID, a.App, linkID)
	return err
}

// unlinkAccountLinks unlinks every live link of accountID: what reaping an
// account does first (materializeAccounts), so its linked apps go by the
// unlink path. Failures are logged; ReapAccount revokes the links' rows
// itself and linkSyncPass finishes them.
func (s *Server) unlinkAccountLinks(ctx context.Context, accountID int64) {
	links, err := s.store.LinksForAccount(accountID)
	if err != nil {
		log.Printf("console: unlink the links of account %d: %v", accountID, err)
		return
	}
	for i := range links {
		if !links[i].RevokedAt.IsZero() {
			continue
		}
		if err := s.unlink(ctx, &links[i], "account-reap"); err != nil {
			log.Printf("console: unlink %s of account %d: %v (linkSyncPass finishes it)", links[i].ID, accountID, err)
		}
	}
}

// linkSyncRetryBackoff is the wait before each retry of a door's own sync:
// three retries after the first try.
var linkSyncRetryBackoff = []time.Duration{50 * time.Millisecond, 150 * time.Millisecond, 400 * time.Millisecond}

// syncLinkRetry is syncLinkChannel retried three times with a short
// backoff: the rotate and unlink doors' own sync after their transaction.
func (s *Server) syncLinkRetry(ctx context.Context, linkID string) error {
	err := s.syncLinkChannel(ctx, linkID)
	for _, d := range linkSyncRetryBackoff {
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(d):
		}
		err = s.syncLinkChannel(ctx, linkID)
	}
	return err
}
