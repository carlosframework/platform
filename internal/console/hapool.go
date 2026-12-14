// The HA pool gate: an operator allowlist in front of every door that can
// write a record carrying a pool, so only the accounts listed in
// CONSOLE_HA_POOL_ACCOUNTS can put a record into a restricted pool.
//
// What is restricted. A pool is restricted when it is named in ANY region's
// ha_pools in CONSOLE_HA_CAPACITY_CONFIG: every region the config lists, not
// only the regions CONSOLE_HA_REGIONS switches on. When that config is set
// but cannot be parsed (or is missing while CONSOLE_HA_REGIONS is set), the
// restricted set is unknown and EVERY non-empty pool is restricted, so the
// gate fails closed. A deployment with neither variable has no HA anywhere
// and restricts nothing. The shared pool "" is never restricted.
//
// Why the gate keys on the pool name alone (G6 plan, spec correction 13).
// A box admits a record by its pool first and its region second
// (provision.ReconcileConfig.inScope), and a static record is served by
// every box whose pools include its pool, whatever its stored region. A
// region dropped from CONSOLE_HA_REGIONS also keeps its ha_pools in the
// config. So a gate that consulted the record's region, its kind, the HA
// switch, haCreate or poolInHAPools would let a record into an HA pool by a
// side door. Those stay B10's "is this create born HA" machinery; they do
// not decide who may use a pool.
//
// Who may. An account whose sqid is on CONSOLE_HA_POOL_ACCOUNTS. Unset or
// empty is NOBODY (the opposite of the sidecar pause), and operators are not
// exempt.
//
// The doors, and why only these. A record's pool is fixed at create: the
// update door's body has no pool field, and moves and place rewrite Region
// only. The console writes a record with a pool in exactly two places: the
// instance create door (handleAPIInstanceCreate; its plain, --from, import,
// restore, host-claim and lifetime arms all pass one point after the shape
// rails) and the standalone sidecar create door (handleAPISidecarCreate).
// Both call refuseHAPool. The domain-attach first route, demo claims and
// demo publish always write pool "", so they need no gate (the guard is in
// TestAttachFirstRouteWritesClaimThenRecord). Store mode (the operator's
// own bucket credential) is not a console door, the same scope
// sidecarsgate.go states.
//
// Gate order: after the door's authentication, membership (the
// byte-identical 404) and validation, so the gate never answers a
// non-member; before any bucket write or proof LIST.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// haPoolRestricted reports whether pool is restricted: a named pool that is
// in some region's ha_pools, or any named pool while the HA config is
// broken. The shared pool "" never is.
func (s *Server) haPoolRestricted(pool string) bool {
	return pool != "" && (s.haPoolsBroken || s.haRestrictedPools[pool])
}

// haPoolListed reports whether acct is on CONSOLE_HA_POOL_ACCOUNTS. An
// empty list names nobody.
func (s *Server) haPoolListed(acct *Account) bool {
	return slices.Contains(s.cfg.HAPoolAccounts, acct.Sqid)
}

// haPoolAllowed is the gate: acct may create a record in pool.
func (s *Server) haPoolAllowed(acct *Account, pool string) bool {
	return !s.haPoolRestricted(pool) || s.haPoolListed(acct)
}

// haPoolFor is the HA pool a create OPTION in region would bind: the
// region's first ha_pools entry when the region is switched on
// (CONSOLE_HA_REGIONS) and the config parsed, else "". region is record
// vocabulary ("" is the home). It is the one "is this region HA-scoped"
// predicate (haPoolFor(region) != ""), for the app create option's region
// checks only. It is NOT the gate: haPoolAllowed never consults a region.
func (s *Server) haPoolFor(region string) string {
	if !s.haRegion(region) {
		return ""
	}
	if pools := s.haPools[s.homeRegionOut(region)]; len(pools) > 0 {
		return pools[0]
	}
	return ""
}

// writeHARefusal answers an HA refusal on a JSON door: {"error": Msg}, with
// "code" beside it when the refusal carries one.
func writeHARefusal(w http.ResponseWriter, ref *doorRefusal) {
	if ref.Code != "" {
		jsonErrorCode(w, ref.Status, ref.Code, ref.Msg)
		return
	}
	jsonError(w, ref.Status, ref.Msg)
}

