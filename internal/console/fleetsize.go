// Fleet sizes at the console's doors (#892 S2, plan 2026-11-22 Task 2,
// rulings P7 and P8).
//
// The sizes after xlarge (cgroup.FleetSize: 4g to 192g) run only on boxes
// of a fleet the account owns, up to each box's budget
// (cgroup.FleetMemoryBudget: its memory less max(1 GiB, an eighth)). Every
// door that can put a size on a box, or put an instance of an app on a box,
// asks the one fit predicate here, sizeFits, so no two of them disagree:
//
//   - the policy door (policySizeCheck), through fleetSizeRefusal, over every
//     possible destination of every instance of the app;
//   - app placement, create, replica placement, the copies door, and the
//     relabel worker and the drain, through appDestinationRefusal, which
//     judges a destination against the app's whole policy (appFleetSize),
//     never against the moved instance's own size.
//
// small to xlarge keep the quarter rule (sizeRefusal, R12) everywhere.
package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Door copy (deck 2026-11-11-stateless-replicas-scale-copy.md, section S2).
const (
	// PS-2-C01
	fleetSizeRoomMsg = "%s leaves too little memory on %s. choose a smaller size"
	// PS-2-C02
	fleetSizeSharedMsg = "%s is only for apps on your own fleet. choose xlarge or smaller"
	// PS-2-C03
	fleetSizeWarnMsg = "warning: sizes on %s may now add up to %d MiB, more than the %d MiB it can give. an instance there may run out of memory"
	// PS-2-C14
	fleetSizeMoveMsg = "%s uses size %s, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first"
	// PS-2-C04 (the reworked SR-4-C20)
	fleetSizeFloorMsg = "this size needs a complete memory report and a platform release that supports it on every box the app can run on and in the console. update the boxes and try again"
)

// fleetSizesRollbackAtFloor is RollbackAtFleetSizesFloor, mirroring
// RollbackAtReplicaFloor (#511 R16 and its amendment): no automatic
// rollback can put the box below release.FleetSizesFloor, because its
// prev_release is at the floor or "none", or its last system apply has
// finished (only an unfinished apply restores carlos.prev). An unknown
// prev and a missing apply_finished are neither.
func fleetSizesRollbackAtFloor(m *status.BoxMetrics) bool {
	return m != nil && (m.PrevRelease == "none" || atFleetSizesFloor(m.PrevRelease) || m.ApplyFinished)
}

// fleetSizesBoxAtFloor is a box report's whole floor judgment for a fleet
// size (#892 S2 P3): its release at release.FleetSizesFloor and no
// rollback below it (fleetSizesRollbackAtFloor). No metrics is not.
func fleetSizesBoxAtFloor(m *status.BoxMetrics) bool {
	return m != nil && atFleetSizesFloor(m.Release) && fleetSizesRollbackAtFloor(m)
}

// fleetSizesConsoleAtFloor: this console's own build is a release at
// release.FleetSizesFloor. A build that is not a release is below it.
func (s *Server) fleetSizesConsoleAtFloor() bool {
	return atFleetSizesFloor(s.replicaBuild())
}

// fleetSizesFloorRefusal is PS-2-C04 (409) unless the console and every
// one of boxes, the possible destinations of an app with a fleet size,
// are at release.FleetSizesFloor with a memory report; nil otherwise.
func (s *Server) fleetSizesFloorRefusal(boxes []sizeBox) *doorRefusal {
	refuse := &doorRefusal{Status: http.StatusConflict, Msg: fleetSizeFloorMsg}
	if !s.fleetSizesConsoleAtFloor() {
		return refuse
	}
	for _, b := range boxes {
		if !b.atFleetFloor || b.TotalMiB <= 0 {
			return refuse
		}
	}
	return nil
}

