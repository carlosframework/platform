package console

// The placements doors (#447). The GET (spec §6.5): for one alias claim,
// which boxes serve its target in each region, the addresses they answer on
// and whether the region is ready for DNS. The PUT (spec §6.2): the only way
// into regional mode, creating a regional claim or replacing the set on the
// caller's own. Both answer placementsView: one entry for a single-mode
// claim, one per region for a regional claim (Task 9).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The reasons a placement is not ready. JSON values, not copy: the CLI maps
// each to its own sentence (RD-9 to RD-14).
const (
	reasonNoServingBox       = "no-serving-box"
	reasonBelowFloor         = "below-floor"
	reasonNoAddress          = "no-address"
	reasonEvidenceIncomplete = "evidence-incomplete"
	reasonSettling           = "settling"
	reasonRouteCollision     = "route-collision"
)

// placementsUnreadableMsg (RD-22) is the 503 when the console cannot
// read the boxes' edges files or heartbeats.
const placementsUnreadableMsg = "could not check every server just now. try again in a few minutes."

// placementsAnswer is the GET body.
type placementsAnswer struct {
	Host       string           `json:"host"`
	Mode       string           `json:"mode"` // "single" | "regional"
	Route      string           `json:"route"`
	Wildcard   bool             `json:"wildcard"`
	Catchall   bool             `json:"catchall"`
	Placements []placementState `json:"placements"`
}

// placementState is one region's entry.
type placementState struct {
	Region string         `json:"region"` // homeRegionOut of the code
	Target string         `json:"target"`
	Ready  bool           `json:"ready"`
	Reason string         `json:"reason,omitempty"`
	Boxes  []placementBox `json:"boxes"` // never null
}

// placementBox is one box serving the target. Counted says whether it
// counts toward the region's readiness, so a reader can tell a listed box
// that does not count (no address; for a regional claim, below the floor)
// from one that does.
type placementBox struct {
	Box       string `json:"box"`
	EIP       string `json:"eip"`
	AWSRegion string `json:"aws_region"` // the edges file's region
	Release   string `json:"release"`    // heartbeat metrics.release
	Counted   bool   `json:"counted"`
}

// handleAPIDomainPlacementsGet answers GET .../domains/{host}/placements.
// Registered with the roles and team scope of GET .../domains/{host}, and
// every way this app does not hold an alias claim on host answers that
// door's not-found bytes, so neither door is an existence oracle.
func (s *Server) handleAPIDomainPlacementsGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.domainsGate(w, r)
	if !ok {
		return
	}
	host, ok := domains.NormalizeAliasHost(r.PathValue("host"))
	if !ok {
		jsonError(w, http.StatusNotFound, "no such hostname")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	c, err := domains.GetClaim(ctx, s.cfg.Releases, host)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: api domain placements %s/%s %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the hostname")
		return
	}
	if err != nil || c == nil || c.Account != acct.Sqid || c.App != app || c.Instances {
		jsonError(w, http.StatusNotFound, "no such hostname")
		return
	}
	// A team is answered about the claim snapshot read here only if that
	// snapshot is in its scope (#447): never a regional one.
	if !s.teamClaimSnapshotInScope(w, r, ctx, c, "api domain placements") {
		return
	}
	if s.refuseConfiguredPlacements(w, r.WithContext(ctx), *c) {
		return
	}
	now := time.Now()
	var (
		snap     edgesfile.Snapshot
		snapErr  error
		boxes    []status.Box
		complete bool
		boxesErr error
	)
	runConcurrently(
		func() { snap, snapErr = readEdgesSnapshotConcurrently(ctx, s.cfg.Releases) },
		func() { boxes, complete, boxesErr = s.loadBoxes(ctx, s.cfg.Releases, "") },
	)
	// A failed heartbeat load leaves every box's liveness unknown, which
	// would read as "nothing serves": the same 503 as a failed edges read.
	if err := errors.Join(snapErr, boxesErr); err != nil {
		log.Printf("console: api domain placements %s/%s %s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusServiceUnavailable, placementsUnreadableMsg)
		return
	}
	snap = edgesfile.JoinLive(snap, boxes, complete, nil, now)
	writeJSON(w, http.StatusOK, s.placementsView(*c, snap, boxes, now))
}

// placementsView is the GET body from one claim and one joined snapshot.
// Address filtering uses the existing capacity observation without store reads.
//
// Single mode has one entry, the route's: every fresh box publishing the
// target under home is listed, whatever its placement, and counts when it
// publishes an address. The regional floor does not apply to a single-mode
// claim, which every release serves (controller ruling). A regional claim
// answers regionalPlacementsView.
func (s *Server) placementsView(c domains.Claim, snap edgesfile.Snapshot, boxes []status.Box, now time.Time) placementsAnswer {
	snap = s.dnsAddressSnapshot(snap)
	if c.Regional() {
		return s.regionalPlacementsView(c, snap, boxes, now)
	}
	target := c.Route
	if target == "" {
		// A first-route claim: the hostname is its own route.
		target = c.Host
	}
	serving := servingFiles(snap, target, func(edgesfile.PlacementView) bool { return true })
	heartbeats := freshHeartbeats(boxes, now)
	p := placementState{Target: target, Boxes: []placementBox{}}
	if len(serving) > 0 {
		p.Region = s.homeRegionOut(serving[0].Placement)
	}
	for _, f := range serving {
		hb, fresh := heartbeats[f.Box]
		b := placementBox{Box: f.Box, EIP: f.EIP, AWSRegion: f.Region,
			Counted: fresh && f.EIP != ""}
		if hb.Metrics != nil {
			b.Release = hb.Metrics.Release
		}
		p.Ready = p.Ready || b.Counted
		p.Boxes = append(p.Boxes, b)
	}
	switch {
	case p.Ready:
	case len(serving) == 0:
		p.Reason = reasonNoServingBox
	default:
		p.Reason = reasonNoAddress
	}
	return placementsAnswer{Host: c.Host, Mode: "single", Route: target,
		Wildcard: c.Wildcard, Catchall: c.Catchall, Placements: []placementState{p}}
}

