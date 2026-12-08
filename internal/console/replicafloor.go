package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// The stateless replicas floor at the console (#511 Plan 4 Task 5; rulings
// D9, R4, R11, R16, R17). A box below release.StatelessReplicasFloor
// cannot coordinate copies, so two doors are kept apart:
//
//   - every system pointer publication (update, promote, rollback) is
//     refused a target below the floor while any app has copies above 1,
//     or any of its instances still has more than one assigned box or a
//     retiring one (replicaFloorJudge). There is no override flag;
//   - the copies door (handleAPICopies) refuses copies above 1 while any
//     published system channel pointer names a release below the floor
//     (replicaPolicyBarrier), on top of its console build and heartbeat
//     checks (copiesRefusal, replicasActive).
//
// The judge runs on the one pointer read the other floors judge
// (systemFloorSnapshot) and again under s.replicaFloorMu with the pointer
// write (replicaFloorPublish). The copies door holds the same mutex from
// its barrier through its config write. So either the publication lands
// first and the barrier reads it, or the copies are written first and the
// binding judgment sees them. Lock order: fleetFloorMu, then
// replicaFloorMu, then regionalMu; the copies door takes replicaFloorMu
// after its app lock and takes neither of the others.
//
// Fleet sizes (#892 S2 P3) share the mutex and the judge. A system
// publication below release.FleetSizesFloor is refused (PS-2-C15) while an
// app uses a fleet size on a fleet with a box that follows the channel.
// The policy door (a fleet size changing) and placement (an app with a
// fleet size moving to a fleet) take replicaFloorMu (lockFleetSizes)
// after the app's name lock, and hold it from their FleetSizesFloor
// barrier through their write; the copies door runs that barrier too,
// under the mutex it already holds. Whole order: account, app (lockApp),
// the app's name lock, fleetFloorMu, replicaFloorMu, regionalMu.
//
// Process sizes (#1743, spec §6.8, Paul's ruling 7) are judged under the
// same mutex, but not by use: once the deployment has set a process size
// (the first-use obligation exists, confirmed or not) every system
// publication below release.ProcessSizesFloor is refused (PZ-49), on every
// channel, and clearing every size does not lift it. The process-size door
// holds replicaFloorMu from its ProcessSizesFloor barrier through the
// write that records the obligation.
//
// The box itself has no backstop (R16): a manual root downgrade on a box
// with copies is not prevented, and the docs say so.

// consoleReplicaFloorRefusal (SR-4-C23) takes the floor.
const consoleReplicaFloorRefusal = "copies above 1 are in use, so the platform cannot move below %s. reduce the copy count and wait for other copies to stop first"

// copiesChannelBelow (SR-4-C62) takes the release, its channel, the
// floor and the floor.
const copiesChannelBelow = "this deployment is on %s in its %s channel, below %s. copies above 1 wait until every channel is on %s or later. try again after the next deployment update"

// consoleFleetSizesFloorRefusal (PS-2-C15) takes the floor.
const consoleFleetSizesFloorRefusal = "sizes from 4g up are in use, so the platform cannot move below %s. set those apps and instances to xlarge or smaller first"

// consoleProcessSizesFloorRefusal (PZ-18) takes the floor.
const consoleProcessSizesFloorRefusal = "process sizes are in use, so the platform cannot move below %s. clear every process size first. making apps smaller does not help" // PZ-18

// consoleProcessSizesPermanentRefusal (PZ-49) is the refusal once the
// deployment's first-use obligation exists: the floor is permanent, so the
// line names nothing to clear. pzFill fills its {floor}.
const consoleProcessSizesPermanentRefusal = "this console refuses to publish a platform release older than {floor}: the deployment once set a process size, and clearing every process size does not lift this permanent floor" // PZ-49

// copiesNoBaseline (SR-4-C61; R13).
const copiesNoBaseline = "every instance needs one successful deploy of a stateless release before it can run more than one copy. deploy once, then set copies"

// copiesNoInstances (SR-4-C77; R13 closed up front): copies
// above 1 on an app with no live instance.
const copiesNoInstances = "this app has no instances yet. create one and deploy it once, then set copies"

// copiesCreateAtCopies (SR-4-C78; R13 closed up front): a new
// instance in an app whose copies are above 1.
const copiesCreateAtCopies = "this app runs more than one copy of each instance, so a new instance cannot be added now. set copies to 1, create the instance and deploy it once, then raise copies again"

// errReplicaFloorPromotion is a promotion the replicas floor refused.
var errReplicaFloorPromotion = errors.New("stateless replicas floor")