// haPoolRefusal is the gate's refusal for acct creating a record of app in
// pool at door. Request-path refusals are not audited in this console (the
// sidecar pause's is not either), so it logs.
func (s *Server) haPoolRefusal(acct *Account, app, pool, door string) *doorRefusal {
	log.Printf("console: %s %s/%s: pool %s refused, account not in CONSOLE_HA_POOL_ACCOUNTS", door, acct.Sqid, app, pool)
	return &doorRefusal{Status: http.StatusForbidden, Msg: haCopyNotAllowed, Code: haPoolNotAllowedCode}
}

// refuseHAPool answers 403 ha-pool-not-allowed and reports true when acct
// may not create a record in pool; false, writing nothing, when it may.
// Call it after the door's membership and validation checks and before any
// bucket write (see the package comment).
func (s *Server) refuseHAPool(w http.ResponseWriter, acct *Account, app, pool, door string) bool {
	if s.haPoolAllowed(acct, pool) {
		return false
	}
	writeHARefusal(w, s.haPoolRefusal(acct, app, pool, door))
	return true
}

// haCreateChoice is the app create option "ha": true (G6 Task 2): the pool
// the new app is born into and the region (record vocabulary, "" is the
// home) that pool was admitted for, or the refusal. app is the new app's
// name (for the journal line), raw the request's region (a name, "" or
// "@auto"), place its already-validated placement.
// The door carries both into regionReq; claimAppWith writes the pool only
// at that region.
//
// Only a person may choose it: a service credential holds no account role.
// The region checks are region-based (spec §3.1.1): the app must name, in
// so many words, a region haPoolFor scopes, and a placement (a fleet) is
// never one. With the region switch off every create lands on the home, so
// only the home can be named. The allowlist check is the pool gate,
// haPoolAllowed, which never consults a region.
func (s *Server) haCreateChoice(ctx context.Context, p Principal, acct *Account, app, raw, place string) (pool, region string, ref *doorRefusal) {
	if p.Kind != PrincipalUser {
		return "", "", &doorRefusal{Status: http.StatusForbidden, Msg: haCopyNotAllowed, Code: haPoolNotAllowedCode}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == autoRegion {
		return "", "", &doorRefusal{Status: http.StatusBadRequest, Msg: haCopyNeedsRegion}
	}
	if place != "" {
		return "", "", &doorRefusal{Status: http.StatusBadRequest, Msg: fmt.Sprintf(haCopyRegion, place)}
	}
	code := s.homeRegionIn(raw)
	// Pending regions pass here: the create refuses them where it resolves
	// the region, after the name's own checks.
	on, pending := s.appRegionsNow(ctx)
	if pool = s.haPoolFor(code); pool == "" || (!on && !pending && code != "") {
		return "", "", &doorRefusal{Status: http.StatusBadRequest, Msg: fmt.Sprintf(haCopyRegion, s.offlinePlace(code))}
	}
	if !s.haPoolAllowed(acct, pool) {
		return "", "", s.haPoolRefusal(acct, app, pool, "app create")
	}
	return pool, code, nil
}

// haManifestBinding binds a born-HA app's instance manifest to its row
// (G6 Task 3). m is the manifest the enable door just read, or the new one
// it is about to create (created). The row is read after
// beginCopiesMutation, which holds the app lock and pins the incarnation,
// so it is the row of the app this request resolved: a trashed-and-recreated
// name reads its own row, and a plain app reborn under an HA app's name
// inherits nothing. The platform-host door reads it with no lock; there the
// row may belong to a newer incarnation than the door admitted, and
// admitDefaultManifest refuses the create that would use it (the window is
// accepted, not locked: Astra r1 on Task 12).
//
// A legacy app (no ha_pool on its row: every app before G6, the canaries
// included) is untouched on create and update: nil, before anything else.
//
// On the manifest's FIRST create the door re-checks what the app create
// checked, because the account or the region may have changed since: the
// pool gate (haPoolAllowed), then that the row's region is still HA-scoped
// and still lists the pool. Then Pool is the row's pool and Regions the
// row's region, in record vocabulary ([""] for the home), so every
// instance of the app is created there (instanceRegionAllowed).
//
// On an update the door writes no pool, so nothing is re-checked: a
// removed account can still change its HA app's channel, and its new
// instances are refused at the instance door. A manifest whose pool is not
// the row's (only an operator's store-mode write can make one) is a 409.
func (s *Server) haManifestBinding(ctx context.Context, acct *Account, app string, m *provision.Manifest, created bool) *doorRefusal {
	pool, region, err := s.store.AppHAPool(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: instances enable %s/%s: read the app's HA pool: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: "could not read instance settings"}
	}
	if pool == "" {
		return nil
	}
	if !created {
		if m.Pool != pool {
			log.Printf("console: instances enable %s/%s: manifest pool %q is not the app's HA pool %q", acct.Sqid, app, m.Pool, pool)
			return &doorRefusal{Status: http.StatusConflict, Msg: haCopyPoolMismatch}
		}
		return nil
	}
	if !s.haPoolAllowed(acct, pool) {
		return s.haPoolRefusal(acct, app, pool, "instances enable")
	}
	if s.haPoolFor(region) == "" || !s.poolInHAPools(region, pool) {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(haCopyRegion, s.offlinePlace(region))}
	}
	m.Pool, m.Regions = pool, []string{region}
	return nil
}