// regionalPlacementsView is placementsView for a regional claim (spec §8):
// one entry per placement in claim order. A placement's serving boxes are
// the fresh boxes whose placement is the region's code and that publish the
// target under home; one counts when its heartbeat is at the regional floor
// and it publishes an address, and the region is ready when one counts. No
// region's boxes stand in for another's. Not ready: no-serving-box (none
// serves), below-floor (some serve, none at the floor), no-address (some
// at the floor, none with an address). Then regionalHold, which holds every
// region at once.
func (s *Server) regionalPlacementsView(c domains.Claim, snap edgesfile.Snapshot, boxes []status.Box, now time.Time) placementsAnswer {
	heartbeats := freshHeartbeats(boxes, now)
	out := placementsAnswer{Host: c.Host, Mode: "regional", Route: c.Route,
		Wildcard: c.Wildcard, Catchall: c.Catchall, Placements: make([]placementState, 0, len(c.Placements))}
	for _, pl := range c.Placements {
		p := placementState{Region: s.homeRegionOut(pl.Region), Target: pl.Host, Boxes: []placementBox{}}
		serving := servingBoxes(snap, pl.Region, pl.Host)
		atFloor := false
		for _, f := range serving {
			hb, fresh := heartbeats[f.Box]
			floor := fresh && boxAtRegionalFloor(hb)
			atFloor = atFloor || floor
			b := placementBox{Box: f.Box, EIP: f.EIP, AWSRegion: f.Region, Counted: floor && f.EIP != ""}
			if hb.Metrics != nil {
				b.Release = hb.Metrics.Release
			}
			p.Ready = p.Ready || b.Counted
			p.Boxes = append(p.Boxes, b)
		}
		switch {
		case p.Ready:
		case len(serving) == 0:
			p.Reason = reasonNoServingBox
		case !atFloor:
			p.Reason = reasonBelowFloor
		default:
			p.Reason = reasonNoAddress
		}
		out.Placements = append(out.Placements, p)
	}
	if reason := regionalHold(c, snap, heartbeats); reason != "" {
		for i := range out.Placements {
			out.Placements[i].Ready, out.Placements[i].Reason = false, reason
		}
	}
	return out
}

// regionalHold is the reason that holds every region of a regional claim
// at once (spec §8), or "". First match wins:
//
//   - evidence-incomplete: the snapshot is not EvidenceComplete (an edges
//     file or heartbeat that did not read, a fresh box with no edges file,
//     a file with no heartbeat), or a fresh heartbeat does not say its
//     alias read succeeded (no metrics, aliases_read false or absent);
//   - route-collision: a fresh file publishes the host or "*."+host under
//     home without the alias mark (an entry that does not decode counts:
//     nothing can vouch for it);
//   - settling: a fresh heartbeat was generated before the claim's
//     created_at (one that does not parse counts), or lists the host or
//     "*."+host among its alias rows, or a fresh file publishes either
//     under home as an alias. Every fresh box must report after creation
//     with no ordinary row for the name before DNS points at it.
func regionalHold(c domains.Claim, snap edgesfile.Snapshot, heartbeats map[string]status.Box) string {
	if !snap.EvidenceComplete() {
		return reasonEvidenceIncomplete
	}
	for _, hb := range heartbeats {
		if hb.Metrics == nil || !hb.Metrics.AliasesRead {
			return reasonEvidenceIncomplete
		}
	}
	keys := []string{c.Host, "*." + c.Host}
	published := func(alias bool) bool {
		for _, f := range snap.Files {
			if !f.Fresh {
				continue
			}
			for _, k := range keys {
				raw, ok := f.Hosts[k]
				if !ok {
					continue
				}
				var h edgesfile.Host
				if err := json.Unmarshal(raw, &h); err != nil {
					if !alias {
						return true
					}
					continue
				}
				if h.Role == edgesfile.RoleHome && h.Alias == alias {
					return true
				}
			}
		}
		return false
	}
	if published(false) {
		return reasonRouteCollision
	}
	created, err := time.Parse(time.RFC3339, c.CreatedAt)
	for _, hb := range heartbeats {
		if err != nil || hb.GeneratedAt.Before(created) {
			return reasonSettling
		}
		for _, k := range keys {
			if _, ok := hb.Metrics.Aliases[k]; ok {
				return reasonSettling
			}
		}
	}
	if published(true) {
		return reasonSettling
	}
	return ""
}

// freshHeartbeats is each box's heartbeat by label, fresh ones only.
func freshHeartbeats(boxes []status.Box, now time.Time) map[string]status.Box {
	out := make(map[string]status.Box, len(boxes))
	for _, b := range boxes {
		if !status.BoxStale(b, now, status.SnapshotPeriod) {
			out[b.Label] = b
		}
	}
	return out
}

// servingBoxes: fresh files whose Placement == code and whose Hosts[target]
// decodes (edgesfile.Host) with Role == edgesfile.RoleHome, sorted by Box.
func servingBoxes(snap edgesfile.Snapshot, code, target string) []edgesfile.PlacementView {
	return servingFiles(snap, target, func(f edgesfile.PlacementView) bool { return f.Placement == code })
}

