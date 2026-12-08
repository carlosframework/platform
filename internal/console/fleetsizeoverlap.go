// Fleet sizes that cannot overlap-deploy (#892, plan 2026-12-08).
//
// With more than one copy, a deploy starts each copy's new build beside its
// old one on the same box, so the box needs room for two of the size at
// once. Until the platform can take a box out of service to deploy it (S3,
// the drain swap), a fleet size may use at most half of a box's fleet
// budget while copies are above 1. The doors ask fleetOverlapRefusal; the
// one predicate is fleetSizeOverlapFits.
package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// Door copy (deck 2026-11-11-stateless-replicas-scale-copy.md, section S2).
const (
	// PS-2-C16: the policy and placement refusal (409). Args: size, box,
	// largest fitting size.
	fleetOverlapPolicyMsg = "with more than one copy, a deploy starts the new build beside the old one, so size %s needs room for two copies on %s. choose %s or smaller, or set --copies 1 first"
	// PS-2-C17: the copies raise refusal (409). Args: size, box, largest
	// fitting size.
	fleetOverlapCopiesMsg = "more than one copy means a deploy starts the new build beside the old one, so size %s needs room for two copies on %s. choose %s or smaller first"
	// PS-2-C18: the policy GET's and PUT's report of an instance already
	// over the limit, a reply warning and never a refusal. Args: instance
	// host, copies, effective size, box, largest fitting size.
	fleetOverlapWarnMsg = "warning: %s runs %d copies at size %s, which is too big for %s to start a new build beside the old one, so deploys to it will fail. choose %s or smaller"
)

// fleetOverlapWarnBudget is the PUT's own deadline for its PS-2-C18
// warnings, read after the publication, so they never use up the write's.
const fleetOverlapWarnBudget = 5 * time.Second

// fleetSizeOverlapFits is whether a box of totalMiB (0 is unknown) has room
// for two copies of size side by side, as a deploy at copies above 1 starts
// them: a shared size always does (the quarter rule, sizeFits, judges it);
// a fleet size needs a known total whose fleet budget holds twice the size.
//
// Removable when S3 (the drain swap) lands: delete it and its callers then.
func fleetSizeOverlapFits(totalMiB int64, size cgroup.Size) bool {
	if !cgroup.FleetSize(size.Name) {
		return true
	}
	return totalMiB > 0 && 2*size.Limit.MemoryMax <= cgroup.FleetMemoryBudget(totalMiB<<20)
}

// largestOverlapSize is the largest row of cgroup.Sizes a box of totalMiB
// holds at copies above 1 (sizeFits and fleetSizeOverlapFits), the size a
// refusal names; ok is false when no row fits.
func largestOverlapSize(totalMiB int64) (cgroup.Size, bool) {
	for i := len(cgroup.Sizes) - 1; i >= 0; i-- {
		if s := cgroup.Sizes[i]; sizeFits(totalMiB, s) && fleetSizeOverlapFits(totalMiB, s) {
			return s, true
		}
	}
	return cgroup.Size{}, false
}

// fleetOverlapRefusal is the overlap rule over boxes, the boxes the door's
// own destination rule admits: nil for copies 1, a shared size or no
// boxes. A box with no total is sizeNoTotalMsg (409). Otherwise the
// smallest box (ties by label) must pass fleetSizeOverlapFits, else msg
// (PS-2-C16 or PS-2-C17) names the size, that box and the largest size it
// holds. A box that holds no size at all is PS-2-C01 (fleetSizeRoomMsg).
func fleetOverlapRefusal(boxes []sizeBox, size cgroup.Size, copies int, msg string) *doorRefusal {
	if copies <= 1 || !cgroup.FleetSize(size.Name) || len(boxes) == 0 {
		return nil
	}
	var smallest *sizeBox
	for i := range boxes {
		b := &boxes[i]
		if b.TotalMiB <= 0 {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(sizeNoTotalMsg, b.Box)}
		}
		if smallest == nil || b.TotalMiB < smallest.TotalMiB ||
			(b.TotalMiB == smallest.TotalMiB && b.Box < smallest.Box) {
			smallest = b
		}
	}
	if fleetSizeOverlapFits(smallest.TotalMiB, size) {
		return nil
	}
	largest, ok := largestOverlapSize(smallest.TotalMiB)
	if !ok {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fleetSizeRoomMsg, size.Name, smallest.Box)}
	}
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(msg, size.Name, smallest.Box, largest.Name)}
}

