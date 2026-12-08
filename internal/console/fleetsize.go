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
	// processSizeFloorMsg takes release.ProcessSizesFloor.
	processSizeFloorMsg = "process sizes need %s or later in the console, on every box the app can run on, and on the channels those boxes follow. update them and try again" // PZ-12
	// processSizeWarnMsg takes the box, the committed figure and the box's
	// budget, as fleetSizeWarnMsg does.
	processSizeWarnMsg = "warning: during a deploy, web twice and the process sizes on %s may add up to %d MiB, more than the %d MiB it can give. a process there may run out of memory" // PZ-17
	// processSizeMoveMsg takes the worker, the app and the worker's size.
	processSizeMoveMsg = "%s of %s has process size %s, which needs a box of your own fleet with room for it and without host claims or gVisor. choose a fleet whose every box has that, or clear the process size first" // PZ-19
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
// possible destinations of an app with a fleet size (#892 S2 P3, R11):
// fleetFloorChannelBarrier at release.FleetSizesFloor, refusing with
// PS-2-C04.
func (s *Server) fleetSizesChannelBarrier(ctx context.Context, boxes []sizeBox) *doorRefusal {
	return s.fleetFloorChannelBarrier(ctx, boxes, release.FleetSizesFloor, fleetSizeFloorMsg)
}

// fleetFloorChannelBarrier is a release floor's barrier over boxes, the
// possible destinations of an app that needs floor (a fleet size: #892 S2
// P3, R11; a process size: #1743, spec §6.8): the system channel each
// box's heartbeat follows (stable when it names none), one router pointer
// GET per channel, in key order. A pointer below floor, or one that does
// not parse, is refusal (409). A box with no report, or a pointer that
// cannot be read or verified, is sizeUnreadMsg (503). A followed channel
// with no pointer passes; a channel no box follows is never read. The
// caller holds replicaFloorMu (lockFleetSizes) through its write, so a
// publication judged after it sees what it wrote.
func (s *Server) fleetFloorChannelBarrier(ctx context.Context, boxes []sizeBox, floor string, refusal string) *doorRefusal {
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	if s.cfg.Releases == nil {
		return unread
	}
	followed := map[string]bool{}
	for _, b := range boxes {
		if b.report == nil || b.report.Metrics == nil {
			s.policyLogf("console: floor %s barrier: box %s has not reported its system channel", floor, b.Box)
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
			s.policyLogf("console: floor %s barrier: system pointer %s: %v", floor, ch, err)
			return unread
		}
		if !atReleaseFloor(p.Current.Version, floor) {
			return &doorRefusal{Status: http.StatusConflict, Msg: refusal}
		}
	}
	return nil
}

// fleetSizesPolicyBarrier is replicaPolicyBarrier for an app with a
// fleet-size requirement: fleetFloorPolicyBarrier at the floor the
// requirement needs (appFleetSizeAnswer.floor). An app with a process size
// is held to release.ProcessSizesFloor (PZ-12) whichever size the caller
// is changing; any other is held to FleetSizesFloor (PS-2-C04), as before.
// A requirement that cannot be read refuses.
func (s *Server) fleetSizesPolicyBarrier(ctx context.Context, acct *Account, app string) *doorRefusal {
	a, ref := s.appFleetRequirement(ctx, acct, app)
	if ref != nil {
		return ref
	}
	floor, refusal := a.floor()
	return s.fleetFloorPolicyBarrier(ctx, acct, app, floor, refusal)
}

// fleetFloorPolicyBarrier is fleetFloorChannelBarrier over every possible
// destination of every record of the app (sizeBoxes over all its records,
// or the fleet it is placed on when it has none), the set the policy
// door's size check judged. A read that is not whole is sizeUnreadMsg
// (503).
func (s *Server) fleetFloorPolicyBarrier(ctx context.Context, acct *Account, app string, floor, refusal string) *doorRefusal {
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	recs, ok := s.policySizeRecords(ctx, acct, app, "")
	if !ok {
		return unread
	}
	appFleet := ""
	if len(recs) == 0 {
		placement, err := s.sizeAppPlacement(acct, app)
		if err != nil {
			s.policyLogf("console: floor %s barrier %s/%s: placement: %v", floor, acct.Sqid, app, err)
			return unread
		}
		appFleet, _ = registry.FleetPlacement(placement)
	}
	boxes, complete, _, err := s.sizeBoxes(ctx, acct, recs, nil, appFleet)
	if err != nil || !complete {
		s.policyLogf("console: floor %s barrier %s/%s: boxes (complete %t): %v", floor, acct.Sqid, app, complete, err)
		return unread
	}
	return s.fleetFloorChannelBarrier(ctx, boxes, floor, refusal)
}