// servingFiles is servingBoxes with the placement test given: fresh files
// keep(f) admits that publish target under home, sorted by Box.
func servingFiles(snap edgesfile.Snapshot, target string, keep func(edgesfile.PlacementView) bool) []edgesfile.PlacementView {
	var out []edgesfile.PlacementView
	for _, f := range snap.Files {
		if !f.Fresh || !keep(f) || !f.HomeEligible() {
			continue
		}
		raw, ok := f.Hosts[target]
		if !ok {
			continue
		}
		var h edgesfile.Host
		if err := json.Unmarshal(raw, &h); err != nil || h.Role != edgesfile.RoleHome {
			continue
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Box < out[j].Box })
	return out
}

// boxAtRegionalFloor reports whether a box's heartbeat names a platform
// release that parses at or above release.RegionalDomainsFloor, the first
// release that reads a regional claim. Missing or unparseable is false.
// It mirrors boxAtRootfsFloor (rootfs.go).
func boxAtRegionalFloor(b status.Box) bool {
	if b.Metrics == nil {
		return false
	}
	v, ok := release.ParseReleaseVersion(b.Metrics.Release)
	return ok && v.Compare(release.RegionalDomainsFloor) >= 0
}

// The PUT door's member-facing refusals (the approved copy deck, RD rows). The
// neutral 409 of every evidence, walk and overlap refusal is the attach
// door's hostUnavailableMsg, so this door says nothing an attach does not.
const (
	// RD-17: the body names no placement, or more than eight.
	placementsCountMsg = "give between one and eight placements, one per region."
	// RD-24: the claim changed between this request's read and its write.
	placementsChangedMsg = "the placements changed while this request ran. try again."
	// RD-25: a console with the shelved host-claim mode on.
	placementsHostClaimMsg = "regional domains are not available on this console yet."
)

// RD-18.
func placementsRegionTwiceMsg(region string) string {
	return fmt.Sprintf("%s is named twice. give one instance per region.", region)
}

// RD-19.
func placementsHostTwiceMsg(host string) string {
	return fmt.Sprintf("%s is named for two regions. give a different instance in each region.", host)
}

// RD-20. The same bytes for a host nobody holds, another app's or another
// account's, and one of this app's in another region.
func placementsNotInstanceMsg(host, region string) string {
	return fmt.Sprintf("%s is not an instance of this app in %s.", host, region)
}

// RD-21.
func placementsOrdinaryMsg(host string) string {
	return fmt.Sprintf("%s is already attached to this app as an ordinary domain. detach it first, then set its placements to attach it again as a regional domain.", host)
}

// RD-23.
func placementsBelowFloorMsg(box, rel, floor string) string {
	return fmt.Sprintf("%s runs %s, which cannot serve regional domains. try again when every server runs %s or later.", box, rel, floor)
}

// RD-45: a system channel the fresh boxes follow is published below the
// floor (regionalChannelRefusal).
func placementsChannelBelowFloorMsg(channel, rel, floor string) string {
	return fmt.Sprintf("servers on the %s channel are moving to %s, which cannot serve regional domains. try again when they move to %s or later.", channel, rel, floor)
}

// RD-41: RD-23 for a box whose heartbeat names no release.
func placementsNoReleaseMsg(box, floor string) string {
	return fmt.Sprintf("%s does not say which release it runs. try again when every server runs %s or later.", box, floor)
}

// regionalDNSGuidance (RD-44) is a regional domain's DNS advice on
// the domain list, the per-host GET and the settings page, in place of the
// single-edge advice (domainGuidance), which names every edge for one
// route. Where to point DNS is per region, and the placements read says it.
func regionalDNSGuidance(host string) string {
	return fmt.Sprintf("%s is a regional domain. carlos domains placements shows the addresses to point DNS at for each region.", host)
}

// regionalStateDetail (RD-46) is the detail beside a regional domain's
// state on the domain list, the per-host GET and the settings page
// (claimState). Readiness is per region, and the placements read is the
// only surface that judges it.
const regionalStateDetail = "a regional domain is ready region by region. carlos domains placements shows whether each region is ready."

// placementsControlPlaneVerb (RD-40) completes controlPlaneRefusal's
// sentence: "<app> is marked as the control plane, so it cannot be ...".
const placementsControlPlaneVerb = "given a regional domain"

// placementIn is one binding of the PUT body: a region as the member names
// it and the instance hostname that serves the claim there.
type placementIn struct {
	Region string `json:"region"`
	Host   string `json:"host"`
}

// placementsPutBody is the PUT body: the whole set, and the two
// capabilities, which take effect only when the PUT creates the claim.
type placementsPutBody struct {
	Placements []placementIn `json:"placements"`
	Wildcard   *bool         `json:"wildcard,omitempty"`
	Catchall   *bool         `json:"catchall,omitempty"`
}

