package console

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The process sizes floor at the console (#1743, spec
// 2026-12-06-process-formation-design.md §6.8). Two floors share the name:
//
//   - the release floor, release.ProcessSizesFloor: a box below it starts a
//     sized worker in the copy's slice, so the first process size waits
//     until the console and every box that can host the app are at it
//     (the box facts here, fleetFloorChannelBarrier). From the first set
//     on, every platform publication below it is refused, on every channel
//     and for good (replicaFloorJudge, processSizesFloorOwed): the
//     first-use obligation decides, not the sizes in use, so clearing
//     every size does not lift it;
//   - the permanent console floor (Paul's ruling 7): the bucket key
//     release.ConsoleProcessSizesFloorKey, which makes every box refuse a
//     console build from before process sizes. The console creates it after
//     the deployment's first successful set and nothing deletes it
//     (ensureProcessSizesConsoleFloor).

// errProcessSizesFloorNoStore is an unconfirmed obligation on a console
// with no deployment bucket to put the key in.
var errProcessSizesFloorNoStore = errors.New("console: no deployment store to record the process sizes console floor in")

// processSizesRollbackAtFloor is RollbackAtProcessSizesFloor, judged as
// fleetSizesRollbackAtFloor judges its floor: no automatic rollback can
// put the box below release.ProcessSizesFloor, because its prev_release is
// at the floor or "none", or its last system apply has finished. An
// unknown prev and a missing apply_finished are neither.
func processSizesRollbackAtFloor(m *status.BoxMetrics) bool {
	return m != nil && (m.PrevRelease == "none" || atProcessSizesFloor(m.PrevRelease) || m.ApplyFinished)
}

// processSizesBoxAtFloor is a box report's whole floor judgment for a
// process size: its release at release.ProcessSizesFloor and no rollback
// below it. No metrics is not.
func processSizesBoxAtFloor(m *status.BoxMetrics) bool {
	return m != nil && atProcessSizesFloor(m.Release) && processSizesRollbackAtFloor(m)
}

// boxSandbox reads the box's execution sandbox from its heartbeat. known is
// true only when the report names an effective sandbox this console knows,
// systemd or gVisor; gvisor is true when it is gVisor, where workers do not
// run. A missing report is unknown, not "no gVisor": root's report is
// absent after a transport failure, on a stale build and from an older
// root (host/execsandboxstatus.go), and any of those can happen on a box
// at the floor. An effective value this console does not know is unknown
// too.
func boxSandbox(m *status.BoxMetrics) (known, gvisor bool) {
	if m == nil || m.Layout == nil || m.Layout.ExecSandbox == nil {
		return false, false
	}
	switch execsandbox.Effective(m.Layout.ExecSandbox.Effective) {
	case execsandbox.EffectiveGVisor:
		return true, true
	case execsandbox.EffectiveSystemd:
		return true, false
	}
	return false, false
}

// setProcessFacts fills the box's process-size facts from its report's
// metrics (nil: none of them holds).
func (b *sizeBox) setProcessFacts(m *status.BoxMetrics) {
	b.atProcessFloor = processSizesBoxAtFloor(m)
	b.hostClaims = m != nil && m.HostClaimEnabled
	b.sandboxKnown, b.gvisor = boxSandbox(m)
}

// processSizeAdmissible is the whole box-side judgment for a process size
// (spec §3, §6.8): the box is at release.ProcessSizesFloor with no
// rollback below it, it said which sandbox it runs, and that is neither
// host claims nor gVisor. It fails closed: a box whose sandbox is unknown
// is not admissible. Room for the size is judged apart (sizeFits).
func (b sizeBox) processSizeAdmissible() bool {
	return b.atProcessFloor && b.sandboxKnown && !b.hostClaims && !b.gvisor
}

// processSizeAdmissible is sizeBox.processSizeAdmissible on the fleet's
// view of the box.
func (b fleetBoxView) processSizeAdmissible() bool {
	return b.AtProcessSizesFloor && b.RollbackAtProcessSizesFloor && b.SandboxKnown && !b.HostClaims && !b.GVisor
}

// processSizesConsoleAtFloor: this console's own build is a release at
// release.ProcessSizesFloor. A build that is not a release is below it.
func (s *Server) processSizesConsoleAtFloor() bool {
	return atProcessSizesFloor(s.replicaBuild())
}

// processSizeAppsInUse is every app with a process size, with the fleets
// that can host it, for replicaFloorJudge. The inventory is the console's
// table (Store.ProcessSizeApps), which is the authority on process sizes;
// a trashed app counts, since a restore brings its sizes back. An app's
// fleets are those its live records are placed on and the one it is placed
// on; with none, every fleet of its account, and with no such fleet, every
// fleet. Any read that fails refuses. With no app in the table it reads
// nothing else.
func (s *Server) processSizeAppsInUse(ctx context.Context, fleets []registry.Fleet) ([]replicaInUse, error) {
	if s.store == nil {
		return nil, nil
	}
	apps, err := s.store.ProcessSizeApps(ctx)
	if err != nil || len(apps) == 0 {
		return nil, err
	}
	if s.cfg.Releases == nil {
		return nil, errors.New("no deployment store to read the instance records from")
	}
	accountFleets := map[string][]string{}
	var all []string
	for _, f := range fleets {
		if f.Account != "" {
			accountFleets[f.Account] = append(accountFleets[f.Account], f.Name)
		}
		all = append(all, f.Name)
	}
	var out []replicaInUse
	for _, ref := range apps {
		acct, err := s.store.AccountBySqid(ref.Sqid)
		if err != nil {
			return nil, err
		}
		if acct == nil {
			return nil, fmt.Errorf("account %s not found", ref.Sqid)
		}
		recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), ref.Sqid, ref.App)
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
		if placement, err := s.sizeAppPlacement(acct, ref.App); err != nil {
			return nil, err
		} else if fleet, ok := registry.FleetPlacement(placement); ok {
			placed[fleet] = true
		}
		use := replicaInUse{acct: ref.Sqid, app: ref.App}
		for fleet := range placed {
			use.fleets = append(use.fleets, fleet)
		}
		if len(use.fleets) == 0 {
			use.fleets = append(use.fleets, accountFleets[ref.Sqid]...)
		}
		if len(use.fleets) == 0 {
			use.fleets = append(use.fleets, all...)
		}
		sort.Strings(use.fleets)
		out = append(out, use)
	}
	return out, nil
}