// appCopiesOf is the app's copies: appconfig.CopiesOf of its default-bundle
// manifest, read as the copies door reads it (copiesDefault). An absent
// manifest is 1; a read that fails is an error.
func (s *Server) appCopiesOf(ctx context.Context, acct *Account, app string) (int, error) {
	cfg, err := s.copiesDefault(ctx, acct.Sqid, app)
	if err != nil {
		return 0, err
	}
	return appconfig.CopiesOf(&cfg.manifest), nil
}

// policyOverlap is what the policy door's overlap check needs beyond the
// size check's own read (sizeCapacityCheck): the app and the PUT's old and
// next policies. nil for every other caller.
type policyOverlap struct {
	app       string
	old, next apppolicy.Policy
}

// policyOverlapCheck is sizeCapacityCheck's call, in its fleet-size branch,
// before the generic room refusal (fleetSizeRefusal) and over the same
// sizeBoxes read (readErr is that read's error): policyOverlapRefusal. A
// box read that failed is 503 sizeUnreadMsg, never the shared-placement
// refusal fleetSizeRefusal would give a read that named no fleet. A read
// that is otherwise incomplete, or names a destination that is not the
// account's own fleet, is left to fleetSizeRefusal, which refuses every
// such read (503 sizeUnreadMsg, or PS-2-C02), so it never passes through.
func (s *Server) policyOverlapCheck(ctx context.Context, acct *Account, ov *policyOverlap, recs []provision.Record, boxes []sizeBox, complete, fleetOnly bool, readErr error) *doorRefusal {
	if ov == nil {
		return nil
	}
	if readErr != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	}
	if !complete || !fleetOnly {
		return nil
	}
	return s.policyOverlapRefusal(ctx, acct, ov.app, ov.old, ov.next, recs, boxes)
}