// handleAPIDomainPlacementsPut answers PUT .../domains/{host}/placements
// (spec §6.2): it creates a regional claim on host, or replaces the set on
// the caller's own. The steps run in the spec's order, and each step's
// refusals come before the next step reads anything:
//
//  1. gates: domainsGate, a person, not temporary, not the control plane,
//     not a host-claim console;
//  2. the hostname;
//  3. the body, each binding an instance record of this app in its region;
//  4. under the app lock, the hostname exclusion and regionalMu, the claim
//     rule (never-served half one: the claim's own state);
//  5. one snapshot (edges files and heartbeats), the declared-ownership
//     walk and the pending-operation read, each failing closed;
//  6. the never-served evidence, the collision and overlap tests, and on a
//     create with catchall the descendant scan, all the neutral 409;
//  7. the activation barrier (§10.3) on the heartbeats step 5 loaded,
//     then the system pointers the fresh boxes follow (one GET each);
//  8. proof and, with wildcard, the enabling gate, when the write creates;
//  9. the write, audited and announced only when bytes changed;
//  10. the GET body, built from the step-5 snapshot. No further reads.
//
// The locks are released on every return.
func (s *Server) handleAPIDomainPlacementsPut(w http.ResponseWriter, r *http.Request) {
	// Step 1.
	p, acct, app, ok := s.domainsGate(w, r)
	if !ok {
		return
	}
	if !s.apiPerson(w, r) {
		return
	}
	if s.refuseTemporary(w, acct, app, "attach a domain to it") {
		return
	}
	if s.refuseControlPlane(w, acct, app, placementsControlPlaneVerb) {
		return
	}
	// The shelved host-claim mode writes claims through another authority
	// that knows nothing of placements (plan, "spec against the code" 9).
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, placementsHostClaimMsg)
		return
	}

	// Step 2. The hostname becomes a bucket key segment and, on every box,
	// a routing key: nothing below runs until it is well formed.
	host, ok := domains.NormalizeAliasHost(r.PathValue("host"))
	if !ok {
		jsonError(w, http.StatusBadRequest,
			"invalid hostname — attach a full hostname like tickets.example.com")
		return
	}
	// The namespace view (account subdomains §4.5), read once and only for
	// a host under the apps domain; a listing that fails, or a label whose
	// namespace claim did not read, refuses here, retryably.
	nsCtx, nsCancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	v, ref := s.doorNamespaces(nsCtx, host)
	nsCancel()
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if s.domainHostPolicy(v, host, acct.Sqid) != hostOpen || s.directAppsDomainHost(host) {
		jsonError(w, http.StatusBadRequest, "that hostname is platform-managed")
		return
	}

	// Step 3. Strict decoding: the capabilities are fixed for the claim's
	// life, so a misspelt key must not create a claim without them.
	var in placementsPutBody
	if !readJSONStrictLimit(w, r, &in, 8<<10) {
		return
	}
	// The sign-in shape lock, shared, before step 4's locks and held
	// through the write: a protected app's placements stay (spec §4).
	_, unhold, ok := s.signinDoorJSON(w, r, acct, app)
	if !ok {
		return
	}
	defer unhold()
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	set, ref := s.placementsBindings(ctx, acct, app, host, in.Placements)
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// The capabilities a create writes: an absent field is false. An update
	// judges the body against the stored claim instead (step 4).
	wantWildcard := in.Wildcard != nil && *in.Wildcard
	wantCatchall := in.Catchall != nil && *in.Catchall

	// Step 4. The app lock and the hostname exclusion in every mode:
	// instance create's regional recheck runs under that exclusion, and so
	// do every create, retirement, migration and recovery of the host, so
	// step 5's PendingForHost read cannot be overtaken. Then regionalMu,
	// held from the evidence to the write.
	defer s.lockAppHost(acct.Sqid, app, host)()
	s.regionalMu.Lock()
	defer s.regionalMu.Unlock()
	now := time.Now()
	prove := onceProver(s.domainProver(ctx, v, host, acct.Sqid))
	cur, etag, err := domains.GetClaimETag(ctx, s.cfg.Releases, host)
	if errors.Is(err, os.ErrNotExist) {
		cur, etag, err = nil, "", nil
	}
	if err != nil {
		log.Printf("console: api domain placements put %s/%s %s: read claim: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the hostname")
		return
	}
	// Choice B (account subdomains §4.2), on the claim just read under the
	// locks: a new claim under a label that is not this account's, or a
	// catch-all that would serve names below one, is refused. A claim the
	// account already holds at host is not a new host. Decided from the
	// label and the account's own claim only, so it says nothing about
	// anyone else's.
	// Serving coverage after the write: the caller's own regional claim
	// keeps its fixed capabilities; anything else is replaced by the
	// body's.
	coverageAfter := wantWildcard && wantCatchall
	if cur != nil && cur.Account == acct.Sqid && cur.Regional() {
		coverageAfter = cur.Wildcard && cur.Catchall
	}
	if ref := s.namespaceCreateRefusal(v, host, acct.Sqid, cur, coverageAfter); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// The plan cap on custom domains (customDomainRefusal: the console's own
	// database, no bucket request) comes before any answer about another
	// owner's claim, as attach puts it before its ownership check: judged
	// after, a capped caller would read "someone holds this" from the
	// neutral 409 against the cap sentence for a free name. Only a claim
	// the caller already holds, verified, skips it: that is no new domain.
	own := cur != nil && cur.Account == acct.Sqid && cur.App == app
	if !own || cur.Pending {
		if ref := s.customDomainRefusal(acct, host); ref != nil {
			writeJSON(w, ref.Status, capOrError(ref))
			return
		}
	}
	// create: the write makes a new claim, from nothing or over a pending
	// one, and nothing of a replaced pending claim survives it.
	create := true
	switch {
	case cur == nil:
	case own && cur.Regional():
		create = false
		// An omitted capability is the stored one, so a body naming only
		// an unchanged catchall:true is the same values, written nowhere
		// (T7+T8 R1 P2-2); a named one that differs is refused.
		if (in.Wildcard != nil && *in.Wildcard != cur.Wildcard) || (in.Catchall != nil && *in.Catchall != cur.Catchall) {
			// Ruling 6: fixed at creation. The caller's own claim, so
			// saying so reveals nothing.
			jsonError(w, http.StatusConflict, domains.ErrRegionalClaim.Error())
			return
		}
	case own && cur.Pending:
		// A pending claim never derived a row on any binary since #215,
		// so replacing it is not a conversion.
	case own:
		// A verified ordinary claim may have served as an alias or a first
		// route, and nothing can show that it did not (ruling 4).
		jsonError(w, http.StatusConflict, placementsOrdinaryMsg(host))
		return
	case cur.Pending && (!cur.PendingLive(now) || prove()):
		// Another owner's reservation, which AttachClaimProven's rule
		// lets this caller take: run out, or proven now.
	default:
		jsonError(w, http.StatusConflict, hostUnavailableMsg)
		return
	}
	// A create writes the body's capabilities, absent ones false, and a
	// catch-all nobody can serve TLS for is refused, nothing written.
	if create && wantCatchall && !wantWildcard {
		jsonError(w, http.StatusUnprocessableEntity, domains.ErrCatchallNeedsWildcard.Error())
		return
	}

	// Step 5. One snapshot, shared by every check below and the answer.
	var (
		snap     edgesfile.Snapshot
		snapErr  error
		boxes    []status.Box
		complete bool
		boxesErr error
	)
	runConcurrently(
		func() { snap, snapErr = readEdgesSnapshotConcurrently(ctx, s.cfg.Releases) },
		func() { boxes, complete, boxesErr = s.loadBoxes(ctx, s.cfg.Releases, "") },
	)
	if err := errors.Join(snapErr, boxesErr); err != nil {
		log.Printf("console: api domain placements put %s/%s %s: snapshot: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusServiceUnavailable, placementsUnreadableMsg)
		return
	}
	snap = edgesfile.JoinLive(snap, boxes, complete, nil, now)
	// The incomplete-evidence check, run once (controller ruling): the
	// barrier at step 7 judges the same heartbeats and does not repeat it.
	if regionalEvidenceMissing(boxes, snap.EvidenceComplete(), now) {
		log.Printf("console: api domain placements put %s/%s %s: evidence incomplete (edges complete %v, heartbeats complete %v)",
			acct.Sqid, app, host, snap.Complete, snap.BoxesComplete)
		jsonError(w, http.StatusServiceUnavailable, placementsUnreadableMsg)
		return
	}

	// Step 6 (with step 5's walk and pending read, which fail closed first).
	if ref := s.regionalEvidenceRefusal(ctx, host, snap, boxes, now); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if ref := s.regionalOverlapRefusal(ctx, host, acct.Sqid, snap, boxes, now); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if create && wantCatchall {
		if ref := s.regionalDescendantRefusal(ctx, host); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}
	// First claim wins (security hunt H5-M1, review round 2): a claim
	// created with wildcard and catch-all meets the capability door's
	// foreign-child refusal. After the regional scan, as there.
	if create && wantWildcard && wantCatchall {
		if ref := s.foreignChildRefusal(ctx, host, acct.Sqid); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}

	// Step 7.
	if ref := regionalReadyRefusal(boxes, now); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if ref := s.regionalChannelRefusal(ctx, boxes, now); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}

	// Steps 8 and 9.
	next := domains.Claim{Host: host, Account: acct.Sqid, App: app, Placements: set}
	if create {
		next.Route = set[0].Host // the first binding in body order
		next.CreatedAt = now.UTC().Format(time.RFC3339)
		next.CreatedBy = auditActor(p, acct)
		next.Wildcard, next.Catchall = wantWildcard, wantCatchall
		// The PUT never writes a pending claim.
		if !prove() {
			writeJSON(w, http.StatusConflict, attachAnswer(host, next.Route, false, true, s.domainChallenge(host, acct.Sqid)))
			return
		}
		if wantWildcard {
			if ref := s.wildcardEnablingRefusal(ctx, p, host); ref != nil {
				jsonError(w, ref.Status, ref.Msg)
				return
			}
		}
	} else {
		next.Route = domains.RegionalRoute(set, cur.Route)
		next.CreatedAt, next.CreatedBy = cur.CreatedAt, cur.CreatedBy
		next.Wildcard, next.Catchall = cur.Wildcard, cur.Catchall
	}
	changed, err := domains.SetClaimPlacements(ctx, s.cfg.Releases, next, cur, etag)
	if errors.Is(err, release.ErrCASConflict) {
		jsonError(w, http.StatusConflict, placementsChangedMsg)
		return
	} else if err != nil {
		log.Printf("console: api domain placements put %s/%s %s: write: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not attach the hostname — try again")
		return
	}
	if changed {
		pairs := make([]string, 0, len(set))
		for _, b := range set {
			pairs = append(pairs, s.homeRegionOut(b.Region)+"="+b.Host)
		}
		sort.Strings(pairs)
		s.auditActivity(acct, app, auditActor(p, acct), Activity{
			Action: "domain-placements", TargetType: "instance", Target: next.Route,
			Detail: "set placements of " + host + ": " + strings.Join(pairs, ", ") + " (cli)",
		})
		s.bumpSerial(ctx)
	}

	// Step 10. The claim as written (SetClaimPlacements stores the set in
	// region order) and the step-5 snapshot.
	written := next
	written.Schema = 2
	written.Placements = append([]domains.Placement(nil), set...)
	sort.SliceStable(written.Placements, func(i, j int) bool { return written.Placements[i].Region < written.Placements[j].Region })
	writeJSON(w, http.StatusOK, s.placementsView(written, snap, boxes, now))
}