// fleetSizesChannelBarrier is the FleetSizesFloor barrier over boxes, the
// possible destinations of an app with a fleet size (#892 S2 P3, R11): the
// system channel each box's heartbeat follows (stable when it names none),
// one router pointer GET per channel, in key order. A pointer below the
// floor, or one that does not parse, is PS-2-C04 (409). A box with no
// report, or a pointer that cannot be read or verified, is sizeUnreadMsg
// (503). A followed channel with no pointer passes; a channel no box
// follows is never read. The caller holds replicaFloorMu (lockFleetSizes)
// through its write, so a publication judged after it sees the size.
func (s *Server) fleetSizesChannelBarrier(ctx context.Context, boxes []sizeBox) *doorRefusal {
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	if s.cfg.Releases == nil {
		return unread
	}
	followed := map[string]bool{}
	for _, b := range boxes {
		if b.report == nil || b.report.Metrics == nil {
			s.policyLogf("console: fleet sizes barrier: box %s has not reported its system channel", b.Box)
			return unread
		}
		ch := b.report.Metrics.SystemChannel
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
	for _, ch := range channels {
		p, _, err := release.GetSystemPointer(ctx, s.cfg.Releases, s.cfg.ReleasePub, release.SystemComponentRouter, ch)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			s.policyLogf("console: fleet sizes barrier: system pointer %s: %v", ch, err)
			return unread
		}
		if !atFleetSizesFloor(p.Current.Version) {
			return &doorRefusal{Status: http.StatusConflict, Msg: fleetSizeFloorMsg}
		}
	}
	return nil
}

// fleetSizesPolicyBarrier is replicaPolicyBarrier at FleetSizesFloor:
// fleetSizesChannelBarrier over every possible destination of every record
// of the app (sizeBoxes over all its records, or the fleet it is placed on
// when it has none), the set the policy door's size check judged. A read
// that is not whole is sizeUnreadMsg (503).
func (s *Server) fleetSizesPolicyBarrier(ctx context.Context, acct *Account, app string) *doorRefusal {
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	recs, ok := s.policySizeRecords(ctx, acct, app, "")
	if !ok {
		return unread
	}
	appFleet := ""
	if len(recs) == 0 {
		placement, err := s.sizeAppPlacement(acct, app)
		if err != nil {
			s.policyLogf("console: fleet sizes barrier %s/%s: placement: %v", acct.Sqid, app, err)
			return unread
		}
		appFleet, _ = registry.FleetPlacement(placement)
	}
	boxes, complete, _, err := s.sizeBoxes(ctx, acct, recs, nil, appFleet)
	if err != nil || !complete {
		s.policyLogf("console: fleet sizes barrier %s/%s: boxes (complete %t): %v", acct.Sqid, app, complete, err)
		return unread
	}
	return s.fleetSizesChannelBarrier(ctx, boxes)
}

// copiesFleetSizesBarrier is the copies door's FleetSizesFloor barrier,
// under the replicaFloorMu it already holds: for an app with a fleet size,
// replicaPolicyBarrier at FleetSizesFloor, an unread answer given as the
// door's own copiesUnread. An app with no fleet size passes.
func (s *Server) copiesFleetSizesBarrier(ctx context.Context, acct *Account, app string) *doorRefusal {
	_, ok, ref := s.appFleetSizeOf(withAppPolicyMemo(ctx), acct, app)
	if ref != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	}
	if !ok {
		return nil
	}
	if ref := s.replicaPolicyBarrier(ctx, acct, app, release.FleetSizesFloor); ref != nil {
		if ref.Status == http.StatusServiceUnavailable {
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
		}
		return ref
	}
	return nil
}