// ensureProcessSizesConsoleFloor meets the deployment's first-use
// obligation (Store.FloorObligation, written in the transaction of the
// first process size): it puts the permanent console floor key and, once
// the key is known to be in the bucket, confirms the obligation.
// confirmedNow is true only for the call that confirmed it, also when two
// run at once.
//
// With no obligation, or one already confirmed, it makes no store call at
// all, so the key is put once per deployment and never again. With an
// unconfirmed one it puts the key (create-only: a key another console put
// is success) and confirms; a put or a confirmation that fails leaves the
// obligation unconfirmed, and the next call tries again.
//
// It never reads the current process sizes: the obligation is owed
// whatever was cleared or purged since. And it only ever creates: nothing
// here or anywhere deletes the key (ruling 7).
func (s *Server) ensureProcessSizesConsoleFloor(ctx context.Context) (confirmedNow bool, err error) {
	if s.store == nil {
		return false, nil
	}
	exists, confirmed, err := s.store.FloorObligation(ctx)
	if err != nil {
		return false, fmt.Errorf("console: read the process sizes floor obligation: %w", err)
	}
	if !exists || confirmed {
		return false, nil
	}
	if s.cfg.Releases == nil {
		return false, errProcessSizesFloorNoStore
	}
	now := s.now()
	if err := release.PutConsoleProcessSizesFloor(ctx, s.cfg.Releases, now); err != nil {
		return false, err
	}
	// Of two calls that both found it unconfirmed, the store tells one that
	// it confirmed it. The first-use notice (PZ-37) does not hang on that:
	// the door gives it on its first 200 after the confirmation, whichever
	// call confirmed (Store.AnnounceFloorObligation).
	confirmedNow, err = s.store.ConfirmFloorObligation(ctx, now)
	if err != nil {
		return false, fmt.Errorf("console: confirm the process sizes floor obligation: %w", err)
	}
	return confirmedNow, nil
}

// processSizesFloorOwed reports whether this deployment has ever set a
// process size: the first-use obligation exists, confirmed or not, or the
// bucket holds the permanent floor key. It is what holds the platform at
// release.ProcessSizesFloor for good (Paul's ruling 7). The local
// obligation is read first; only when it is absent is the key asked, by a
// one-key listing whose existence alone counts, so a console database
// restored from before the first set does not lift the floor (branch
// review R1). Either read failing is an error that says which read
// failed: the caller refuses. A console with no database, or no bucket,
// has nothing to read there.
func (s *Server) processSizesFloorOwed(ctx context.Context) (bool, error) {
	if s.store != nil {
		exists, _, err := s.store.FloorObligation(ctx)
		if err != nil {
			return false, fmt.Errorf("cannot read the first-use obligation: %w", err)
		}
		if exists {
			return true, nil
		}
	}
	if s.cfg.Releases == nil {
		return false, nil
	}
	exists, err := release.ConsoleProcessSizesFloorExists(ctx, s.cfg.Releases)
	if err != nil {
		return false, fmt.Errorf("cannot read the floor key %s: %w", release.ConsoleProcessSizesFloorKey, err)
	}
	return exists, nil
}