// onceProver asks prove at most once: the claim rule (another owner's live
// reservation) and the proof step (any create) share one TXT lookup.
func onceProver(prove func() bool) func() bool {
	var (
		once   sync.Once
		proven bool
	)
	return func() bool {
		once.Do(func() { proven = prove() })
		return proven
	}
}

// placementsBindings is step 3 for the body's placements: 1 to 8; each
// region a code (the home's name is ""), named once; each host a hostname,
// named once; and each host an instance record of acct/app in that region
// that can carry a regional name: an instance (no static or service
// kind), not a replica, not fleet-placed, not TCP-backed (Addr or Addrs).
// A host that is not one answers RD-20 whatever the reason, so the door
// says nothing of other apps' and accounts' instances. Sorted by nothing: body order is kept.
func (s *Server) placementsBindings(ctx context.Context, acct *Account, app, host string, in []placementIn) ([]domains.Placement, *doorRefusal) {
	if len(in) == 0 || len(in) > domains.MaxPlacements {
		return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: placementsCountMsg}
	}
	set := make([]domains.Placement, 0, len(in))
	named := make([]string, 0, len(in)) // each region as the member named it
	regions, hosts := map[string]bool{}, map[string]bool{}
	for _, b := range in {
		given := strings.TrimSpace(b.Region)
		if given == "" {
			return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: placementsNotInstanceMsg(b.Host, given)}
		}
		code := s.homeRegionIn(strings.ToLower(given))
		if regions[code] {
			return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: placementsRegionTwiceMsg(given)}
		}
		regions[code] = true
		host, ok := domains.NormalizeAliasHost(strings.TrimSpace(b.Host))
		if !ok || strings.HasSuffix(host, provision.SidecarSuffix) {
			return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: placementsNotInstanceMsg(b.Host, given)}
		}
		if hosts[host] {
			return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: placementsHostTwiceMsg(host)}
		}
		hosts[host] = true
		set = append(set, domains.Placement{Region: code, Host: host})
		named = append(named, given)
	}
	recs, _, err := s.listRecords(ctx, acct.Sqid, app, instanceListMax)
	if err != nil {
		log.Printf("console: api domain placements put %s/%s: list records: %v", acct.Sqid, app, err)
		return nil, &doorRefusal{Status: http.StatusBadGateway, Msg: "could not read this app's instances"}
	}
	byHost := make(map[string]provision.Record, len(recs))
	for _, rec := range recs {
		byHost[rec.Host] = rec
	}
	for i, b := range set {
		rec, ok := byHost[b.Host]
		_, fleet := registry.FleetPlacement(rec.Region)
		// A TCP-backed instance (Addr or Addrs) has no derived socket, so
		// RegionalTarget could never serve it there.
		tcp := len(rec.AddrsOrDefault()) > 0
		if !ok || rec.Region != b.Region || rec.KindOrDefault() != "instance" || rec.Role != "" || fleet || tcp {
			return nil, &doorRefusal{Status: http.StatusBadRequest, Msg: placementsNotInstanceMsg(b.Host, named[i])}
		}
	}
	if len(s.cfg.RegionIngress) > 0 {
		for _, b := range set {
			rec := byHost[b.Host]
			if rec.HA || s.haRegion(b.Region) {
				return nil, &doorRefusal{Status: http.StatusConflict, Msg: s.configuredPlacementGuidance(host)}
			}
		}
	}
	return set, nil
}