// copiesFleetSizesBarrier is the copies door's floor barrier for an app
// with a fleet-size requirement (appFleetSizeAnswer.required: web's fleet
// size or any process size), under the replicaFloorMu it already holds:
// fleetSizesPolicyBarrier, at ProcessSizesFloor when the app has a process
// size and at FleetSizesFloor otherwise, an unread answer given as the
// door's own copiesUnread. An app with no requirement passes.
func (s *Server) copiesFleetSizesBarrier(ctx context.Context, acct *Account, app string) *doorRefusal {
	ctx = withAppPolicyMemo(ctx)
	a, ref := s.appFleetRequirement(ctx, acct, app)
	if ref != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	}
	if !a.required() {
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

// appTargetFloorBarrier is placement's floor barrier (#892 S2,
// coordinator ruling on Task 3; #1743): for an app with a fleet-size
// requirement moving to fleet region, fleetFloorChannelBarrier over that
// fleet's active boxes at the floor the requirement needs
// (appFleetSizeAnswer.floor), so a channel already below the floor that
// they follow refuses the move. Anything else passes (appTargetRefusal
// judges it). The caller holds replicaFloorMu (lockFleetSizes) through its
// record walk.
func (s *Server) appTargetFloorBarrier(ctx context.Context, acct *Account, app, region string) *doorRefusal {
	a, ref := s.appFleetRequirement(withAppPolicyMemo(ctx), acct, app)
	if ref != nil {
		return ref
	}
	fleet, placed := registry.FleetPlacement(region)
	if !a.required() || !placed {
		return nil
	}
	boxes, complete, _, err := s.sizeBoxes(ctx, acct, nil, nil, fleet)
	if err != nil || !complete {
		s.policyLogf("console: fleet sizes barrier %s/%s: boxes of %s (complete %t): %v", acct.Sqid, app, fleet, complete, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
	}
	floor, refusal := a.floor()
	return s.fleetFloorChannelBarrier(ctx, boxes, floor, refusal)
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

// appPolicyMemoKey holds a per-pass memo of appFleetRequirement's answers, so a
// door or worker judging many boxes reads each app's policy once.
type appPolicyMemoKey struct{}

type appPolicyMemo struct {
	mu      sync.Mutex
	answers map[string]appFleetSizeAnswer
}

// appFleetSizeAnswer is an app's fleet-size requirement (spec
// 2026-12-06-process-formation-design.md §6.1, "one requirement
// predicate"): web's fleet size, and each worker's process size.
type appFleetSizeAnswer struct {
	// size is web's largest fleet size (appFleetSize); ok is false when
	// the app's policy names none.
	size cgroup.Size
	ok   bool
	// workers is each worker with a process size: per worker the largest
	// of the wanted value (the console's table), the published one (the
	// bucket's policy) and the recorded one (the console's policy row).
	workers map[string]cgroup.Size
	ref     *doorRefusal
	// read: base, bucket and wire are the readPolicyBase read the answer
	// came from (the copies door sizes each instance on them, #892); false
	// for an answer seeded without them. wire is the object's bytes as
	// stored (nil when it is absent).
	read   bool
	base   apppolicy.Policy
	bucket *apppolicy.Policy
	wire   []byte
}

// required is the one requirement predicate: the app has a fleet-size
// requirement when web has a fleet size or any worker has a process size.
// Every early return, every lockFleetSizes and every floor barrier asks
// it, so a standard web with a 12g worker is gated as a 12g web is.
func (a appFleetSizeAnswer) required() bool {
	return a.ok || len(a.workers) > 0
}

// floor is the release a's requirement needs on the console, the boxes and
// the channels they follow, and the refusal for a place below it:
// release.ProcessSizesFloor (PZ-12) with any process size, else
// release.FleetSizesFloor (PS-2-C04).
func (a appFleetSizeAnswer) floor() (floor, refusal string) {
	if len(a.workers) > 0 {
		return release.ProcessSizesFloor, fmt.Sprintf(processSizeFloorMsg, release.ProcessSizesFloor)
	}
	return release.FleetSizesFloor, fleetSizeFloorMsg
}

// workerNames is a's workers, the largest size first and then by name: the
// order the destination gate judges them in, so the worker a refusal names
// does not depend on map order.
func (a appFleetSizeAnswer) workerNames() []string {
	names := make([]string, 0, len(a.workers))
	for name := range a.workers {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		si, sj := a.workers[names[i]].Limit.MemoryMax, a.workers[names[j]].Limit.MemoryMax
		if si != sj {
			return si > sj
		}
		return names[i] < names[j]
	})
	return names
}

// moveRefusal is the refusal for a destination that cannot take app at
// all: PS-2-C14 for web's fleet size, else PZ-19 naming the worker with
// the largest process size.
func (a appFleetSizeAnswer) moveRefusal(app string) *doorRefusal {
	if a.ok {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fleetSizeMoveMsg, app, a.size.Name)}
	}
	return a.workerRefusal(app, a.workerNames()[0])
}