// policyOverlapRefusal is the policy door's overlap rule (PS-2-C16): for
// every live record of recs (or the default, for an app with none) whose
// effective size goes up from old to next to a fleet size, the app's
// copies (read once) and that size must pass fleetOverlapRefusal on
// boxes. Lowering, keeping a size and egress-only edits read nothing. A
// copies read that fails is 503 sizeUnreadMsg.
func (s *Server) policyOverlapRefusal(ctx context.Context, acct *Account, app string, old, next apppolicy.Policy, recs []provision.Record, boxes []sizeBox) *doorRefusal {
	var raised []cgroup.Size
	for _, rec := range overlapLive(recs) {
		from, _ := cgroup.SizeByName(replicaSizeName(old.SizeFor(rec.Host, rec.CreatedAt)))
		to, ok := cgroup.SizeByName(replicaSizeName(next.SizeFor(rec.Host, rec.CreatedAt)))
		if ok && cgroup.FleetSize(to.Name) && to.Limit.MemoryMax > from.Limit.MemoryMax {
			raised = append(raised, to)
		}
	}
	if len(raised) == 0 {
		return nil
	}
	copies, err := s.appCopiesOf(ctx, acct, app)
	if err != nil {
		s.policyLogf("console: size check %s/%s: copies: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	}
	for _, size := range raised {
		if ref := fleetOverlapRefusal(boxes, size, copies, fleetOverlapPolicyMsg); ref != nil {
			return ref
		}
	}
	return nil
}

// overlapLive is recs's live records, or, with none, the app's default
// record (no host), which every policy sizes at its default.
func overlapLive(recs []provision.Record) []provision.Record {
	var live []provision.Record
	for _, rec := range recs {
		if !rec.Retired {
			live = append(live, rec)
		}
	}
	if len(live) == 0 {
		live = append(live, provision.Record{})
	}
	return live
}

// overlapEffectiveSize is rec's size under the larger of base and bucket
// (nil: no published object); ok is false when neither names a known size.
func overlapEffectiveSize(rec provision.Record, base, bucket *apppolicy.Policy) (cgroup.Size, bool) {
	size, ok := cgroup.SizeByName(replicaSizeName(base.SizeFor(rec.Host, rec.CreatedAt)))
	if bucket == nil {
		return size, ok
	}
	if b, bok := cgroup.SizeByName(replicaSizeName(bucket.SizeFor(rec.Host, rec.CreatedAt))); bok && (!ok || b.Limit.MemoryMax > size.Limit.MemoryMax) {
		return b, true
	}
	return size, ok
}

// policyClearedOverrideChecks is the check a PUT that clears host's size
// override adds to policySizeChecks: when next's default is a fleet size
// larger than the cleared override, the instance's size goes up to it, so
// the fleet-size branch (and lockFleetSizes) judges it. A stale override
// (req.clearedStale: the instance was recreated since) was not the
// instance's size, so clearing it changes nothing and adds no check.
func policyClearedOverrideChecks(old, next apppolicy.Policy, req policyPutReq) []policySizeCheckItem {
	if req.Size == nil || req.Size.Value != policySizeValueDefault || req.clearedStale {
		return nil
	}
	host := strings.ToLower(req.Size.Host)
	o, had := old.Sizes[host]
	if _, still := next.Sizes[host]; !had || still {
		return nil
	}
	def, ok := cgroup.SizeByName(next.DefaultSize)
	if !ok || !cgroup.FleetSize(def.Name) {
		return nil
	}
	if prev, ok := cgroup.SizeByName(replicaSizeName(o.Size)); ok && prev.Limit.MemoryMax >= def.Limit.MemoryMax {
		return nil
	}
	return []policySizeCheckItem{{size: def}}
}

// copiesOverlapRefusal is the copies door's overlap rule (PS-2-C17), which
// copiesSizeRefusal asks before its count: only for a raise above 1. For
// each of live (the live records, or the default record), the boxes
// replicaCandidates marks eligible today (at its size under published,
// with v's destination gate) must pass fleetOverlapRefusal at its
// effective size: the larger of its size under the recorded policy base
// and under the published policy, from the one readPolicyBase read
// appFleetSizeAnswerOf already made for ctx's memo (appPolicyReadOf), so a size
// recorded but not yet published counts at once. An app whose policies
// name no fleet size reads nothing more. A read that fails is 503
// copiesUnread.
func (s *Server) copiesOverlapRefusal(ctx context.Context, acct *Account, app, fleet string, v fleetView, n int, live []provision.Record, published *apppolicy.Policy, raising bool) *doorRefusal {
	if !raising || n <= 1 {
		return nil
	}
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	a := s.appPolicyReadOf(ctx, acct, app)
	if a.ref != nil {
		return unread
	}
	if !a.ok {
		return nil
	}
	byLabel := make(map[string]fleetBoxView, len(v.Boxes))
	for _, b := range v.Boxes {
		byLabel[b.Label] = b
	}
	for _, rec := range live {
		size, ok := overlapEffectiveSize(rec, &a.base, a.bucket)
		if !ok || !cgroup.FleetSize(size.Name) {
			continue
		}
		candidates, err := replicaCandidates(rec, v, n, published.SizeFor(rec.Host, rec.CreatedAt))
		if err != nil {
			return unread
		}
		var boxes []sizeBox
		for _, c := range candidates {
			if b, found := byLabel[c.Label]; c.Eligible && found {
				boxes = append(boxes, b.sizeBox(fleet))
			}
		}
		if ref := fleetOverlapRefusal(boxes, size, n, fleetOverlapCopiesMsg); ref != nil {
			return ref
		}
	}
	return nil
}

// copiesPublishedPolicy is the published policy copiesSizeRefusal sizes
// each instance at (replicaCandidates), taken from the one readPolicyBase
// read behind ctx's policy memo (appPolicyReadOf) that the overlap rule
// judges too, so both see one revision and the door reads the object once.
// Its bytes are judged as apppolicy.Get judges them: an absent object is
// nil (the defaults); one that does not verify for ReleasePub, or has
// expired, is 503 copiesUnread, as is a read that fails.
func (s *Server) copiesPublishedPolicy(ctx context.Context, acct *Account, app string) (*apppolicy.Policy, *doorRefusal) {
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	a := s.appPolicyReadOf(ctx, acct, app)
	if a.ref != nil {
		return nil, unread
	}
	if a.wire == nil {
		return nil, nil
	}
	p, err := apppolicy.VerifyKey(s.cfg.ReleasePub, a.wire, time.Now(), acct.Sqid, app)
	if err != nil {
		s.policyLogf("console: copies %s/%s: published policy: %v", acct.Sqid, app, err)
		return nil, unread
	}
	return &p, nil
}

// appPolicyReadOf is app's appFleetSizeAnswerOf answer with the recorded and
// published policies it was judged from (appFleetSizeAnswerOf), from ctx's
// policy memo (added when ctx has none): one readPolicyBase per memo. No
// overlap door's memo is seeded (withAppPolicyPublished is the replica
// worker's), so an answer that names a fleet size without its policies
// is never judged here: it refuses as an unread policy (fail closed).
func (s *Server) appPolicyReadOf(ctx context.Context, acct *Account, app string) appFleetSizeAnswer {
	a := s.appFleetSizeAnswerOf(withAppPolicyMemo(ctx), acct, app)
	if a.ref == nil && a.ok && !a.read {
		a.ref = &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	}
	return a
}

// sizeBoxRead is one sizeBoxes read, as it returned: the snapshot the
// placement door's overlap rule and appTargetRefusal share.
type sizeBoxRead struct {
	boxes               []sizeBox
	complete, fleetOnly bool
	err                 error
}

// fleetSizeBoxRead is sizeBoxes for an app with no records placed on
// fleet: every active roster row of it.
func (s *Server) fleetSizeBoxRead(ctx context.Context, acct *Account, fleet string) *sizeBoxRead {
	var r sizeBoxRead
	r.boxes, r.complete, r.fleetOnly, r.err = s.sizeBoxes(ctx, acct, nil, nil, fleet)
	return &r
}

// placementTargetRefusal is placementTargetCheck's refusal alone.
func (s *Server) placementTargetRefusal(ctx context.Context, acct *Account, app, region string, recs []provision.Record) *doorRefusal {
	ref, _ := s.placementTargetCheck(ctx, acct, app, region, recs)
	return ref
}

// placementTargetCheck is app placement's destination door (fleets.go),
// with recs the app's records as the door read them: the overlap rule
// (appTargetOverlapRefusal) first, then appTargetRefusal over the same
// sizeBoxes snapshot when the overlap rule read one. One policy read
// (ctx's memo) serves both. pending is the ID of the pending OpPlacing
// operation the overlap rule passed only for (a retry), "" when it passed
// on its own: the caller must resume exactly that operation.
func (s *Server) placementTargetCheck(ctx context.Context, acct *Account, app, region string, recs []provision.Record) (ref *doorRefusal, pending string) {
	ctx = withAppPolicyMemo(ctx)
	ref, snap, pending := s.appTargetOverlapRefusal(ctx, acct, app, region, recs)
	if ref != nil {
		return ref, ""
	}
	if ref := s.appTargetRefusalOver(ctx, acct, app, region, snap); ref != nil {
		return ref, ""
	}
	return nil, pending
}

// appTargetOverlapRefusal is the placement door's overlap rule (PS-2-C16)
// for app moving to region, recs its records. It passes, reading no boxes,
// when region is not a fleet; when no live record of recs (or the
// default) has an effective fleet size (overlapEffectiveSize, from the
// one appPolicyReadOf read); when region is the app's current placement;
// or when the app's copies are 1. Otherwise region's boxes (sizeBoxes,
// every active roster row, draining ones included) must pass
// fleetOverlapRefusal at the largest effective size, unless region is
// the target of the app's pending OpPlacing operation (placingPendingTo,
// asked only for a move the rule refuses or a copies read that fails), so
// a retry can finish: that operation's ID is returned as pending, and the
// door must resume it and nothing else (final review finding 1). The box
// read is returned for appTargetRefusal. A box
// read that fails or is incomplete, and a placement, copies (not a
// retry's) or pending-operation read that fails, is 503 sizeUnreadMsg; a
// policy read that fails is appFleetSizeAnswerOf's refusal.
func (s *Server) appTargetOverlapRefusal(ctx context.Context, acct *Account, app, region string, recs []provision.Record) (*doorRefusal, *sizeBoxRead, string) {
	fleet, placed := registry.FleetPlacement(region)
	if !placed {
		return nil, nil, ""
	}
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	a := s.appPolicyReadOf(ctx, acct, app)
	if a.ref != nil {
		return a.ref, nil, ""
	}
	if !a.ok {
		return nil, nil, ""
	}
	var size cgroup.Size
	sized := false
	for _, rec := range overlapLive(recs) {
		if sz, ok := overlapEffectiveSize(rec, &a.base, a.bucket); ok && cgroup.FleetSize(sz.Name) && (!sized || sz.Limit.MemoryMax > size.Limit.MemoryMax) {
			size, sized = sz, true
		}
	}
	if !sized {
		return nil, nil, ""
	}
	current, err := s.sizeAppPlacement(acct, app)
	if err != nil {
		s.policyLogf("console: place %s/%s: overlap: placement: %v", acct.Sqid, app, err)
		return unread, nil, ""
	}
	if current == region {
		return nil, nil, ""
	}
	copies, err := s.appCopiesOf(ctx, acct, app)
	if err != nil {
		s.policyLogf("console: place %s/%s: overlap: copies: %v", acct.Sqid, app, err)
		ref, pending := s.overlapUnlessPending(ctx, acct, app, region, unread)
		return ref, nil, pending
	}
	if copies <= 1 {
		return nil, nil, ""
	}
	snap := s.fleetSizeBoxRead(ctx, acct, fleet)
	if snap.err != nil || !snap.complete {
		s.policyLogf("console: place %s/%s: overlap: boxes of %s (complete %t): %v", acct.Sqid, app, fleet, snap.complete, snap.err)
		return unread, nil, ""
	}
	ref := fleetOverlapRefusal(snap.boxes, size, copies, fleetOverlapPolicyMsg)
	if ref == nil {
		return nil, snap, ""
	}
	ref, pending := s.overlapUnlessPending(ctx, acct, app, region, ref)
	return ref, snap, pending
}

// overlapUnlessPending is ref, a refusal the placement door's overlap rule
// is about to give (a move it refuses, or a copies read that failed),
// unless region is the target of the app's pending OpPlacing operation:
// a retry, which passes so it can finish, bound to that operation's ID
// (pending). Only such a refusal asks, so a
// move the rule admits never needs the lookup; a lookup that fails is
// 503 sizeUnreadMsg, never the resize advice.
func (s *Server) overlapUnlessPending(ctx context.Context, acct *Account, app, region string, ref *doorRefusal) (*doorRefusal, string) {
	switch pending, err := s.placingPendingTo(ctx, acct, app, region); {
	case err != nil:
		s.policyLogf("console: place %s/%s: overlap: pending placement: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}, ""
	case pending != "":
		return nil, pending
	}
	return ref, ""
}

// placingPendingTo is the ID of app's pending OpPlacing operation to
// target (hostops.ReadAdmission) on a host-claim console, "" for none: a
// placement retried while it runs. A console without host claims, an app
// with no claim incarnation and an absent admission are not pending; any
// other read that fails is the error.
func (s *Server) placingPendingTo(ctx context.Context, acct *Account, app, target string) (string, error) {
	if !s.cfg.HostClaim {
		return "", nil
	}
	appID, err := s.store.ClaimAppID(acct.ID, app)
	if errors.Is(err, hostops.ErrIdentity) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	a, err := hostops.ReadAdmission(ctx, s.cfg.Releases, acct.Sqid, app, appID)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if op := a.Value.Op; op != nil && op.Kind == hostops.OpPlacing && op.Intent["target"] == target {
		return op.ID, nil
	}
	return "", nil
}

// fleetOverlapPutWarnings is the policy PUT's PS-2-C18 warnings for p, the
// policy it just published: fleetOverlapWarnings on a short context of
// its own, detached from the request, so the warnings never use up the
// write's deadline and never fail it.
func (s *Server) fleetOverlapPutWarnings(ctx context.Context, acct *Account, app string, p apppolicy.Policy) []string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fleetOverlapWarnBudget)
	defer cancel()
	return s.fleetOverlapWarnings(ctx, acct, app, p)
}

// fleetOverlapWarnings is the policy door's report (PS-2-C18) of app's
// instances already over the overlap limit under p: information, never a
// gate. A policy that names no fleet size reads nothing; otherwise the
// app's copies, all its records (placeRecords, deadline-bounded) and the
// boxes of the fleets they are placed on (sizeBoxes) are read, and any
// read that fails or times out gives no warning, only a log line.
func (s *Server) fleetOverlapWarnings(ctx context.Context, acct *Account, app string, p apppolicy.Policy) []string {
	if _, ok := appFleetSize(p); !ok {
		return nil
	}
	copies, err := s.appCopiesOf(ctx, acct, app)
	if err != nil {
		s.policyLogf("console: overlap warnings %s/%s: copies: %v", acct.Sqid, app, err)
		return nil
	}
	if copies <= 1 {
		return nil
	}
	// The whole app, as the place door reads it (placeRecords: no cap,
	// within instanceStoreTimeout), so an app past instanceListMax keys is
	// still reported (final review finding 3).
	recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
	if err != nil {
		s.policyLogf("console: overlap warnings %s/%s: records: %v", acct.Sqid, app, err)
		return nil
	}
	var placed []provision.Record
	for _, rec := range recs {
		if _, ok := registry.FleetPlacement(rec.Region); ok && !rec.Retired {
			placed = append(placed, rec)
		}
	}
	if len(placed) == 0 {
		return nil
	}
	// An incomplete read could hide the smallest serving box and name a
	// larger one, so it warns about nothing.
	boxes, complete, _, err := s.sizeBoxes(ctx, acct, placed, nil, "")
	if err != nil || !complete {
		s.policyLogf("console: overlap warnings %s/%s: boxes (complete %t): %v", acct.Sqid, app, complete, err)
		return nil
	}
	return fleetOverlapWarningLines(boxes, placed, p, copies, time.Now())
}

// fleetOverlapWarningLines is PS-2-C18 over one read: at copies above 1,
// one line per live record placed on a fleet whose effective size under p
// (a stale override is not one) is a fleet size that fails
// fleetSizeOverlapFits on a box serving it now, naming the smallest such
// box (ties by label) and the largest size it holds. The serving boxes are
// replicaServingBoxes's, over the fleet as the read saw it (overlapView):
// the record's label before any assignment, else the assignment's members
// that are fresh as of now and not draining. An unlabelled, unassigned
// record has none yet and gets no line. A box with no total is not named.
// A box that holds no size at copies above 1 is not named either and the
// next failing box is (controller ruling): PS-2-C18 must recommend a size,
// and a box that cannot hold even one copy is PS-2-C01's and PS-2-C14's.
func fleetOverlapWarningLines(boxes []sizeBox, recs []provision.Record, p apppolicy.Policy, copies int, now time.Time) []string {
	if copies <= 1 {
		return nil
	}
	var out []string
	for _, rec := range recs {
		fleet, placed := registry.FleetPlacement(rec.Region)
		if rec.Retired || !placed {
			continue
		}
		size, ok := cgroup.SizeByName(replicaSizeName(p.SizeFor(rec.Host, rec.CreatedAt)))
		if !ok || !cgroup.FleetSize(size.Name) {
			continue
		}
		serving := replicaServingBoxes(rec, overlapView(boxes, fleet, now))
		var named *sizeBox
		var largest cgroup.Size
		for i := range boxes {
			b := &boxes[i]
			if b.fleet != fleet || b.TotalMiB <= 0 || !slices.Contains(serving, b.Box) || fleetSizeOverlapFits(b.TotalMiB, size) {
				continue
			}
			fit, any := largestOverlapSize(b.TotalMiB)
			if !any {
				continue
			}
			if named == nil || b.TotalMiB < named.TotalMiB || (b.TotalMiB == named.TotalMiB && b.Box < named.Box) {
				named, largest = b, fit
			}
		}
		if named != nil {
			out = append(out, fmt.Sprintf(fleetOverlapWarnMsg, rec.Host, copies, size.Name, named.Box, largest.Name))
		}
	}
	return out
}

// overlapView is fleet's boxes of one sizeBoxes read as the fleetView
// replicaServingBoxes judges: each box's label, whether its status report
// is fresh as of now (joinBeats's rule) and whether its roster row is
// draining. It reads nothing.
func overlapView(boxes []sizeBox, fleet string, now time.Time) fleetView {
	var v fleetView
	for _, b := range boxes {
		if b.fleet != fleet {
			continue
		}
		fresh := b.report != nil && !status.BoxStale(*b.report, now, status.SnapshotPeriod)
		v.Boxes = append(v.Boxes, fleetBoxView{Label: b.Box, Fresh: fresh, Draining: b.draining})
	}
	return v
}