// enableHAManifest is the browser create's enable (G6 Task 6): it writes a
// born-HA app's first instance manifest through the enable door's own read
// and write (instancesDomain, readEnableManifest, writeEnableManifest),
// with no request fields. A manifest that already exists is checked by
// haManifestBinding and never rewritten: nil when it is the app's, the
// door's refusal when it is not.
func (s *Server) enableHAManifest(ctx context.Context, acct *Account, app, addr string) *doorRefusal {
	domain, ref := s.instancesDomain(acct)
	if ref != nil {
		return ref
	}
	ctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	ctx, unlock, ref := s.beginCopiesMutation(ctx, acct, app)
	if ref != nil {
		return ref
	}
	defer unlock()
	m, etag, created, ref := s.readEnableManifest(ctx, acct, app, domain)
	if ref != nil || !created {
		return ref
	}
	return s.writeEnableManifest(ctx, acct, app, addr, m, etag, "enabled instances under "+domain+" (console)")
}

// haPoolCopyStrings hands the create form's HA checkbox its strings.
type haPoolCopyStrings struct{ Label, Explainer, DocsLink, DocsURL string }

// HAPoolCopy is the create form's HA checkbox copy.
func (p page) HAPoolCopy() haPoolCopyStrings {
	return haPoolCopyStrings{Label: haCopyLabel, Explainer: haCopyExplainer, DocsLink: haCopyDocsLink, DocsURL: haDocsURL}
}

// haStatusLine is Settings > General's HA status line for app (spec §3.2,
// G6 Task 6) and whether the page hides the region control. Both start
// from the app's ROW, a SQLite read: only a born-HA app (ha_pool set) is
// locked, and only its manifest is read, so a plain app's General view
// makes no bucket request it did not make before G6 (TestPerfSessionS3
// Requests; no new per-page S3 for apps that do not use the feature).
// line is set when that manifest's pool is scoped in a region: the first
// of its Regions that is HA and lists the pool, or, with no Regions, the
// one HA region whose pools hold it (none, or more than one, names no
// region and shows no line). A born-HA app with no manifest yet (its
// enable failed) shows no line. A legacy row whose manifest names an HA
// pool (the flagship canaries) shows neither: its manifest is not read. A
// console with no deployment bucket (#720) has no manifest to read. A
// failed read shows no line and leaves the app locked.
func (s *Server) haStatusLine(ctx context.Context, acct *Account, app string) (line string, locked bool) {
	pool, _, err := s.store.AppHAPool(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: settings %s/%s: read the app's HA pool: %v", acct.Sqid, app, err)
		return "", false
	}
	if pool == "" {
		return "", false
	}
	if s.cfg.Releases != nil {
		if m, err := s.instancesManifest(ctx, acct.Sqid, app); err == nil {
			if region, ok := s.haScopedRegion(m); ok {
				line = fmt.Sprintf(haCopyStatus, s.offlinePlace(region))
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Printf("console: settings %s/%s: read the instances manifest: %v", acct.Sqid, app, err)
		}
	}
	return line, true
}

// haScopedRegion is the region (record vocabulary) in which m's pool is a
// scoped HA pool, for haStatusLine.
func (s *Server) haScopedRegion(m *provision.Manifest) (string, bool) {
	if m == nil || m.Pool == "" {
		return "", false
	}
	if len(m.Regions) > 0 {
		for _, r := range m.Regions {
			if s.haRegion(r) && s.poolInHAPools(r, m.Pool) {
				return r, true
			}
		}
		return "", false
	}
	var found []string
	for _, name := range s.cfg.HARegions {
		if r := s.homeRegionIn(name); s.haRegion(r) && s.poolInHAPools(r, m.Pool) && !slices.Contains(found, r) {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return found[0], true
}