// workerRefusal is PZ-19 naming worker, one of a's.
func (a appFleetSizeAnswer) workerRefusal(app, worker string) *doorRefusal {
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(processSizeMoveMsg, worker, app, a.workers[worker].Name)}
}

// raiseWorkerSizes raises each worker's entry in into to its size in
// sizes when that is larger, and returns into (made when nil and needed).
// Every value is a fleet size (the door and apppolicy.Validate check it);
// one that is not is an error, so a gate refuses rather than skip a
// requirement it cannot read.
func raiseWorkerSizes(into map[string]cgroup.Size, sizes map[string]string) (map[string]cgroup.Size, error) {
	for worker, name := range sizes {
		sz, found := cgroup.SizeByName(name)
		if !found || !cgroup.FleetSize(name) {
			return into, fmt.Errorf("process size %q of %s is not a fleet size", name, worker)
		}
		if cur, ok := into[worker]; ok && cur.Limit.MemoryMax >= sz.Limit.MemoryMax {
			continue
		}
		if into == nil {
			into = map[string]cgroup.Size{}
		}
		into[worker] = sz
	}
	return into, nil
}

// wantedWorkerSizes is app's wanted process sizes, from the console's
// table (Store.AppProcessSizes): one local read, nil for none. They count
// from the moment the door commits them, whatever is published.
func (s *Server) wantedWorkerSizes(ctx context.Context, acct *Account, app string) (map[string]string, error) {
	_, sizes, err := s.store.AppProcessSizes(ctx, acct.ID, app)
	if err != nil {
		return nil, fmt.Errorf("process sizes: %w", err)
	}
	return sizes, nil
}

// withAppPolicyMemo is ctx with a policy memo, or ctx itself when it
// already has one.
func withAppPolicyMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(appPolicyMemoKey{}).(*appPolicyMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, appPolicyMemoKey{}, &appPolicyMemo{answers: map[string]appFleetSizeAnswer{}})
}

// appFleetRequirement is the one conservative requirement every
// destination gate, lock and barrier asks (#892 S2 P7, review round 1;
// #1743, spec §6.1): appFleetSizeAnswerOf's answer, with its refusal.
func (s *Server) appFleetRequirement(ctx context.Context, acct *Account, app string) (appFleetSizeAnswer, *doorRefusal) {
	a := s.appFleetSizeAnswerOf(ctx, acct, app)
	return a, a.ref
}