// appTargetFloorBarrier is placement's FleetSizesFloor barrier (#892 S2,
// coordinator ruling on Task 3): for an app with a fleet size moving to
// fleet region, fleetSizesChannelBarrier over that fleet's active boxes,
// so a channel already below the floor that they follow refuses the move.
// Anything else passes (appTargetRefusal judges it). The caller holds
// replicaFloorMu (lockFleetSizes) through its record walk.
func (s *Server) appTargetFloorBarrier(ctx context.Context, acct *Account, app, region string) *doorRefusal {
	_, ok, ref := s.appFleetSizeOf(withAppPolicyMemo(ctx), acct, app)
	if ref != nil {
		return ref
	}
	fleet, placed := registry.FleetPlacement(region)
	if !ok || !placed {
		return nil
	}
	boxes, complete, _, err := s.sizeBoxes(ctx, acct, nil, nil, fleet)
	if err != nil || !complete {
		s.policyLogf("console: fleet sizes barrier %s/%s: boxes of %s (complete %t): %v", acct.Sqid, app, fleet, complete, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	}
	return s.fleetSizesChannelBarrier(ctx, boxes)
}

// appFleetSizeStrict is the downgrade inventory's read of one app's policy
// (#892 S2, review round 1): whether the published object or the recorded
// one names a fleet size, stale overrides included. Unlike readPolicyBase,
// which lets the policy door build on an empty base over an object it
// cannot verify (the operator's repair path), any object that cannot be
// read or verified (apppolicy.ErrUnverifiable, ErrExpired, a failed GET)
// is an error, and so is a recorded row that does not open: the judge
// refuses rather than count the app as having none. An absent object is a
// purge or a write that never landed, which no box reads, so it names
// none and the recorded row is not consulted, as the door builds empty
// on it.
func (s *Server) appFleetSizeStrict(ctx context.Context, acct *Account, app string) (bool, error) {
	pub := s.policyPub()
	b, _, _, err := apppolicy.GetForUpdate(ctx, s.cfg.Releases, pub, acct.Sqid, app)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, ok := appFleetSize(*b); ok {
		return true, nil
	}
	row, err := s.store.AppPolicyRecordContext(ctx, acct.ID, app)
	if err != nil {
		return false, err
	}
	if row.Revision == 0 {
		return false, nil
	}
	p, err := apppolicy.OpenKey(pub, row.Wire, acct.Sqid, app)
	if err != nil {
		return false, fmt.Errorf("recorded policy: %w", err)
	}
	_, ok := appFleetSize(p)
	return ok, nil
}

// fleetSizeAppsInUse is every app whose policy names a fleet size
// (appFleetSizeStrict: the published and the recorded policy, stale
// overrides included, read strictly), with the fleets that can host it, for replicaFloorJudge. The
// inventory is every policy of every fleet-owning account, from the bucket
// listing and the console's own records, so neither alone can hide one. An
// app's fleets are those its live records are placed on and the one it is
// placed on; with none, every fleet of its account. Any read that fails
// refuses. ctx should carry no write memo (withoutReqMemo).
func (s *Server) fleetSizeAppsInUse(ctx context.Context, fleets []registry.Fleet) ([]replicaInUse, error) {
	if s.cfg.Releases == nil || s.store == nil {
		return nil, nil
	}
	accountFleets := map[string][]string{}
	for _, f := range fleets {
		if f.Account != "" {
			accountFleets[f.Account] = append(accountFleets[f.Account], f.Name)
		}
	}
	candidates := map[[2]string]bool{}
	for acct := range accountFleets {
		prefix := apppolicy.Prefix + acct + "/"
		keys, err := s.cfg.Releases.List(ctx, prefix)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			app, ok := strings.CutSuffix(strings.TrimPrefix(key, prefix), ".json")
			if ok && app != "" && !strings.Contains(app, "/") {
				candidates[[2]string{acct, app}] = true
			}
		}
	}
	rows, err := s.store.AppPolicyRowsContext(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if _, ok := accountFleets[row.Sqid]; ok {
			candidates[[2]string{row.Sqid, row.App}] = true
		}
	}
	keys := make([][2]string, 0, len(candidates))
	for k := range candidates {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	var out []replicaInUse
	for _, k := range keys {
		sqid, app := k[0], k[1]
		acct, err := s.store.AccountBySqid(sqid)
		if err != nil {
			return nil, err
		}
		if acct == nil {
			return nil, fmt.Errorf("account %s not found", sqid)
		}
		sized, err := s.appFleetSizeStrict(ctx, acct, app)
		if err != nil {
			return nil, fmt.Errorf("policy of %s/%s: %w", sqid, app, err)
		}
		if !sized {
			continue
		}
		recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), sqid, app)
		if err != nil {
			return nil, err
		}
		placed := map[string]bool{}
		for _, rec := range recs {
			if rec.Retired {
				continue
			}
			if fleet, ok := registry.FleetPlacement(rec.Region); ok {
				placed[fleet] = true
			}
		}
		if placement, err := s.sizeAppPlacement(acct, app); err != nil {
			return nil, err
		} else if fleet, ok := registry.FleetPlacement(placement); ok {
			placed[fleet] = true
		}
		use := replicaInUse{acct: sqid, app: app}
		for fleet := range placed {
			use.fleets = append(use.fleets, fleet)
		}
		if len(use.fleets) == 0 {
			use.fleets = append(use.fleets, accountFleets[sqid]...)
		}
		sort.Strings(use.fleets)
		out = append(out, use)
	}
	return out, nil
}