// regionalEvidenceMissing is the PUT's incomplete-evidence rule (spec §6.2
// step 5): the snapshot is not complete (an edges file or heartbeat that
// did not read, a fresh box with no edges file, a file with no heartbeat),
// no box is fresh, or a fresh box's heartbeat carries no metrics. Short of
// that, "no box holds the name" cannot be concluded.
func regionalEvidenceMissing(boxes []status.Box, complete bool, now time.Time) bool {
	if !complete {
		return true
	}
	fresh := freshHeartbeats(boxes, now)
	if len(fresh) == 0 {
		return true
	}
	for _, b := range fresh {
		if b.Metrics == nil {
			return true
		}
	}
	return false
}

// regionalEvidenceRefusal is spec §6.2 step 6's never-served and collision
// tests, with step 5's two reads that feed it. The reads come first and fail
// closed (503 RD-22); then, with no owner exemption, any of these refuses
// with the neutral 409:
//
//   - an instance record declared at host, under any account and app, the
//     caller's own included (the walk, provision.RecordHostDeclared);
//   - a pending allocation, retirement or migration of host
//     (PendingForHost, read under the hostname exclusion the caller holds);
//   - a fresh edges file publishing host or "*."+host under role home,
//     alias or not;
//   - a fresh heartbeat listing host, "*."+host or "*."+parent among its
//     alias rows.
func (s *Server) regionalEvidenceRefusal(ctx context.Context, host string, snap edgesfile.Snapshot, boxes []status.Box, now time.Time) *doorRefusal {
	unreadable := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: placementsUnreadableMsg}
	declared, err := provision.RecordHostDeclared(ctx, s.cfg.Releases, host)
	if err != nil {
		log.Printf("console: api domain placements %s: record walk: %v", host, err)
		return unreadable
	}
	pending, err := s.store.PendingForHost(host, "")
	if err != nil {
		log.Printf("console: api domain placements %s: pending operations: %v", host, err)
		return unreadable
	}
	taken := &doorRefusal{Status: http.StatusConflict, Msg: hostUnavailableMsg}
	if declared || pending > 0 {
		return taken
	}
	if publishedHome(snap, host) || publishedHome(snap, "*."+host) {
		return taken
	}
	keys := []string{host, "*." + host}
	if parent := parentOf(host); parent != "" {
		keys = append(keys, "*."+parent)
	}
	if heartbeatLists(boxes, now, keys...) {
		return taken
	}
	return nil
}