// appFleetSizeAnswerOf is the whole requirement, with the recorded and
// published policies it was judged from (read is false for an answer
// seeded without them, withAppPolicyPublished): ctx's memo's, else one
// readPolicyBase read, memoized when ctx carries a memo. The overlap rule
// (#892) reads web's part of it alone (appPolicyReadOf): a deploy starts
// web's new build beside the old one, while a worker is swapped
// stop-then-start, so only web needs room twice.
//
// Web's fleet size is the larger of appFleetSize of the policy the door
// builds on (the recorded one, which a write not yet published leaves
// ahead of the bucket) and of the policy the boxes read (the bucket's
// object), both from the one readPolicyBase read the policy GET makes
// (nothing recorded, no holding marked). So a pending increase is enforced
// at once, and a decrease unlocks moves only once it is published. Never
// from provision.Record, which carries no size, and never from
// fleetView.ReplicaSizes, which skips unassigned records.
//
// Each worker's process size is the largest of the wanted value (the
// console's table), that recorded policy's and that published policy's, so
// a size counts from the moment the door commits it and until a clear is
// published. Whether a release still declares the worker is not asked: an
// entry counts until it is cleared.
//
// A policy or a table that cannot be read refuses (fail closed): 503
// policyReadFailedMsg, kept in the answer as ref, with nothing else.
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
	if err == nil {
		a.read, a.base, a.bucket, a.wire = true, r.base, r.bucket, r.wire
		a.size, a.ok = appFleetSize(r.base)
		published := map[string]string(nil)
		if r.bucket != nil {
			if pub, ok := appFleetSize(*r.bucket); ok && (!a.ok || pub.Limit.MemoryMax > a.size.Limit.MemoryMax) {
				a.size, a.ok = pub, true
			}
			published = r.bucket.ProcessSizes
		}
		a.workers, err = s.requiredWorkerSizes(ctx, acct, app, r.row.ProcessSizesTracked, r.base.ProcessSizes, published)
	}
	if err != nil {
		s.policyLogf("console: fleet size %s/%s: policy: %v", acct.Sqid, app, err)
		a = appFleetSizeAnswer{ref: &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}}
	}
	if memo != nil {
		memo.mu.Lock()
		memo.answers[key] = a
		memo.mu.Unlock()
	}
	return a
}

// requiredWorkerSizes is appFleetSizeAnswer.workers: per worker the
// largest of the wanted size, the recorded one and the published one. The
// wanted sizes are read from the table only for a tracked app (tracked,
// the marker its policy row was read with, ruling F2): the marker is
// written with an app's first size, so an untracked app's table is empty
// and it reads neither size table.
func (s *Server) requiredWorkerSizes(ctx context.Context, acct *Account, app string, tracked bool, recorded, published map[string]string) (map[string]cgroup.Size, error) {
	var wanted map[string]string
	if tracked {
		var err error
		if wanted, err = s.wantedWorkerSizes(ctx, acct, app); err != nil {
			return nil, err
		}
	}
	var err error
	var workers map[string]cgroup.Size
	for _, sizes := range []map[string]string{wanted, recorded, published} {
		if workers, err = raiseWorkerSizes(workers, sizes); err != nil {
			return nil, err
		}
	}
	return workers, nil
}

// seedAppFleetSize puts a into ctx's memo (which ctx must carry, see
// withAppPolicyMemo) as app's appFleetRequirement answer, so the gates that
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
	// workers is the recorded policy's process sizes, nil for none.
	workers map[string]string
	// tracked is the app's process-sizes marker, read with the row
	// (AppPolicyRow.ProcessSizesTracked, ruling F2), row or no row.
	tracked bool
}

// recordedFleetSize is appFleetSize of app's recorded policy row, with the
// row's process sizes. A row
// that does not open is an error. Unlike readPolicyBase it keeps a
// predecessor's row under claims, which only makes a gate refuse more.
func (s *Server) recordedFleetSize(ctx context.Context, acct *Account, app string) (recordedPolicy, error) {
	row, err := s.store.AppPolicyRecordContext(ctx, acct.ID, app)
	if err != nil || row.Revision == 0 {
		return recordedPolicy{tracked: row.ProcessSizesTracked}, err
	}
	r := recordedPolicy{rev: row.Revision, tracked: row.ProcessSizesTracked}
	p, err := apppolicy.OpenKey(s.policyPub(), row.Wire, acct.Sqid, app)
	if err != nil {
		return r, fmt.Errorf("recorded policy: %w", err)
	}
	r.size, r.ok = appFleetSize(p)
	r.workers = p.ProcessSizes
	return r, nil
}