// sizeFits is the one fit predicate: whether a box of totalMiB (0 is
// unknown) can hold size. A fleet size needs a known total whose fleet
// budget is at least the size. small to xlarge keep the quarter rule; with
// an unknown total only small and standard fit.
func sizeFits(totalMiB int64, size cgroup.Size) bool {
	if cgroup.FleetSize(size.Name) {
		return totalMiB > 0 && size.Limit.MemoryMax <= cgroup.FleetMemoryBudget(totalMiB<<20)
	}
	if totalMiB <= 0 {
		return !sizeAboveStandard(size)
	}
	return size.Limit.MemoryMax>>20 <= totalMiB/4
}

// fleetSizeRefusal is the policy door's rule for a fleet size over one
// read of every box the app's instances can be placed on (sizeBoxes),
// sorted by label; nil when the size is allowed. fleetOnly is sizeBoxes's:
// every instance, or the app with none, is placed on a fleet the account
// owns. A size refused anywhere else (a platform box, a mixed placement, a
// route the platform does not run) is PS-2-C02. Then, as for sizes above
// standard: an incomplete read is 503 and a box with no total is 409. Last,
// the smallest box must hold the size (sizeFits), else PS-2-C01 names it.
func fleetSizeRefusal(boxes []sizeBox, complete, fleetOnly bool, size cgroup.Size) *doorRefusal {
	if !fleetOnly {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fleetSizeSharedMsg, size.Name)}
	}
	// No possible destination (a fleet with no active box) is unknown, not
	// room: it fails closed like an incomplete read (controller ruling,
	// review round 1).
	if !complete || len(boxes) == 0 {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	}
	for _, b := range boxes {
		if b.fleet == "" {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fleetSizeSharedMsg, size.Name)}
		}
	}
	for _, b := range boxes {
		if b.TotalMiB == 0 {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(sizeNoTotalMsg, b.Box)}
		}
	}
	var smallest *sizeBox
	for i := range boxes {
		if b := &boxes[i]; smallest == nil || b.TotalMiB < smallest.TotalMiB {
			smallest = b
		}
	}
	if smallest != nil && !sizeFits(smallest.TotalMiB, size) {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fleetSizeRoomMsg, size.Name, smallest.Box)}
	}
	return nil
}

// appFleetSize is the largest fleet size p names, in its default or in any
// override, a stale one (an instance gone or recreated) included: every box
// reading the policy validates every override (Global Constraints). ok is
// false when p names no fleet size.
func appFleetSize(p apppolicy.Policy) (cgroup.Size, bool) {
	var best cgroup.Size
	ok := false
	consider := func(name string) {
		if !cgroup.FleetSize(name) {
			return
		}
		if sz, found := cgroup.SizeByName(name); found && (!ok || sz.Limit.MemoryMax > best.Limit.MemoryMax) {
			best, ok = sz, true
		}
	}
	consider(p.DefaultSize)
	for _, o := range p.Sizes {
		consider(o.Size)
	}
	return best, ok
}

// appPolicyMemoKey holds a per-pass memo of appFleetSizeOf's answers, so a
// door or worker judging many boxes reads each app's policy once.
type appPolicyMemoKey struct{}

type appPolicyMemo struct {
	mu      sync.Mutex
	answers map[string]appFleetSizeAnswer
}

type appFleetSizeAnswer struct {
	size cgroup.Size
	ok   bool
	ref  *doorRefusal
	// read: base, bucket and wire are the readPolicyBase read the answer
	// came from (the copies door sizes each instance on them, #892); false
	// for an answer seeded without them. wire is the object's bytes as
	// stored (nil when it is absent).
	read   bool
	base   apppolicy.Policy
	bucket *apppolicy.Policy
	wire   []byte
}

// withAppPolicyMemo is ctx with a policy memo, or ctx itself when it
// already has one.
func withAppPolicyMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(appPolicyMemoKey{}).(*appPolicyMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, appPolicyMemoKey{}, &appPolicyMemo{answers: map[string]appFleetSizeAnswer{}})
}