// regionalOverlapRefusal is spec §6.7's table for a regional claim on host
// (X) with parent P: the keys that could cover a regional name are *.P
// (covers X) and *.X (covers the names under X).
//
//   - domains/*.X.json, always: any object there, whatever its state or
//     body, refuses;
//   - when P has an interior dot (so a claim can exist there):
//     domains/P.json with Catchall, of any schema (a body that does not
//     parse refuses), and domains/*.P.json, any object but one: the
//     account namespace claim (account subdomains §4.4) that account holds
//     on P, in force (ownNamespaceClaim). It is not a catch-all: it serves
//     nothing at X, and a box derives no name over an exact claim, so it
//     does not stop the name's own holder from placing hosts under it. A
//     foreign, retired, malformed or unreadable one refuses as before;
//   - a fresh edges file publishing *.P under role home;
//   - a fresh heartbeat listing *.P.
//
// A not-found GET passes; any other GET error is 503 RD-22. Every refusal
// is the neutral 409.
func (s *Server) regionalOverlapRefusal(ctx context.Context, host, account string, snap edgesfile.Snapshot, boxes []status.Box, now time.Time) *doorRefusal {
	taken := &doorRefusal{Status: http.StatusConflict, Msg: hostUnavailableMsg}
	unreadable := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: placementsUnreadableMsg}
	parent := parentOf(host)
	if parent != "" && (publishedHome(snap, "*."+parent) || heartbeatLists(boxes, now, "*."+parent)) {
		return taken
	}
	// get is one claim object's bytes: found false on not-found, ref set on
	// any other error.
	get := func(claimHost string) (body []byte, found bool, ref *doorRefusal) {
		raw, _, err := s.cfg.Releases.Get(ctx, domains.ClaimKey(claimHost))
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			log.Printf("console: api domain placements %s: overlap read of %s: %v", host, claimHost, err)
			return nil, false, unreadable
		}
		return raw, true, nil
	}
	if _, found, ref := get("*." + host); ref != nil {
		return ref
	} else if found {
		return taken
	}
	if !strings.Contains(parent, ".") {
		// No claim can exist at P or *.P (NormalizeAliasHost wants an
		// interior dot), so neither is read.
		return nil
	}
	if raw, found, ref := get(parent); ref != nil {
		return ref
	} else if found {
		var c struct {
			Catchall bool `json:"catchall"`
		}
		if err := json.Unmarshal(raw, &c); err != nil || c.Catchall {
			return taken
		}
	}
	if raw, found, ref := get("*." + parent); ref != nil {
		return ref
	} else if found && !s.ownNamespaceClaim(raw, "*."+parent, account) {
		return taken
	}
	return nil
}

// ownNamespaceClaim reports whether raw, the object at claim host
// "*.<parent>", is account's namespace claim for parent's label, in force:
// it parses, sits at that host, and domains.AccountNamespaces trusts it
// (verified, nothing but the namespace, a nameable label under this
// deployment's apps domain) and gives the name to account. A retired one is
// not in force. Anything else is not.
func (s *Server) ownNamespaceClaim(raw []byte, claimHost, account string) bool {
	domain := s.appsDomain()
	name, ok := domains.ParseNamespaceHost(claimHost, domain)
	if !ok || account == "" {
		return false
	}
	var c domains.Claim
	if err := json.Unmarshal(raw, &c); err != nil || c.Schema != 1 || c.Host != claimHost {
		return false
	}
	byName, _ := domains.AccountNamespaces([]domains.Claim{c}, domain)
	return byName[name] == account
}

// regionalDescendantRefusal is the descendant scan (spec §6.7): a claim on
// any "<label>.<parent>" that is regional, or that the listing shows but
// could not read, makes a catch-all on parent impossible. A listing error
// is 503 RD-22. The 409 is the neutral one; a door that names the reason
// (the capability and instance catch-all doors, Task 8) maps it to its own
// sentence.
func (s *Server) regionalDescendantRefusal(ctx context.Context, parent string) *doorRefusal {
	claims, unread, err := s.claims.ListWithUnread(ctx, s.cfg.Releases)
	if err != nil {
		log.Printf("console: regional descendant scan under %s: %v", parent, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: placementsUnreadableMsg}
	}
	under := func(h string) bool {
		label, ok := strings.CutSuffix(h, "."+parent)
		return ok && label != "" && !strings.Contains(label, ".")
	}
	for _, c := range claims {
		if c.Regional() && under(c.Host) {
			return &doorRefusal{Status: http.StatusConflict, Msg: hostUnavailableMsg}
		}
	}
	for _, u := range unread {
		if under(u.Host) {
			return &doorRefusal{Status: http.StatusConflict, Msg: hostUnavailableMsg}
		}
	}
	return nil
}

// regionalReadyRefusal is the activation barrier (spec §10.3) on the
// heartbeats the PUT already loaded, after step 5 has judged them complete
// (regionalEvidenceMissing, the one incomplete-evidence check). A fresh box
// below release.RegionalDomainsFloor, a missing or unparseable release
// included, is a 409 naming the first by label with its release. Then a
// fresh box whose heartbeat does not say its alias read succeeded is
// incomplete evidence, 503 RD-22. The floor test runs first so that a box
// on a binary that predates aliases_read, which never sends it, is the one
// the 409 names. Every platform box counts: every edge must hold the
// regional entry.
func regionalReadyRefusal(boxes []status.Box, now time.Time) *doorRefusal {
	fresh := freshHeartbeats(boxes, now)
	labels := make([]string, 0, len(fresh))
	for label := range fresh {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	floor := "v" + release.RegionalDomainsFloor.String()
	for _, label := range labels {
		b := fresh[label]
		if boxAtRegionalFloor(b) {
			continue
		}
		if b.Metrics == nil || b.Metrics.Release == "" {
			return &doorRefusal{Status: http.StatusConflict, Msg: placementsNoReleaseMsg(label, floor)}
		}
		return &doorRefusal{Status: http.StatusConflict, Msg: placementsBelowFloorMsg(label, b.Metrics.Release, floor)}
	}
	for _, label := range labels {
		if b := fresh[label]; b.Metrics == nil || !b.Metrics.AliasesRead {
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: placementsUnreadableMsg}
		}
	}
	return nil
}