type replicaFloorError struct{ msg string }

func (e replicaFloorError) Error() string { return e.msg }
func (e replicaFloorError) Unwrap() error { return errReplicaFloorPromotion }

// replicaFloorHooks are test seams: beforeLock runs in replicaFloorPublish
// after every earlier judgment and before replicaFloorMu is taken; locked
// runs under it after the judgment and before the publication;
// copiesBeforeLock runs in the copies door just before it takes the mutex.
// sizeBeforeLock and sizeLocked are the fleet-size doors' pair (#892 S2):
// just before they take the mutex, and under it after their barrier.
type replicaFloorHooks struct {
	beforeLock, locked, copiesBeforeLock func()
	sizeBeforeLock, sizeLocked           func()
	// policyAfterSizeCheck, placeNameLocked and placeAfterCheck are the
	// policy/placement interleavings (#892 S2 P7): after the policy
	// door's size check, under its lock; after the place door takes the
	// app's name lock; after its fleet-size destination check, under that
	// lock.
	policyAfterSizeCheck, placeNameLocked, placeAfterCheck func(sqid, app string)
}

// replicaFloorJudge refuses moving channel from cur (nil: a first
// publication) to target, a release below StatelessReplicasFloor or one
// that does not parse, while copies are in use (replicaAppsInUse) on an
// app whose fleet has a box that follows channel (B1, #511 final wave
// item 7). A channel no box of such a fleet follows reaches no copy, so
// it neither blocks nor is blocked here. A target at or above the floor
// passes without reading anything, and a pointer that already names target
// (nothing moves) passes after the permanent process-sizes floor is read
// (the local obligation, then the bucket key when there is none); a target
// below only the process-sizes floor passes on the console's own tables
// and that key when the deployment has never set a process size. Copies live
// only on fleets, so a console with no fleet passes too. Anything that
// cannot be read refuses, a relevant box whose channel is unknown among
// them: the console cannot tell whether the move strands a copy.
//
// Every read here bypasses the request's write memo (withoutReqMemo,
// #511 final wave item 6): the judgment under replicaFloorMu binds, so it
// must see a copies config written after the early judgment read it.
//
// The fleet-sizes floor (#892 S2 P3, R6 bullet 2) is judged here too, the
// same way: a target below release.FleetSizesFloor is refused (PS-2-C15)
// while an app uses a fleet size (fleetSizeAppsInUse) on a fleet with a
// box that follows channel.
//
// The process-sizes floor (#1743, spec §6.8, ruling 7) is judged first and
// differently: it is permanent. A target at or above
// release.ProcessSizesFloor skips it, with no read. A target below it is
// refused (PZ-49) on every channel once the first-use obligation exists
// in the console's database, or, with none there, once the bucket's
// permanent floor key does: a one-key listing of
// release.ConsoleProcessSizesFloorKey (processSizesFloorOwed), so a
// database restored from before the first set does not lift the floor
// (branch review R1). A listing that fails refuses too, even on a
// deployment that never set a size: after a restore, local absence cannot
// tell the two apart. The refusal holds whatever sizes remain and
// whichever boxes follow the channel, the console host's included, and
// whether or not the pointer already names target (Review D P1-1: a
// channel left below the floor is not republished there). With no
// obligation and no key, sizes in the table still refuse as the
// fleet-sizes arm does (PZ-18; processSizeAppsInUse: a table a writer
// filled without the obligation).
func (s *Server) replicaFloorJudge(ctx context.Context, channel string, cur *release.SystemPointer, target string) error {
	if atReplicaFloor(target) && atFleetSizesFloor(target) && atProcessSizesFloor(target) {
		return nil
	}
	// The permanent floor, before any fleet or bucket read and before the
	// same-version shortcut: a deployment that has ever set a process size
	// moves no channel below it, and signs no fresh pointer for a channel
	// that was already below it when the first size was set.
	if !atProcessSizesFloor(target) {
		owed, err := s.processSizesFloorOwed(ctx)
		if err != nil {
			return fmt.Errorf("process sizes floor: %w", err)
		}
		if owed {
			return replicaFloorError{msg: pzFill(consoleProcessSizesPermanentRefusal, "{floor}", release.ProcessSizesFloor)}
		}
	}
	// Nothing moves: with the permanent floor judged, a pointer that already
	// names target strands no copy the current release does not.
	if cur != nil && cur.Current.Version == target {
		return nil
	}
	// A target that is only below the process-sizes floor, on a deployment
	// with no obligation, no floor key and no process size, passes on the
	// console's own tables and the one-key listing above, with no fleet
	// read: the publication of a release from before process sizes is as it
	// was until the first one is set, plus that listing.
	if atReplicaFloor(target) && atFleetSizesFloor(target) {
		if s.store == nil {
			return nil
		}
		sized, err := s.store.ProcessSizeApps(ctx)
		if err != nil {
			return fmt.Errorf("process sizes floor: cannot read the process size inventory: %w", err)
		}
		if len(sized) == 0 {
			return nil
		}
	}
	_, fleets, err := s.systemFleets()
	if err != nil {
		return fmt.Errorf("stateless replicas floor: cannot list fleets: %w", err)
	}
	if len(fleets) == 0 {
		return nil
	}
	ctx = withoutReqMemo(ctx)
	followed := map[string]map[string]bool{}
	// follows reports whether a box of one of apps' fleets follows channel.
	follows := func(apps []replicaInUse, what string) (bool, error) {
		for _, app := range apps {
			for _, fleet := range app.fleets {
				chs, ok := followed[fleet]
				if !ok {
					if chs, err = s.replicaFleetChannels(ctx, fleet); err != nil {
						return false, fmt.Errorf("%s: cannot read the system channels of fleet %s: %w", what, fleet, err)
					}
					followed[fleet] = chs
				}
				if chs[channel] {
					return true, nil
				}
			}
		}
		return false, nil
	}
	if !atReplicaFloor(target) {
		apps, err := s.replicaAppsInUse(ctx, fleets)
		if err != nil {
			return fmt.Errorf("stateless replicas floor: cannot read the copy inventory: %w", err)
		}
		if hit, err := follows(apps, "stateless replicas floor"); err != nil {
			return err
		} else if hit {
			return replicaFloorError{msg: fmt.Sprintf(consoleReplicaFloorRefusal, release.StatelessReplicasFloor)}
		}
	}
	if !atFleetSizesFloor(target) {
		apps, err := s.fleetSizeAppsInUse(ctx, fleets)
		if err != nil {
			return fmt.Errorf("fleet sizes floor: cannot read the size inventory: %w", err)
		}
		if hit, err := follows(apps, "fleet sizes floor"); err != nil {
			return err
		} else if hit {
			return replicaFloorError{msg: fmt.Sprintf(consoleFleetSizesFloorRefusal, release.FleetSizesFloor)}
		}
	}
	if !atProcessSizesFloor(target) {
		apps, err := s.processSizeAppsInUse(ctx, fleets)
		if err != nil {
			return fmt.Errorf("process sizes floor: cannot read the process size inventory: %w", err)
		}
		if hit, err := follows(apps, "process sizes floor"); err != nil {
			return err
		} else if hit {
			return replicaFloorError{msg: fmt.Sprintf(consoleProcessSizesFloorRefusal, release.ProcessSizesFloor)}
		}
	}
	return nil
}