// appFleetSizeOf is the one conservative requirement every destination
// gate asks (#892 S2 P7, review round 1): the larger of appFleetSize of the
// policy the door builds on (the recorded one, which a write not yet
// published leaves ahead of the bucket) and of the policy the boxes read
// (the bucket's object), both from the one readPolicyBase read the policy
// GET makes (nothing recorded, no holding marked). So a pending increase
// is enforced at once, and a decrease unlocks moves only once it is
// published. Never from provision.Record, which carries no size, and never
// from fleetView.ReplicaSizes, which skips unassigned records. A policy
// that cannot be read refuses (fail closed): 503 policyReadFailedMsg.
func (s *Server) appFleetSizeOf(ctx context.Context, acct *Account, app string) (cgroup.Size, bool, *doorRefusal) {
	a := s.appFleetSizeAnswerOf(ctx, acct, app)
	return a.size, a.ok, a.ref
}

// appFleetSizeAnswerOf is appFleetSizeOf's whole answer, with the recorded
// and published policies it was judged from (read is false for an answer
// seeded without them, withAppPolicyPublished): ctx's memo's, else one
// readPolicyBase read, memoized when ctx carries a memo.
func (s *Server) appFleetSizeAnswerOf(ctx context.Context, acct *Account, app string) appFleetSizeAnswer {
	key := acct.Sqid + "/" + app
	memo, _ := ctx.Value(appPolicyMemoKey{}).(*appPolicyMemo)
	if memo != nil {
		memo.mu.Lock()
		a, hit := memo.answers[key]
		memo.mu.Unlock()
		if hit {
			return a
		}
	}
	var a appFleetSizeAnswer
	r, err := s.readPolicyBase(ctx, acct, app, s.policyReadHolding(), false)
	if err != nil {
		s.policyLogf("console: fleet size %s/%s: policy: %v", acct.Sqid, app, err)
		a.ref = &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	} else {
		a.read, a.base, a.bucket, a.wire = true, r.base, r.bucket, r.wire
		a.size, a.ok = appFleetSize(r.base)
		if r.bucket != nil {
			if pub, ok := appFleetSize(*r.bucket); ok && (!a.ok || pub.Limit.MemoryMax > a.size.Limit.MemoryMax) {
				a.size, a.ok = pub, true
			}
		}
	}
	if memo != nil {
		memo.mu.Lock()
		memo.answers[key] = a
		memo.mu.Unlock()
	}
	return a
}

// seedAppFleetSize puts a into ctx's memo (which ctx must carry, see
// withAppPolicyMemo) as app's appFleetSizeOf answer, so the gates that
// follow read nothing more.
func seedAppFleetSize(ctx context.Context, acct *Account, app string, a appFleetSizeAnswer) {
	memo, _ := ctx.Value(appPolicyMemoKey{}).(*appPolicyMemo)
	if memo == nil {
		return
	}
	memo.mu.Lock()
	memo.answers[acct.Sqid+"/"+app] = a
	memo.mu.Unlock()
}

// recordedPolicy is the app's recorded policy as a gate sees it, from the
// console's own row (a database read, no store request).
type recordedPolicy struct {
	size cgroup.Size
	ok   bool   // the recorded policy names a fleet size
	rev  uint64 // 0: no row
}

// recordedFleetSize is appFleetSize of app's recorded policy row. A row
// that does not open is an error. Unlike readPolicyBase it keeps a
// predecessor's row under claims, which only makes a gate refuse more.
func (s *Server) recordedFleetSize(ctx context.Context, acct *Account, app string) (recordedPolicy, error) {
	row, err := s.store.AppPolicyRecordContext(ctx, acct.ID, app)
	if err != nil || row.Revision == 0 {
		return recordedPolicy{}, err
	}
	r := recordedPolicy{rev: row.Revision}
	p, err := apppolicy.OpenKey(s.policyPub(), row.Wire, acct.Sqid, app)
	if err != nil {
		return r, fmt.Errorf("recorded policy: %w", err)
	}
	r.size, r.ok = appFleetSize(p)
	return r, nil
}