// withAppPolicyPublished is withAppPolicyMemo holding app's appFleetRequirement
// answer judged from published, the bucket's policy as the caller has just
// read it (nil: the object is absent), beside the recorded row (a database
// read), so a worker that already read the policy for its own use (replica
// placement) makes no second store request. It mirrors readPolicyBase: an
// absent object is no fleet size whatever is recorded, and a recorded row
// below the bucket's revision is not the base (the bucket's is adopted);
// otherwise the larger of the two, so a pending increase is enforced at
// once and a pending decrease only once published.
//
// The process sizes follow the same rule for the recorded and published
// policies, and the wanted ones (the console's table, a database read for
// a tracked app only) count whatever is published, as in
// appFleetRequirement.
func (s *Server) withAppPolicyPublished(ctx context.Context, acct *Account, app string, published *apppolicy.Policy) context.Context {
	ctx = withAppPolicyMemo(ctx)
	var a appFleetSizeAnswer
	r, err := s.recordedFleetSize(ctx, acct, app)
	if err == nil {
		var recorded, pub map[string]string
		if published != nil {
			if r.rev >= published.Revision {
				a.size, a.ok = r.size, r.ok
				recorded = r.workers
			}
			if sz, pok := appFleetSize(*published); pok && (!a.ok || sz.Limit.MemoryMax > a.size.Limit.MemoryMax) {
				a.size, a.ok = sz, true
			}
			pub = published.ProcessSizes
		}
		a.workers, err = s.requiredWorkerSizes(ctx, acct, app, r.tracked, recorded, pub)
	}
	if err != nil {
		s.policyLogf("console: fleet size %s/%s: policy: %v", acct.Sqid, app, err)
		a = appFleetSizeAnswer{ref: &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyReadFailedMsg}}
	}
	seedAppFleetSize(ctx, acct, app, a)
	return ctx
}

// appDestinationRefusal is the one destination gate (P7): whether any
// instance of app may be put on dest, judged against the app's whole
// requirement (appFleetRequirement), whichever instance is moving and
// whatever its own size. dest.fleet is "" for a platform box and otherwise
// a fleet acct owns. An app with no requirement passes exactly as before.
// One whose policy names a fleet size needs dest to be an owned fleet's
// box with room for its largest fleet size (sizeFits), else PS-2-C14.
//
// One with a process size (#1743, spec §6.1 "every destination is checked
// too") also needs dest to be a box that can start each capped worker in a
// slice of its own, with room for it:
//
//   - a platform box is PZ-19;
//   - a console or a box below release.ProcessSizesFloor is PZ-12, asked
//     before the box's other facts, which a box below the floor may not
//     report;
//   - a box that is not admissible (sizeBox.processSizeAdmissible: under
//     host claims, on gVisor, or with a sandbox it did not name) is PZ-19;
//   - a box where some worker's size alone does not fit (sizeFits) is
//     PZ-19 naming that worker.
func (s *Server) appDestinationRefusal(ctx context.Context, acct *Account, app string, dest sizeBox) *doorRefusal {
	a, ref := s.appFleetRequirement(ctx, acct, app)
	if ref != nil {
		return ref
	}
	if !a.required() {
		return nil
	}
	if dest.fleet == "" {
		return a.moveRefusal(app)
	}
	if a.ok {
		// The FleetSizesFloor condition (#892 S2 P3), on dest and on the
		// console, so every caller asks it: PS-2-C04.
		if !s.fleetSizesConsoleAtFloor() || !dest.atFleetFloor {
			return &doorRefusal{Status: http.StatusConflict, Msg: fleetSizeFloorMsg}
		}
		if !sizeFits(dest.TotalMiB, a.size) {
			return a.moveRefusal(app)
		}
	}
	if len(a.workers) == 0 {
		return nil
	}
	workers := a.workerNames()
	if !s.processSizesConsoleAtFloor() || !dest.atProcessFloor {
		_, refusal := a.floor()
		return &doorRefusal{Status: http.StatusConflict, Msg: refusal}
	}
	if !dest.processSizeAdmissible() {
		return a.workerRefusal(app, workers[0])
	}
	for _, worker := range workers {
		if !sizeFits(dest.TotalMiB, a.workers[worker]) {
			return a.workerRefusal(app, worker)
		}
	}
	return nil
}