// replicaInUse is one app whose copies are in use, and the fleets whose
// boxes can host them.
type replicaInUse struct {
	acct, app string
	fleets    []string
}

// replicaAppsInUse is every app with copies above 1, or with a live
// instance that has more than one assigned box or a retiring one. Its
// inventory is complete without the console database (#511 final wave
// item 5; Astra I7): it takes every app the copies door marked
// (replicaAppsAll), and every app directory in the bucket of every
// fleet-owning account, so a database restored from before copies were
// enabled cannot hide them. Each app is read whole and strictly: its
// copies config (the authoritative count, in the bucket) and its records.
// Any read that fails refuses. An app's fleets are the fleets its live
// records are placed on; with none, every fleet of its account, and with
// no such fleet, every fleet. ctx should carry no write memo
// (withoutReqMemo).
func (s *Server) replicaAppsInUse(ctx context.Context, fleets []registry.Fleet) ([]replicaInUse, error) {
	if s.cfg.Releases == nil {
		return nil, nil
	}
	candidates := map[[2]string]bool{}
	if s.store != nil {
		marked, err := s.store.replicaAppsAll(ctx)
		if err != nil {
			return nil, err
		}
		for _, app := range marked {
			candidates[[2]string{app.Sqid, app.App}] = true
		}
	}
	accountFleets := map[string][]string{}
	var all []string
	for _, f := range fleets {
		accountFleets[f.Account] = append(accountFleets[f.Account], f.Name)
		all = append(all, f.Name)
	}
	for acct := range accountFleets {
		if acct == "" {
			continue
		}
		// Every app directory of the account (release.AppPrefix's parent).
		prefix := "apps/" + acct + "/"
		dirs, err := s.cfg.Releases.ListDirs(ctx, prefix)
		if err != nil {
			return nil, err
		}
		for _, dir := range dirs {
			app := strings.TrimSuffix(strings.TrimPrefix(dir, prefix), "/")
			if app != "" && !strings.Contains(app, "/") {
				candidates[[2]string{acct, app}] = true
			}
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
		acct, app := k[0], k[1]
		cfg, err := s.copiesDefault(ctx, acct, app)
		if err != nil {
			return nil, err
		}
		recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct, app)
		if err != nil {
			return nil, err
		}
		inUse := appconfig.CopiesOf(&cfg.manifest) > 1
		placed := map[string]bool{}
		for _, rec := range recs {
			if rec.Retired {
				continue
			}
			if a := rec.ReplicaAssignment; a != nil && (a.Desired > 1 || len(a.Boxes) > 1 || len(a.Retiring) > 0) {
				inUse = true
			}
			if fleet, ok := registry.FleetPlacement(rec.Region); ok {
				placed[fleet] = true
			}
		}
		if !inUse {
			continue
		}
		use := replicaInUse{acct: acct, app: app}
		for fleet := range placed {
			use.fleets = append(use.fleets, fleet)
		}
		if len(use.fleets) == 0 {
			use.fleets = append(use.fleets, accountFleets[acct]...)
		}
		if len(use.fleets) == 0 {
			use.fleets = append(use.fleets, all...)
		}
		sort.Strings(use.fleets)
		out = append(out, use)
	}
	return out, nil
}