// withAppPolicyPublished is withAppPolicyMemo holding app's appFleetSizeOf
// answer judged from published, the bucket's policy as the caller has just
// read it (nil: the object is absent), beside the recorded row (a database
// read), so a worker that already read the policy for its own use (replica
// placement) makes no second store request. It mirrors readPolicyBase: an
// absent object is no fleet size whatever is recorded, and a recorded row
// below the bucket's revision is not the base (the bucket's is adopted);
// otherwise the larger of the two, so a pending increase is enforced at
// once and a pending decrease only once published.
func (s *Server) withAppPolicyPublished(ctx context.Context, acct *Account, app string, published *apppolicy.Policy) context.Context {
	ctx = withAppPolicyMemo(ctx)
	var a appFleetSizeAnswer
	r, err := s.recordedFleetSize(ctx, acct, app)
	switch {
	case err != nil:
		s.policyLogf("console: fleet size %s/%s: policy: %v", acct.Sqid, app, err)
		a.ref = &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}
	case published == nil:
	default:
		if r.ok && r.rev >= published.Revision {
			a.size, a.ok = r.size, true
		}
		if pub, pok := appFleetSize(*published); pok && (!a.ok || pub.Limit.MemoryMax > a.size.Limit.MemoryMax) {
			a.size, a.ok = pub, true
		}
	}
	seedAppFleetSize(ctx, acct, app, a)
	return ctx
}

// appDestinationRefusal is the one destination gate (P7): whether any
// instance of app may be put on dest, judged against the app's whole policy
// (appFleetSizeOf), whichever instance is moving and whatever its own size.
// dest.fleet is "" for a platform box and otherwise a fleet acct owns. An
// app whose policy names no fleet size passes exactly as before. One that
// does needs dest to be an owned fleet's box with room for its largest
// fleet size (sizeFits), else PS-2-C14.
func (s *Server) appDestinationRefusal(ctx context.Context, acct *Account, app string, dest sizeBox) *doorRefusal {
	size, ok, ref := s.appFleetSizeOf(ctx, acct, app)
	if ref != nil {
		return ref
	}
	if !ok {
		return nil
	}
	move := &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fleetSizeMoveMsg, app, size.Name)}
	if dest.fleet == "" {
		return move
	}
	// The FleetSizesFloor condition (#892 S2 P3), on dest and on the
	// console, so every caller asks it: PS-2-C04.
	if !s.fleetSizesConsoleAtFloor() || !dest.atFleetFloor {
		return &doorRefusal{Status: http.StatusConflict, Msg: fleetSizeFloorMsg}
	}
	if !sizeFits(dest.TotalMiB, size) {
		return move
	}
	return nil
}

// appTargetRefusal is appDestinationRefusal for every box an instance of
// app placed at region can run on: a platform region is one platform
// destination; a fleet is each active roster row of it (sizeBoxes, spare
// rows included), and an incomplete read, a fleet with no active box or a
// fleet acct does not own is refused. App placement and create ask it. An app with no fleet size reads
// nothing more than its policy.
func (s *Server) appTargetRefusal(ctx context.Context, acct *Account, app, region string) *doorRefusal {
	return s.appTargetRefusalOver(ctx, acct, app, region, nil)
}

// appTargetRefusalOver is appTargetRefusal over snap, the fleet's sizeBoxes
// read the caller already made (the placement door's overlap check, #892),
// so both judge one snapshot; nil reads it here.
func (s *Server) appTargetRefusalOver(ctx context.Context, acct *Account, app, region string, snap *sizeBoxRead) *doorRefusal {
	ctx = withAppPolicyMemo(ctx)
	size, ok, ref := s.appFleetSizeOf(ctx, acct, app)
	if ref != nil {
		return ref
	}
	if !ok {
		return nil
	}
	fleet, placed := registry.FleetPlacement(region)
	if !placed {
		return s.appDestinationRefusal(ctx, acct, app, sizeBox{Box: region})
	}
	if snap == nil {
		snap = s.fleetSizeBoxRead(ctx, acct, fleet)
	}
	boxes, complete, fleetOnly, err := snap.boxes, snap.complete, snap.fleetOnly, snap.err
	if err != nil || !complete || !fleetOnly || len(boxes) == 0 {
		if err != nil {
			s.policyLogf("console: fleet size %s/%s: boxes of %s: %v", acct.Sqid, app, fleet, err)
		}
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fleetSizeMoveMsg, app, size.Name)}
	}
	for _, b := range boxes {
		if ref := s.appDestinationRefusal(ctx, acct, app, b); ref != nil {
			return ref
		}
	}
	return nil
}