// appTargetRefusal is appDestinationRefusal for every box an instance of
// app placed at region can run on: a platform region is one platform
// destination; a fleet is each active roster row of it (sizeBoxes, spare
// rows included), and an incomplete read, a fleet with no active box or a
// fleet acct does not own is refused. App placement and create ask it. An
// app with no fleet-size requirement reads nothing more than its policy
// and its process sizes.
func (s *Server) appTargetRefusal(ctx context.Context, acct *Account, app, region string) *doorRefusal {
	return s.appTargetRefusalOver(ctx, acct, app, region, nil)
}

// appTargetRefusalOver is appTargetRefusal over snap, the fleet's sizeBoxes
// read the caller already made (the placement door's overlap check, #892),
// so both judge one snapshot; nil reads it here.
func (s *Server) appTargetRefusalOver(ctx context.Context, acct *Account, app, region string, snap *sizeBoxRead) *doorRefusal {
	ctx = withAppPolicyMemo(ctx)
	a, ref := s.appFleetRequirement(ctx, acct, app)
	if ref != nil {
		return ref
	}
	if !a.required() {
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
		return a.moveRefusal(app)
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
	return sizeBox{Box: b.Label, TotalMiB: b.TotalMiB, fleet: fleet, atFleetFloor: b.AtFleetSizesFloor && b.RollbackAtFleetSizesFloor,
		atProcessFloor: b.AtProcessSizesFloor && b.RollbackAtProcessSizesFloor, hostClaims: b.HostClaims, gvisor: b.GVisor, sandboxKnown: b.SandboxKnown}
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
//
// With process sizes in next (#1743, spec §6.1, §5 ruling 6) each such
// instance counts as it stands during one web overlap of a deploy: web's
// size twice and each worker's size once, and the line is PZ-17. With none
// the figure and the line are as they were.
//
// The overlap is counted on top of the committed figure even for an
// instance the box reports awake, whose share that figure may already
// hold (Paul's ruling W1, 2026-12-08; Review C/D R3): the box samples its
// layout, its rollout and its committed memory at different moments, so
// no report says how much of the sum was this copy's when it was taken,
// and subtracting any share can take away another workload's and lose a
// crossing. The figure is an upper bound, which may warn early but never
// misses one, and it stays a warning.
func fleetSizeWarnings(boxes []sizeBox, recs []provision.Record, next apppolicy.Policy) []string {
	var workers int64
	for _, name := range next.ProcessSizes {
		if sz, ok := cgroup.SizeByName(name); ok {
			workers += sz.Limit.MemoryMax >> 20
		}
	}
	capped := len(next.ProcessSizes) > 0
	var out []string
	for _, b := range boxes {
		if b.fleet == "" || b.TotalMiB <= 0 || b.report == nil || b.report.Metrics == nil || b.report.Metrics.SizeCommittedMiB == nil {
			continue
		}
		projected := *b.report.Metrics.SizeCommittedMiB
		msg := fleetSizeWarnMsg
		for _, rec := range recs {
			if f, ok := registry.FleetPlacement(rec.Region); !ok || f != b.fleet || !recordOnBox(rec, b.Box) {
				continue
			}
			var web int64
			if sz, ok := cgroup.SizeByName(replicaSizeName(next.SizeFor(rec.Host, rec.CreatedAt))); ok {
				web = sz.Limit.MemoryMax >> 20
			}
			projected += web
			if capped {
				projected += web + workers
				msg = processSizeWarnMsg
			}
		}
		if budget := cgroup.FleetMemoryBudget(b.TotalMiB<<20) >> 20; projected > budget {
			out = append(out, fmt.Sprintf(msg, b.Box, projected, budget))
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