// replicaFleetChannels is the set of system channels the active boxes of
// fleet follow, the boxes that can host its copies: each roster box's
// newest heartbeat's CARLOS_SYSTEM_CHANNEL, stable when it names none (as
// boxSystemChannel reads it). A roster box with no heartbeat, or one that
// carries no metrics, has an unknown channel, and the set is an error: the
// caller refuses. Every other channel is no copy's (B1).
func (s *Server) replicaFleetChannels(ctx context.Context, fleet string) (map[string]bool, error) {
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, err
	}
	roster, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return nil, err
	}
	beats, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+fleet+"/")
	if err != nil {
		return nil, err
	}
	if !complete {
		return nil, errors.New("the fleet's box reports could not all be read")
	}
	beat := make(map[string]status.Box, len(beats))
	for _, b := range beats {
		beat[b.Label] = b
	}
	followed := map[string]bool{}
	for _, b := range roster {
		if b.Status != "active" {
			continue
		}
		hb, ok := beat[b.Label]
		if !ok || hb.Metrics == nil {
			return nil, fmt.Errorf("box %s has not reported its system channel", b.Label)
		}
		ch := hb.Metrics.SystemChannel
		if ch == "" {
			ch = release.RungStable
		}
		followed[ch] = true
	}
	return followed, nil
}