// sizeBox is the box as appDestinationRefusal judges it, on fleet.
func (b fleetBoxView) sizeBox(fleet string) sizeBox {
	return sizeBox{Box: b.Label, TotalMiB: b.TotalMiB, fleet: fleet, atFleetFloor: b.AtFleetSizesFloor && b.RollbackAtFleetSizesFloor}
}

// appDestinationsRefused is the labels of boxes, active boxes of fleet,
// that appDestinationRefusal refuses for app; nil when it refuses none.
// fleet is one acct owns: the copies door and replica placement check that
// first, and the relabel worker and the drain act on records already
// placed on it. Each app's policy is read once per ctx memo.
func (s *Server) appDestinationsRefused(ctx context.Context, acct *Account, app, fleet string, boxes []fleetBoxView) map[string]bool {
	ctx = withAppPolicyMemo(ctx)
	var out map[string]bool
	for _, b := range boxes {
		if s.appDestinationRefusal(ctx, acct, app, b.sizeBox(fleet)) != nil {
			if out == nil {
				out = map[string]bool{}
			}
			out[b.Label] = true
		}
	}
	return out
}

// recordDestinationsRefused is appDestinationsRefused for rec's app, for
// the relabel worker and the drain, which hold no account: an account
// that cannot be read refuses every box, so the record takes the
// no-destination path rather than move unchecked.
func (s *Server) recordDestinationsRefused(ctx context.Context, rec provision.Record, fleet string, boxes []fleetBoxView) map[string]bool {
	acct, err := s.store.AccountBySqid(rec.Account)
	if err != nil || acct == nil {
		s.policyLogf("console: fleet size %s/%s: account: %v", rec.Account, rec.App, err)
		all := make(map[string]bool, len(boxes))
		for _, b := range boxes {
			all[b.Label] = true
		}
		return all
	}
	return s.appDestinationsRefused(ctx, acct, rec.App, fleet, boxes)
}

// fleetSizeWarnings is the policy door's P8 warning (PS-2-C03), reply
// information and never a refusal: for each fleet box with a memory total
// and a committed figure in its heartbeat, the figure plus next's size for
// every instance of the app placed on that box, against the box's fleet
// budget. The heartbeat carries only the box's total, so this app's
// current share is counted twice: an upper bound, which may warn early but
// never misses a crossing.
func fleetSizeWarnings(boxes []sizeBox, recs []provision.Record, next apppolicy.Policy) []string {
	var out []string
	for _, b := range boxes {
		if b.fleet == "" || b.TotalMiB <= 0 || b.report == nil || b.report.Metrics == nil || b.report.Metrics.SizeCommittedMiB == nil {
			continue
		}
		projected := *b.report.Metrics.SizeCommittedMiB
		for _, rec := range recs {
			if f, ok := registry.FleetPlacement(rec.Region); !ok || f != b.fleet || !recordOnBox(rec, b.Box) {
				continue
			}
			if sz, ok := cgroup.SizeByName(replicaSizeName(next.SizeFor(rec.Host, rec.CreatedAt))); ok {
				projected += sz.Limit.MemoryMax >> 20
			}
		}
		if budget := cgroup.FleetMemoryBudget(b.TotalMiB<<20) >> 20; projected > budget {
			out = append(out, fmt.Sprintf(fleetSizeWarnMsg, b.Box, projected, budget))
		}
	}
	return out
}

// recordOnBox reports whether rec may run on box, a box of rec's fleet: a
// box of its copy assignment, else its label, else (unlabelled) every box
// of the fleet, as provisioning admits it (provision reconcile).
func recordOnBox(rec provision.Record, box string) bool {
	if rec.ReplicaAssignment != nil {
		return rec.ReplicaAssignment.Contains(box)
	}
	return rec.FleetBox == "" || rec.FleetBox == box
}