// regionalChannelRefusal is the barrier's second half (#447 T10 R1 P1),
// run under regionalMu after regionalReadyRefusal has passed every fresh
// box: a box at the floor today still follows its system channel, so a
// channel whose published pointer names a release below the floor (or one
// that does not parse) is a downgrade on its way to boxes the heartbeats
// still show at the floor. The PUT refuses it, 409 RD-45 naming the first
// such channel. One pointer GET per channel the fresh heartbeats follow
// (a box that names none follows stable, as boxSystemChannel does): a
// channel with no pointer has nothing on its way; a pointer that cannot
// be read or verified is incomplete evidence, 503 RD-22. The promotion
// doors publish under the same mutex (regionalFloorPublish), so a
// downgrade is either published before this read or judged after the
// claim is written.
func (s *Server) regionalChannelRefusal(ctx context.Context, boxes []status.Box, now time.Time) *doorRefusal {
	followed := map[string]bool{}
	for _, b := range freshHeartbeats(boxes, now) {
		ch := ""
		if b.Metrics != nil {
			ch = b.Metrics.SystemChannel
		}
		if ch == "" {
			ch = release.RungStable
		}
		followed[ch] = true
	}
	channels := make([]string, 0, len(followed))
	for ch := range followed {
		channels = append(channels, ch)
	}
	sort.Strings(channels)
	floor := "v" + release.RegionalDomainsFloor.String()
	for _, ch := range channels {
		p, _, err := release.GetSystemPointer(ctx, s.cfg.Releases, s.cfg.ReleasePub, release.SystemComponentRouter, ch)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Printf("console: regional barrier: system pointer %s: %v", ch, err)
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: placementsUnreadableMsg}
		}
		if v, ok := release.ParseReleaseVersion(p.Current.Version); !ok || v.Compare(release.RegionalDomainsFloor) < 0 {
			return &doorRefusal{Status: http.StatusConflict, Msg: placementsChannelBelowFloorMsg(ch, p.Current.Version, floor)}
		}
	}
	return nil
}

// parentOf is host without its first label ("" for a one-label host).
func parentOf(host string) string {
	_, parent, ok := strings.Cut(host, ".")
	if !ok {
		return ""
	}
	return parent
}

// publishedHome reports whether any fresh edges file publishes key under
// role home, alias or not. An entry that does not decode counts: the door
// cannot vouch for it.
func publishedHome(snap edgesfile.Snapshot, key string) bool {
	for _, f := range snap.Files {
		if !f.Fresh {
			continue
		}
		raw, ok := f.Hosts[key]
		if !ok {
			continue
		}
		var h edgesfile.Host
		if err := json.Unmarshal(raw, &h); err != nil || h.Role == edgesfile.RoleHome {
			return true
		}
	}
	return false
}

// heartbeatLists reports whether any fresh heartbeat lists one of keys among
// its alias rows (Metrics.Aliases: every route_aliases row on the box,
// published or not, plus its stamped routes).
func heartbeatLists(boxes []status.Box, now time.Time, keys ...string) bool {
	for _, b := range freshHeartbeats(boxes, now) {
		if b.Metrics == nil {
			continue
		}
		for _, k := range keys {
			if _, ok := b.Metrics.Aliases[k]; ok {
				return true
			}
		}
	}
	return false
}

const configuredRegionalDetail = "Regional placement details are not available in this view."

func (s *Server) configuredPlacementGuidance(host string) string {
	return fmt.Sprintf("Placement readiness for %s is unavailable here. For DNS, use the configured public ingress addresses: %s.", host, strings.Join(s.edgeIPs(context.Background()), ", "))
}

// ingressTargetRecord shares regional domain target reads within a view
// request, including failed reads. Write validation supplies its own records.
func (s *Server) ingressTargetRecord(ctx context.Context, acct, app, host string) (*provision.Record, error) {
	return memoize(ctx, "ingress-target:"+acct+"/"+app+"/"+host, func() (*provision.Record, error) {
		rec, _, err := s.readRecord(ctx, acct, app, host)
		return rec, err
	})
}

// configuredPlacementBlocked runs only after the claim's authorization and
// team gates. A missing record has no immutable flag, but the active region
// still applies. Regional claims need no record read to establish that gate.
func (s *Server) configuredPlacementBlocked(ctx context.Context, c domains.Claim) (bool, error) {
	if len(s.cfg.RegionIngress) == 0 {
		return false, nil
	}
	if c.Regional() {
		for _, pl := range c.Placements {
			if s.haRegion(pl.Region) {
				return true, nil
			}
		}
		for _, pl := range c.Placements {
			rec, err := s.ingressTargetRecord(ctx, c.Account, c.App, pl.Host)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return false, err
			}
			if rec != nil && (rec.HA || s.haRegion(rec.Region)) {
				return true, nil
			}
		}
		return false, nil
	}
	target := c.Route
	if target == "" {
		target = c.Host
	}
	rec, err := s.ingressTargetRecord(ctx, c.Account, c.App, target)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return rec != nil && (rec.HA || s.haRegion(rec.Region)), nil
}

func (s *Server) refuseConfiguredPlacements(w http.ResponseWriter, r *http.Request, c domains.Claim) bool {
	blocked, err := s.configuredPlacementBlocked(r.Context(), c)
	if err != nil {
		jsonError(w, http.StatusServiceUnavailable, placementsUnreadableMsg)
		return true
	}
	if blocked {
		jsonError(w, http.StatusConflict, s.configuredPlacementGuidance(c.Host))
		return true
	}
	return false
}

// configuredRegionalGuidance degrades only this row on a failed read. A
// single-mode row must retain its DNS records without reading its target.
func (s *Server) configuredRegionalGuidance(ctx context.Context, c domains.Claim) (string, string) {
	if !c.Regional() {
		return "", ""
	}
	blocked, err := s.configuredPlacementBlocked(ctx, c)
	if blocked || err != nil {
		return s.configuredPlacementGuidance(c.Host), configuredRegionalDetail
	}
	return regionalDNSGuidance(c.Host), regionalStateDetail
}