// replicaAppsAll is every live app the copies door marked, on any fleet.
func (st *Store) replicaAppsAll(ctx context.Context) ([]AppRef, error) {
	rows, err := st.db.QueryContext(ctx, `SELECT a.sqid,p.app FROM apps p JOIN accounts a ON a.id=p.account_id WHERE p.deleted_at=0 AND (p.copies_configured=1 OR p.copies_dirty=1) ORDER BY a.sqid,p.app`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var apps []AppRef
	for rows.Next() {
		var app AppRef
		if err := rows.Scan(&app.Sqid, &app.App); err != nil {
			return nil, err
		}
		apps = append(apps, app)
	}
	return apps, rows.Err()
}

// replicaFloorPublish runs publish, the conditional write of channel's
// pointer, under s.replicaFloorMu, after judging the replicas floor again
// on the pointer current returns (nil for none) moving to target. The
// earlier judgment (systemFloorSnapshot) refuses early; this one binds.
// Callers nest it inside fleetFloorPublish and pass their
// regionalFloorPublish call as publish, so the lock order is fleet,
// replica, regional.
func (s *Server) replicaFloorPublish(ctx context.Context, channel string, current func() (*release.SystemPointer, error), target string, publish func() (*release.SystemPointer, error)) (*release.SystemPointer, error) {
	if hook := s.replicaFloorHooks.beforeLock; hook != nil {
		hook()
	}
	s.replicaFloorMu.Lock()
	defer s.replicaFloorMu.Unlock()
	cur, err := current()
	if err != nil {
		return nil, err
	}
	if err := s.replicaFloorJudge(ctx, channel, cur, target); err != nil {
		return nil, err
	}
	if hook := s.replicaFloorHooks.locked; hook != nil {
		hook()
	}
	return publish()
}

// lockFleetSizes takes replicaFloorMu for a fleet-size door (the policy
// door and placement, #892 S2), after the app's name lock, and returns its
// release.
func (s *Server) lockFleetSizes() func() {
	if hook := s.replicaFloorHooks.sizeBeforeLock; hook != nil {
		hook()
	}
	s.replicaFloorMu.Lock()
	return s.replicaFloorMu.Unlock
}

// lockReplicaFloor takes replicaFloorMu for the copies door, after its
// app lock, and returns its release.
func (s *Server) lockReplicaFloor() func() {
	if hook := s.replicaFloorHooks.copiesBeforeLock; hook != nil {
		hook()
	}
	s.replicaFloorMu.Lock()
	return s.replicaFloorMu.Unlock
}

// replicaPolicyBarrier is the copies door's read of the published system
// pointers, under replicaFloorMu (R4, R11), narrowed to the channels the
// boxes that can host the app's copies follow (B1, #511 final wave item
// 7): the app's fleet's active roster boxes, each by its heartbeat's
// channel (replicaFleetChannels). One GET per such channel, as the
// fleet-create barrier reads them. A pointer naming a release below
// StatelessReplicasFloor, or one that does not parse, is a 409 naming the
// first such channel in key order; no override passes it. A box whose
// channel is unknown, or a pointer that cannot be read or verified, is a
// 503. A followed channel with no pointer passes: any later publication
// is judged under the same mutex with these copies visible. A channel no
// box of the fleet follows is never read: it can neither satisfy nor
// block the barrier.
//
// floor is the release the channels must be at: StatelessReplicasFloor
// for the copies door, as above; FleetSizesFloor for a fleet size (#892
// S2 P3), whose boxes are every possible destination of every record of
// the app (fleetSizesPolicyBarrier); ProcessSizesFloor for a process size
// (#1743, spec §6.8), over the same boxes, refusing with PZ-12.
func (s *Server) replicaPolicyBarrier(ctx context.Context, acct *Account, app string, floor string) *doorRefusal {
	switch floor {
	case release.FleetSizesFloor:
		return s.fleetSizesPolicyBarrier(ctx, acct, app)
	case release.ProcessSizesFloor:
		return s.fleetFloorPolicyBarrier(ctx, acct, app, floor, fmt.Sprintf(processSizeFloorMsg, floor))
	}
	unread := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	if s.store == nil {
		return unread
	}
	placed, err := s.store.AppPlacement(acct.ID, app)
	if err != nil {
		return unread
	}
	fleet, ok := registry.FleetPlacement(placed)
	if !ok {
		return unread
	}
	followed, err := s.replicaFleetChannels(ctx, fleet)
	if err != nil {
		log.Printf("console: copies barrier: fleet %s channels: %v", fleet, err)
		return unread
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
			log.Printf("console: copies barrier: system pointer %s: %v", ch, err)
			return unread
		}
		if !atReleaseFloor(p.Current.Version, floor) {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(copiesChannelBelow, p.Current.Version, ch, floor, floor)}
		}
	}
	return nil
}

// copiesBaselineRefusal is R13: copies above 1 need every live instance
// of the app to hold a durable last good build (replicas.CarryLastGood,
// which reads a legacy released record as its own target), so a record
// whose history is only a failed or unknown release deploys once first.
// An app with no live instance is refused too (SR-4-C77): nothing has
// deployed, and the create door refuses a new instance at copies above 1
// (copiesCreateAtCopies), so no instance is ever born replicated without a
// baseline. An unreadable record or lifetime refuses as unread.
func (s *Server) copiesBaselineRefusal(ctx context.Context, acct *Account, app string) *doorRefusal {
	recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
	if err != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
	}
	live := 0
	for _, rec := range recs {
		if rec.Retired {
			continue
		}
		live++
		entry, err := provision.LifetimeEntryOf(rec)
		if err != nil {
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
		}
		if replicas.CarryLastGood(rec.ReplicaDeploy, entry.ID) != (replicas.Build{}) {
			continue
		}
		return &doorRefusal{Status: http.StatusConflict, Msg: copiesNoBaseline}
	}
	if live == 0 {
		return &doorRefusal{Status: http.StatusConflict, Msg: copiesNoInstances}
	}
	return nil
}
